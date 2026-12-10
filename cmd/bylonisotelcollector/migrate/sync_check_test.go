package migrate

import (
	"context"
	"errors"
	"slices"
	"testing"

	schemamigrator "github.com/bylonis/bylonis-otel-collector/cmd/bylonisschemamigrator/schema_migrator"
	"github.com/bylonis/bylonis-otel-collector/constants"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeStatus answers CheckMigrationStatus from a map of database -> migration
// id -> status. A missing id has no record, as when the migration never ran.
type fakeStatus struct {
	statuses map[string]map[uint64]string
	err      error
	asked    map[string][]uint64
}

func (f *fakeStatus) CheckMigrationStatus(_ context.Context, db string, migrationID uint64, status string) (bool, error) {
	if f.asked == nil {
		f.asked = map[string][]uint64{}
	}
	f.asked[db] = append(f.asked[db], migrationID)
	if f.err != nil {
		return false, f.err
	}
	got, ok := f.statuses[db][migrationID]
	return ok && got == status, nil
}

func finished(ids ...uint64) map[uint64]string {
	m := map[uint64]string{}
	for _, id := range ids {
		m[id] = schemamigrator.FinishedStatus
	}
	return m
}

var (
	syncOp  = schemamigrator.CreateTableOperation{Database: "acme", Table: "t"}
	asyncOp = schemamigrator.AlterTableModifyTTL{Database: "acme", Table: "t", TTL: "now()", Settings: schemamigrator.ModifyTTLSettings{MaterializeTTLAfterModify: true}}
)

func syncMigration(id uint64) schemamigrator.SchemaMigrationRecord {
	return schemamigrator.SchemaMigrationRecord{MigrationID: id, UpItems: []schemamigrator.Operation{syncOp}}
}

func asyncMigration(id uint64) schemamigrator.SchemaMigrationRecord {
	return schemamigrator.SchemaMigrationRecord{MigrationID: id, UpItems: []schemamigrator.Operation{asyncOp}}
}

// mgr only classifies migrations (IsSync/IsAsync use no connection).
var mgr = &schemamigrator.MigrationManager{}

// A list like MetricsMigrations: 1008 and 1009 appended after 1011.
var appendedOutOfOrder = []schemamigrator.SchemaMigrationRecord{
	syncMigration(1000), syncMigration(1001), asyncMigration(1005),
	syncMigration(1007), syncMigration(1010), syncMigration(1011),
	syncMigration(1008), asyncMigration(1009),
}

func TestOperationsAreClassifiedAsExpected(t *testing.T) {
	require.True(t, mgr.IsSync(syncMigration(1)))
	require.False(t, mgr.IsAsync(syncMigration(1)))
	require.True(t, mgr.IsAsync(asyncMigration(1)))
	require.False(t, mgr.IsSync(asyncMigration(1)))
}

func TestPendingMigrationsLastAppendedIsNotHighestID(t *testing.T) {
	// 1008 (the last sync one in the list) is finished, 1011 is not.
	f := &fakeStatus{statuses: map[string]map[uint64]string{"acme_metrics": finished(1000, 1001, 1007, 1008, 1010)}}
	pending, err := pendingMigrations(context.Background(), f, "acme_metrics", appendedOutOfOrder, mgr.IsSync)
	require.NoError(t, err)
	assert.Equal(t, []uint64{1011}, pending)
	// Every sync migration is asked for, in id order; the async ones are not.
	assert.Equal(t, []uint64{1000, 1001, 1007, 1008, 1010, 1011}, f.asked["acme_metrics"])
}

func TestPendingMigrationsMiddleMigrationMissing(t *testing.T) {
	f := &fakeStatus{statuses: map[string]map[uint64]string{"acme_metrics": finished(1000, 1007, 1008, 1010, 1011)}}
	pending, err := pendingMigrations(context.Background(), f, "acme_metrics", appendedOutOfOrder, mgr.IsSync)
	require.NoError(t, err)
	assert.Equal(t, []uint64{1001}, pending)
}

func TestPendingMigrationsInProgressOrFailedIsPending(t *testing.T) {
	statuses := finished(1000, 1001, 1007, 1008)
	statuses[1010] = schemamigrator.InProgressStatus
	statuses[1011] = schemamigrator.FailedStatus
	f := &fakeStatus{statuses: map[string]map[uint64]string{"acme_metrics": statuses}}
	pending, err := pendingMigrations(context.Background(), f, "acme_metrics", appendedOutOfOrder, mgr.IsSync)
	require.NoError(t, err)
	assert.Equal(t, []uint64{1010, 1011}, pending)
}

func TestPendingMigrationsAsync(t *testing.T) {
	// The sync ones are done; the async 1009 (a backfill, say) is still running.
	statuses := finished(1000, 1001, 1005, 1007, 1008, 1010, 1011)
	statuses[1009] = schemamigrator.InProgressStatus
	f := &fakeStatus{statuses: map[string]map[uint64]string{"acme_metrics": statuses}}

	pending, err := pendingMigrations(context.Background(), f, "acme_metrics", appendedOutOfOrder, mgr.IsSync)
	require.NoError(t, err)
	assert.Empty(t, pending, "an async migration never blocks the sync check")

	pending, err = pendingMigrations(context.Background(), f, "acme_metrics", appendedOutOfOrder, mgr.IsAsync)
	require.NoError(t, err)
	assert.Equal(t, []uint64{1009}, pending)
	assert.Equal(t, []uint64{1000, 1001, 1007, 1008, 1010, 1011, 1005, 1009}, f.asked["acme_metrics"])
}

func TestCheckMigrationsFinished(t *testing.T) {
	dbs := []databaseMigrations{
		{db: "acme_traces", migrations: []schemamigrator.SchemaMigrationRecord{syncMigration(1000), syncMigration(1001)}},
		{db: "acme_metrics", migrations: appendedOutOfOrder},
		{db: "acme_meter", migrations: []schemamigrator.SchemaMigrationRecord{syncMigration(1), syncMigration(2)}},
	}
	all := map[string]map[uint64]string{
		"acme_traces":  finished(1000, 1001),
		"acme_metrics": finished(1000, 1001, 1007, 1008, 1010, 1011),
		"acme_meter":   finished(1, 2),
	}

	t.Run("all finished", func(t *testing.T) {
		require.NoError(t, checkMigrationsFinished(context.Background(), &fakeStatus{statuses: all}, dbs, mgr.IsSync, "sync"))
	})

	t.Run("names every pending migration of every database", func(t *testing.T) {
		f := &fakeStatus{statuses: map[string]map[uint64]string{
			"acme_traces":  finished(1000, 1001),
			"acme_metrics": finished(1000, 1007, 1008, 1010),
			"acme_meter":   finished(1),
		}}
		err := checkMigrationsFinished(context.Background(), f, dbs, mgr.IsSync, "sync")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "sync migrations [1001 1011] for database 'acme_metrics' have not been completed")
		assert.Contains(t, err.Error(), "sync migrations [2] for database 'acme_meter' have not been completed")
		assert.NotContains(t, err.Error(), "acme_traces")
	})

	t.Run("query error", func(t *testing.T) {
		boom := errors.New("table acme_traces.distributed_schema_migrations_v2 does not exist")
		err := checkMigrationsFinished(context.Background(), &fakeStatus{err: boom}, dbs, mgr.IsSync, "sync")
		require.ErrorIs(t, err, boom)
	})
}

