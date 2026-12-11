package schemamigrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"go.uber.org/zap"
)

// Wait for system.distribution_queue before a DROP COLUMN (bylonis-otel-collector#30).
//
// Why it waits: an INSERT into a Distributed table that is not sent to the shard at once
// (asynchronous Distributed insert, or a remote shard) is stored as a file in the queue of the
// Distributed table, on the host that got the INSERT, with the columns of that INSERT. If the
// column is dropped from the local table before the file is sent, the shard rejects it
// ("No such column ... in table", code 16) and the file stays in the queue, retried forever.
//
// What is checked, on every host of the cluster:
//   - Only the queues that can hold rows for db.table: the Distributed tables whose remote table is
//     db.table, plus db.table itself when it is a Distributed table. No other table can queue rows
//     for it, so when there is none there is nothing to wait for.
//   - The DROP goes ahead once those queues have no pending file on distributionQueueEmptyReads
//     reads in a row, distributionQueuePollInterval apart (the reads in between give INSERTs that
//     were being written time to show up).
//   - Otherwise it waits at most distributionQueueMaxWait per host and then drops the column
//     anyway, as before: with ingestion running the queue may never be seen empty, and the
//     migrator cannot block forever. The log says so.
//
// An INSERT that starts after the reads can still queue rows with the old column; no wait can
// prevent that while the collector writes. In the standard install the collector is stopped while
// the migrator runs.
var (
	distributionQueueMaxWait      = 2 * time.Minute
	distributionQueuePollInterval = time.Second
	distributionQueueEmptyReads   = 3
)

type qualifiedTable struct {
	Database string
	Table    string
}

func (t qualifiedTable) String() string { return t.Database + "." + t.Table }

// distributedTableRow is a Distributed table as system.tables lists it.
type distributedTableRow struct {
	Database   string
	Name       string
	EngineFull string
}

// distributionQueueRow is the summary of system.distribution_queue for one Distributed table.
type distributionQueueRow struct {
	Database string
	Table    string
	// Pending is the number of shard directories with files waiting to be sent.
	Pending uint64
	// Errored is the number of shard directories with errors or blocked.
	Errored uint64
}

// distributedTarget returns the remote database and table of a Distributed table from its
// engine_full, e.g. Distributed('cluster', 'db', 'table', rand()). database is "" when it is not a
// plain name (empty, or an expression): the caller then matches on the table only. ok is false
// when engine_full cannot be read.
func distributedTarget(engineFull string) (database, table string, ok bool) {
	s := strings.TrimSpace(engineFull)
	if !strings.HasPrefix(s, "Distributed(") {
		return "", "", false
	}
	args, ok := splitEngineArgs(s[len("Distributed("):])
	if !ok || len(args) < 3 {
		return "", "", false
	}
	table, ok = engineArgName(args[2])
	if !ok || table == "" {
		return "", "", false
	}
	database, ok = engineArgName(args[1])
	if !ok {
		database = ""
	}
	return database, table, true
}

// splitEngineArgs splits the arguments of an engine, s starting right after the opening
// parenthesis, at the commas outside quotes and nested parentheses, up to the closing one.
func splitEngineArgs(s string) ([]string, bool) {
	var args []string
	var cur strings.Builder
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			cur.WriteByte(c)
			if c == '\\' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '`', '"':
			quote = c
			cur.WriteByte(c)
		case '(':
			depth++
			cur.WriteByte(c)
		case ')':
			if depth == 0 {
				return append(args, strings.TrimSpace(cur.String())), true
			}
			depth--
			cur.WriteByte(c)
		case ',':
			if depth == 0 {
				args = append(args, strings.TrimSpace(cur.String()))
				cur.Reset()
				continue
			}
			cur.WriteByte(c)
		default:
			cur.WriteByte(c)
		}
	}
	return nil, false
}

