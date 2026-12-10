package schemamigrator

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestDistributedTarget(t *testing.T) {
	cases := []struct {
		engine    string
		db, table string
		ok        bool
	}{
		{"Distributed('cluster', 'acme_metrics', 'metadata', cityHash64(env, temporality, metric_name, attr_hash))", "acme_metrics", "metadata", true},
		{"Distributed('cluster', 'acme_logs', 'logs_v2', rand())", "acme_logs", "logs_v2", true},
		{"Distributed('cluster', 'a', 't')", "a", "t", true},
		{"Distributed(cluster, a, t, rand())", "a", "t", true},
		{"Distributed('cluster', `a`, \"t\")", "a", "t", true},
		{"Distributed('cluster', 'a', 't', rand(), 'default') SETTINGS fsync_after_insert = 0", "a", "t", true},
		{"Distributed('c,l(u)s', 'a', 't', sipHash64(concat(x, ',', y)))", "a", "t", true},
		{"Distributed('cluster', 'it\\'s', 't')", "it's", "t", true},
		// remote database empty or an expression: only the table can be compared
		{"Distributed('cluster', '', 't')", "", "t", true},
		{"Distributed('cluster', currentDatabase(), 't')", "", "t", true},
		// unreadable
		{"Distributed('cluster', 'a')", "", "", false},
		{"Distributed('cluster', 'a', 't'", "", "", false},
		{"Distributed('cluster', 'a', concat('t', '1'))", "", "", false},
		{"MergeTree ORDER BY x", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		db, table, ok := distributedTarget(c.engine)
		assert.Equal(t, c.ok, ok, c.engine)
		assert.Equal(t, c.db, db, c.engine)
		assert.Equal(t, c.table, table, c.engine)
	}
}

func TestQueuesForTable(t *testing.T) {
	tables := []distributedTableRow{
		{"acme_metrics", "distributed_metadata", "Distributed('cluster', 'acme_metrics', 'metadata', rand())"},
		{"acme_metrics", "distributed_samples", "Distributed('cluster', 'acme_metrics', 'samples', rand())"},
		{"other", "metadata_copy", "Distributed('cluster', 'other', 'metadata')"},
		{"other", "any_db_metadata", "Distributed('cluster', '', 'metadata')"},
		{"other", "weird", "Distributed('cluster', 'x', concat('a', 'b'))"},
	}
	target := qualifiedTable{"acme_metrics", "metadata"}

	watched, unreadable := queuesForTable(tables, target)
	assert.Equal(t, []qualifiedTable{
		{"acme_metrics", "distributed_metadata"},
		{"other", "any_db_metadata"},
		{"other", "weird"},
	}, watched)
	assert.Equal(t, []qualifiedTable{{"other", "weird"}}, unreadable)

	// a Distributed table watches its own queue
	watched, _ = queuesForTable(tables[:2], qualifiedTable{"acme_metrics", "distributed_samples"})
	assert.Equal(t, []qualifiedTable{{"acme_metrics", "distributed_samples"}}, watched)

	// nothing writes to a table without Distributed tables: nothing to wait for
	watched, unreadable = queuesForTable(tables[:2], qualifiedTable{"acme_metrics", "updated_metadata"})
	assert.Empty(t, watched)
	assert.Empty(t, unreadable)
	watched, _ = queuesForTable(nil, target)
	assert.Empty(t, watched)
}

func TestSummarizeDistributionQueue(t *testing.T) {
	target := qualifiedTable{"acme_metrics", "metadata"}
	watched := []qualifiedTable{{"acme_metrics", "distributed_metadata"}}

	r, err := summarizeDistributionQueue(nil, watched, target)
	require.NoError(t, err)
	assert.Equal(t, distributionQueueReading{}, r)

	rows := []distributionQueueRow{
		{"acme_metrics", "distributed_metadata", 2, 1},
		{"acme_metrics", "distributed_samples", 5, 3}, // not watched
	}
	r, err = summarizeDistributionQueue(rows, watched, target)
	require.NoError(t, err)
	assert.Equal(t, distributionQueueReading{Pending: 2, Errored: 1}, r)

	// errors in the queue of the table being altered fail, as before
	own := qualifiedTable{"acme_metrics", "distributed_metadata"}
	_, err = summarizeDistributionQueue(rows, []qualifiedTable{own}, own)
	assert.ErrorIs(t, err, ErrDistributionQueueError)
}

func reader(readings ...distributionQueueReading) (func(context.Context) (distributionQueueReading, error), *int) {
	calls := 0
	return func(context.Context) (distributionQueueReading, error) {
		i := calls
		calls++
		if i >= len(readings) {
			i = len(readings) - 1
		}
		return readings[i], nil
	}, &calls
}

func TestWaitForEmptyQueue(t *testing.T) {
	ctx := context.Background()
	empty := distributionQueueReading{}
	busy := distributionQueueReading{Pending: 1}

	t.Run("empty from the start", func(t *testing.T) {
		read, calls := reader(empty)
		start := time.Now()
		res, err := waitForEmptyQueue(ctx, read, 20*time.Millisecond, time.Minute, 3)
		require.NoError(t, err)
		assert.True(t, res.Empty)
		assert.False(t, res.Timeout)
		assert.Equal(t, 3, *calls)
		assert.Equal(t, 3, res.Reads)
		// it sleeps between reads: 2 intervals
		assert.GreaterOrEqual(t, time.Since(start), 40*time.Millisecond)
	})

	t.Run("a pending read starts the count again", func(t *testing.T) {
		read, calls := reader(empty, empty, busy, empty, empty, busy, empty, empty, empty)
		res, err := waitForEmptyQueue(ctx, read, time.Millisecond, time.Minute, 3)
		require.NoError(t, err)
		assert.True(t, res.Empty)
		assert.Equal(t, 9, *calls)
	})

	t.Run("errored without files is not pending", func(t *testing.T) {
		read, calls := reader(distributionQueueReading{Errored: 1})
		res, err := waitForEmptyQueue(ctx, read, time.Millisecond, time.Minute, 2)
		require.NoError(t, err)
		assert.True(t, res.Empty)
		assert.Equal(t, 2, *calls)
	})

	t.Run("never empty: gives up at max wait, with few reads", func(t *testing.T) {
		read, calls := reader(busy)
		start := time.Now()
		res, err := waitForEmptyQueue(ctx, read, 20*time.Millisecond, 200*time.Millisecond, 3)
		require.NoError(t, err)
		assert.False(t, res.Empty)
		assert.True(t, res.Timeout)
		assert.Equal(t, busy, res.Last)
		assert.LessOrEqual(t, time.Since(start), 400*time.Millisecond)
		// one read per interval, no busy loop
		assert.LessOrEqual(t, *calls, 11)
		assert.GreaterOrEqual(t, *calls, 5)
	})

	t.Run("read error", func(t *testing.T) {
		boom := errors.New("boom")
		_, err := waitForEmptyQueue(ctx, func(context.Context) (distributionQueueReading, error) {
			return distributionQueueReading{}, boom
		}, time.Millisecond, time.Minute, 3)
		assert.ErrorIs(t, err, boom)
	})

	t.Run("context cancelled", func(t *testing.T) {
		cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		read, _ := reader(busy)
		_, err := waitForEmptyQueue(cctx, read, 10*time.Millisecond, time.Minute, 3)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

// TestWaitForDistributionQueueOnHostClickHouse runs against a real ClickHouse, with a cluster
// named "default" that points at itself (the default config of the server image):
//
//	BYLONIS_TEST_CLICKHOUSE_DSN=tcp://127.0.0.1:9000 go test -run ClickHouse ./cmd/bylonisschemamigrator/schema_migrator/
func TestWaitForDistributionQueueOnHostClickHouse(t *testing.T) {
	dsn := os.Getenv("BYLONIS_TEST_CLICKHOUSE_DSN")
	if dsn == "" {
		t.Skip("BYLONIS_TEST_CLICKHOUSE_DSN not set")
	}
	opts, err := clickhouse.ParseDSN(dsn)
	require.NoError(t, err)
	conn, err := clickhouse.Open(opts)
	require.NoError(t, err)
	defer conn.Close()
	ctx := context.Background()

	exec := func(q string) {
		t.Helper()
		require.NoError(t, conn.Exec(ctx, q), q)
	}
	exec("DROP DATABASE IF EXISTS dq_test SYNC")
	exec("CREATE DATABASE dq_test")
	defer func() { _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS dq_test SYNC") }()
	exec("CREATE TABLE dq_test.t (x UInt64, c String) ENGINE = MergeTree ORDER BY x")
	exec("CREATE TABLE dq_test.dt AS dq_test.t ENGINE = Distributed('default', 'dq_test', 't', rand())")
	exec("CREATE TABLE dq_test.lonely (x UInt64, c String) ENGINE = MergeTree ORDER BY x")

	defer func(w, i time.Duration) { distributionQueueMaxWait, distributionQueuePollInterval = w, i }(distributionQueueMaxWait, distributionQueuePollInterval)
	distributionQueueMaxWait = 2 * time.Second
	distributionQueuePollInterval = 100 * time.Millisecond

	newMgr := func() (*MigrationManager, *observer.ObservedLogs) {
		core, logs := observer.New(zapcore.InfoLevel)
		m, err := NewMigrationManager(WithConn(conn), WithLogger(zap.New(core)))
		require.NoError(t, err)
		return m, logs
	}

	t.Run("no Distributed table: no wait", func(t *testing.T) {
		m, logs := newMgr()
		start := time.Now()
		require.NoError(t, m.waitForDistributionQueueOnHost(ctx, conn, "h", "dq_test", "lonely"))
		assert.Less(t, time.Since(start), time.Second)
		assert.Equal(t, 1, logs.FilterMessageSnippet("No Distributed table writes to the table").Len())
	})

	t.Run("empty queue: three reads", func(t *testing.T) {
		m, logs := newMgr()
		require.NoError(t, m.waitForDistributionQueueOnHost(ctx, conn, "h", "dq_test", "t"))
		done := logs.FilterMessage("Distribution queue empty").All()
		require.Len(t, done, 1)
		assert.Equal(t, int64(3), done[0].ContextMap()["reads"])
	})

	t.Run("pending files: waits up to max wait", func(t *testing.T) {
		exec("SYSTEM STOP DISTRIBUTED SENDS dq_test.dt")
		require.NoError(t, conn.Exec(clickhouse.Context(ctx, clickhouse.WithSettings(clickhouse.Settings{
			"prefer_localhost_replica":      0,
			"distributed_foreground_insert": 0,
		})), "INSERT INTO dq_test.dt VALUES (1, 'x')"))
		m, logs := newMgr()
		start := time.Now()
		require.NoError(t, m.waitForDistributionQueueOnHost(ctx, conn, "h", "dq_test", "t"))
		assert.GreaterOrEqual(t, time.Since(start), 1800*time.Millisecond)
		warn := logs.FilterMessageSnippet("was not empty after").All()
		require.Len(t, warn, 1)
		assert.Equal(t, uint64(1), warn[0].ContextMap()["pending"])

		// errors in the queue of the table being altered still fail
		err := m.waitForDistributionQueueOnHost(ctx, conn, "h", "dq_test", "dt")
		assert.ErrorIs(t, err, ErrDistributionQueueError)

		exec("SYSTEM START DISTRIBUTED SENDS dq_test.dt")
		exec("SYSTEM FLUSH DISTRIBUTED dq_test.dt")
		m, logs = newMgr()
		require.NoError(t, m.waitForDistributionQueueOnHost(ctx, conn, "h", "dq_test", "t"))
		assert.Equal(t, 1, logs.FilterMessage("Distribution queue empty").Len())
	})
}