// The real lists: the sync check covers the highest sync id of each database,
// whatever the order of the list, and nothing the migrator does not apply.
func TestMigrationsToCheckRealLists(t *testing.T) {
	for _, d := range migrationsToCheck() {
		var syncIDs []uint64
		for _, m := range d.migrations {
			if mgr.IsSync(m) {
				syncIDs = append(syncIDs, m.MigrationID)
			}
		}
		if len(syncIDs) == 0 {
			continue
		}

		f := &fakeStatus{}
		pending, err := pendingMigrations(context.Background(), f, d.db, d.migrations, mgr.IsSync)
		require.NoError(t, err)
		assert.Contains(t, pending, slices.Max(syncIDs), d.db)
		assert.ElementsMatch(t, syncIDs, pending, d.db)
	}
}

func TestMigrationsToCheckMetricsIncludesOrgIDKeys(t *testing.T) {
	for _, d := range migrationsToCheck() {
		if d.db != schemamigrator.MetricsDB {
			continue
		}
		// With everything up to the capacity migration 1008 finished but not
		// 1011, the schema is not good.
		f := &fakeStatus{statuses: map[string]map[uint64]string{
			schemamigrator.MetricsDB: finished(1000, 1001, 1002, 1003, 1004, 1007, 1008, 1010),
		}}
		pending, err := pendingMigrations(context.Background(), f, d.db, d.migrations, mgr.IsSync)
		require.NoError(t, err)
		assert.Equal(t, []uint64{schemamigrator.OrgIDKeysMetricsMigrationID}, pending)
		return
	}
	t.Fatal("metrics database not checked")
}

func TestMigrationsToCheckLogsListFollowsMigrator(t *testing.T) {
	if constants.EnableLogsMigrationsV2 {
		t.Skip("ENABLE_LOGS_MIGRATIONS_V2=1: the logs v2 list is the one applied")
	}
	for _, d := range migrationsToCheck() {
		if d.db != schemamigrator.LogsDB {
			continue
		}
		for _, m := range d.migrations {
			// The default (v1) logs list: the logs v2 migrations are not applied
			// by the standard install, so the check must not wait for them.
			assert.NotEqual(t, uint64(schemamigrator.OrgIDKeysLogsV2MigrationID), m.MigrationID)
			assert.NotEqual(t, uint64(2001), m.MigrationID)
		}
		return
	}
	t.Fatal("logs database not checked")
}