// engineArgName returns the name in an engine argument: a string literal or an identifier,
// quoted or not. ok is false for anything else (an expression).
func engineArgName(arg string) (string, bool) {
	if len(arg) >= 2 {
		q := arg[0]
		if (q == '\'' || q == '`' || q == '"') && arg[len(arg)-1] == q {
			inner := arg[1 : len(arg)-1]
			var b strings.Builder
			for i := 0; i < len(inner); i++ {
				if inner[i] == '\\' && i+1 < len(inner) {
					i++
				}
				b.WriteByte(inner[i])
			}
			return b.String(), true
		}
	}
	for _, r := range arg {
		if !(r == '_' || r == '$' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return "", false
		}
	}
	return arg, true
}

// queuesForTable returns the Distributed tables whose queue can hold rows for target: the ones
// whose remote table is target, and target itself when it is a Distributed table. A Distributed
// table whose engine cannot be read is kept, to stay on the safe side.
func queuesForTable(tables []distributedTableRow, target qualifiedTable) (watched []qualifiedTable, unreadable []qualifiedTable) {
	for _, t := range tables {
		self := qualifiedTable{Database: t.Database, Table: t.Name}
		if self == target {
			watched = append(watched, self)
			continue
		}
		db, table, ok := distributedTarget(t.EngineFull)
		if !ok {
			watched = append(watched, self)
			unreadable = append(unreadable, self)
			continue
		}
		if table != target.Table {
			continue
		}
		if db != "" && db != target.Database {
			continue
		}
		watched = append(watched, self)
	}
	return watched, unreadable
}

// distributionQueueReading is one read of the queues of the watched tables.
type distributionQueueReading struct {
	// Pending is the number of shard directories with files waiting to be sent.
	Pending uint64
	// Errored is the number of shard directories, of Distributed tables other than the table
	// being altered, with errors or blocked. Only for the log: what matters is Pending.
	Errored uint64
}

// summarizeDistributionQueue sums the queue rows of the watched tables. Errors in the queue of
// target itself fail the wait, as they always did (ErrDistributionQueueError).
func summarizeDistributionQueue(rows []distributionQueueRow, watched []qualifiedTable, target qualifiedTable) (distributionQueueReading, error) {
	isWatched := make(map[qualifiedTable]bool, len(watched))
	for _, t := range watched {
		isWatched[t] = true
	}
	var r distributionQueueReading
	for _, row := range rows {
		t := qualifiedTable{Database: row.Database, Table: row.Table}
		if row.Errored != 0 && t == target {
			return r, ErrDistributionQueueError
		}
		if !isWatched[t] {
			continue
		}
		r.Pending += row.Pending
		r.Errored += row.Errored
	}
	return r, nil
}

// distributionQueueWait is the result of waitForEmptyQueue.
type distributionQueueWait struct {
	Reads   int
	Waited  time.Duration
	Empty   bool
	Last    distributionQueueReading
	Timeout bool
}

// waitForEmptyQueue reads the queue every interval until it has no pending file on emptyReads
// reads in a row, or maxWait has passed (Timeout, not an error).
func waitForEmptyQueue(ctx context.Context, read func(context.Context) (distributionQueueReading, error), interval, maxWait time.Duration, emptyReads int) (distributionQueueWait, error) {
	start := time.Now()
	var res distributionQueueWait
	inARow := 0
	for {
		reading, err := read(ctx)
		res.Reads++
		res.Waited = time.Since(start)
		if err != nil {
			return res, err
		}
		res.Last = reading
		if reading.Pending == 0 {
			inARow++
			if inARow >= emptyReads {
				res.Empty = true
				return res, nil
			}
		} else {
			inARow = 0
		}
		if time.Since(start)+interval > maxWait {
			res.Timeout = true
			return res, nil
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return res, ctx.Err()
		case <-timer.C:
		}
	}
}

