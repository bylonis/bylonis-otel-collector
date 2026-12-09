package schemamigrator

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func idCount(list []SchemaMigrationRecord, id uint64) int {
	n := 0
	for _, m := range list {
		if m.MigrationID == id {
			n++
		}
	}
	return n
}

func TestOrgIDPhase2MigrationsRegisteredOnce(t *testing.T) {
	assert.Equal(t, 1, idCount(MetricsMigrations, OrgIDMetricsMigrationID))
	assert.Equal(t, 1, idCount(TracesMigrations, OrgIDTracesMigrationID))
	assert.Equal(t, 1, idCount(MeterMigrations, OrgIDMeterMigrationID))
}

func TestOrgIDPhase2MigrationIDsUnique(t *testing.T) {
	for name, list := range map[string][]SchemaMigrationRecord{"metrics": MetricsMigrations, "traces": TracesMigrations, "meter": MeterMigrations} {
		seen := map[uint64]bool{}
		for _, m := range list {
			assert.False(t, seen[m.MigrationID], "%s: id duplicado %d", name, m.MigrationID)
			seen[m.MigrationID] = true
		}
	}
}

func opsSQL(ops []Operation) []string {
	out := make([]string, 0, len(ops))
	for _, op := range ops {
		out = append(out, op.OnCluster("c1").ToSQL())
	}
	return out
}

func requireAddColumnOn(t *testing.T, sqls []string, db string, tables []string) {
	for _, tbl := range tables {
		found := false
		for _, s := range sqls {
			if strings.Contains(s, "ALTER TABLE "+db+"."+tbl+" ON CLUSTER c1") &&
				strings.Contains(s, "ADD COLUMN IF NOT EXISTS org_id LowCardinality(String) DEFAULT ''") {
				found = true
			}
		}
		assert.True(t, found, "%s.%s sin ADD COLUMN org_id", db, tbl)
	}
}

func TestOrgIDMetricsMigrationSQL(t *testing.T) {
	m := orgIDMetricsMigration()
	sqls := opsSQL(m.UpItems)
	requireAddColumnOn(t, sqls, "bylonis_metrics", withDistributed(OrgIDMetricsTables...))
	// las columnas van antes que las MVs que las usan
	firstMV := -1
	lastAdd := -1
	for i, s := range sqls {
		if strings.Contains(s, "MODIFY QUERY") {
			if firstMV < 0 {
				firstMV = i
			}
			assert.Contains(t, s, "org_id")
		} else {
			lastAdd = i
		}
	}
	assert.Less(t, lastAdd, firstMV)
	// las MVs de agregado agrupan por org_id
	for _, s := range sqls {
		if strings.Contains(s, "MODIFY QUERY") && strings.Contains(s, ".samples_v4_agg_") {
			assert.Contains(t, s, "GROUP BY\n\t\t\t\t\t\t\tenv,\n\t\t\t\t\t\t\torg_id,")
		}
	}
	// down: MVs sin org_id primero, luego se borran las columnas
	down := opsSQL(m.DownItems)
	require.NotEmpty(t, down)
	assert.Contains(t, down[0], "MODIFY QUERY")
	assert.NotContains(t, down[0], "org_id")
	assert.Contains(t, down[len(down)-1], "DROP COLUMN")
}

func TestOrgIDTracesMigrationSQL(t *testing.T) {
	sqls := opsSQL(orgIDTracesMigration().UpItems)
	requireAddColumnOn(t, sqls, "bylonis_traces", []string{
		"bylonis_index_v3", "distributed_bylonis_index_v3", "bylonis_error_index_v2",
		"distributed_bylonis_error_index_v2", "traces_v3_resource", "distributed_traces_v3_resource",
	})
	for _, s := range sqls {
		assert.NotContains(t, s, "signoz", "los alias signoz ya no existen tras 1013")
	}
}

func TestOrgIDMeterMigrationSQL(t *testing.T) {
	m := orgIDMeterMigration()
	sqls := opsSQL(m.UpItems)
	requireAddColumnOn(t, sqls, "bylonis_meter", []string{"samples", "distributed_samples", "samples_agg_1d", "distributed_samples_agg_1d"})
	last := sqls[len(sqls)-1]
	assert.Contains(t, last, "bylonis_meter.samples_agg_1d_mv")
	assert.Contains(t, last, "org_id")
	assert.NotContains(t, opsSQL(m.DownItems)[0], "org_id")
}

func TestOrgIDPhase2MigrationsNature(t *testing.T) {
	manager := newTestMigrationManager(t)
	for _, m := range []SchemaMigrationRecord{orgIDMetricsMigration(), orgIDTracesMigration(), orgIDMeterMigration()} {
		checkSchemaMigrationRecordExactNature(t, manager, []SchemaMigrationRecord{m}, nil)
	}
}