func (m *MigrationManager) distributedTables(ctx context.Context, conn clickhouse.Conn) ([]distributedTableRow, error) {
	rows, err := conn.Query(ctx, "SELECT database, name, engine_full FROM system.tables WHERE engine = 'Distributed'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tables []distributedTableRow
	for rows.Next() {
		var t distributedTableRow
		if err := rows.Scan(&t.Database, &t.Name, &t.EngineFull); err != nil {
			return nil, err
		}
		tables = append(tables, t)
	}
	return tables, rows.Err()
}

func (m *MigrationManager) readDistributionQueue(ctx context.Context, conn clickhouse.Conn) ([]distributionQueueRow, error) {
	rows, err := conn.Query(ctx, "SELECT database, table, countIf(data_files > 0), countIf(error_count != 0 OR is_blocked = 1) FROM system.distribution_queue GROUP BY database, table")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []distributionQueueRow
	for rows.Next() {
		var r distributionQueueRow
		if err := rows.Scan(&r.Database, &r.Table, &r.Pending, &r.Errored); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (m *MigrationManager) waitForDistributionQueueOnHost(ctx context.Context, conn clickhouse.Conn, hostAddr, db, table string) error {
	target := qualifiedTable{Database: db, Table: table}
	tables, err := m.distributedTables(ctx, conn)
	if err != nil {
		return err
	}
	watched, unreadable := queuesForTable(tables, target)
	for _, t := range unreadable {
		m.logger.Warn("Cannot read the remote table of a Distributed table; watching its queue too", zap.String("host", hostAddr), zap.String("table", t.String()))
	}
	if len(watched) == 0 {
		m.logger.Info("No Distributed table writes to the table on this host: nothing can be queued for it, not waiting for the distribution queue",
			zap.String("host", hostAddr), zap.String("table", target.String()))
		return nil
	}
	names := make([]string, len(watched))
	for i, t := range watched {
		names[i] = t.String()
	}
	m.logger.Info("Waiting for the distribution queue before dropping a column: rows still queued with the column would be rejected by the shard once it is dropped",
		zap.String("host", hostAddr), zap.String("table", target.String()), zap.Strings("queues", names),
		zap.Int("empty_reads_needed", distributionQueueEmptyReads), zap.Duration("poll_interval", distributionQueuePollInterval),
		zap.Duration("max_wait", distributionQueueMaxWait))

	read := func(ctx context.Context) (distributionQueueReading, error) {
		rows, err := m.readDistributionQueue(ctx, conn)
		if err != nil {
			return distributionQueueReading{}, err
		}
		return summarizeDistributionQueue(rows, watched, target)
	}
	res, err := waitForEmptyQueue(ctx, read, distributionQueuePollInterval, distributionQueueMaxWait, distributionQueueEmptyReads)
	if err != nil {
		return err
	}
	if res.Timeout {
		m.logger.Warn(fmt.Sprintf("The distribution queue was not empty after %s; dropping the column anyway. Rows still queued with it will be rejected by the shard and stay in the queue", distributionQueueMaxWait),
			zap.String("host", hostAddr), zap.String("table", target.String()), zap.Strings("queues", names),
			zap.Uint64("pending", res.Last.Pending), zap.Uint64("errored", res.Last.Errored), zap.Int("reads", res.Reads), zap.Duration("waited", res.Waited))
		return nil
	}
	m.logger.Info("Distribution queue empty", zap.String("host", hostAddr), zap.String("table", target.String()),
		zap.Int("reads", res.Reads), zap.Duration("waited", res.Waited))
	return nil
}

// WaitForDistributionQueue waits, on every host of the cluster, until no Distributed table has
// rows queued for db.table, before a column of it is dropped. See the comment at the top of this file.
func (m *MigrationManager) WaitForDistributionQueue(ctx context.Context, db, table string) error {
	addrs, err := m.HostAddrs()
	if err != nil {
		return errors.Join(ErrFailedToWaitForDistributionQueue, err)
	}
	for _, hostAddr := range addrs {
		conn, err := m.getConn(hostAddr)
		if err != nil {
			return errors.Join(ErrFailedToWaitForDistributionQueue, err)
		}
		if err := m.waitForDistributionQueueOnHost(ctx, conn, hostAddr, db, table); err != nil {
			return errors.Join(ErrFailedToWaitForDistributionQueue, err)
		}
	}
	return nil
}
