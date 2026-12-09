package schemamigrator

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOrgIDLogsMigrationInBothLogsLists(t *testing.T) {
	for name, list := range map[string][]SchemaMigrationRecord{"v1": LogsMigrations, "v2": LogsMigrationsV2} {
		found := 0
		for _, m := range list {
			if m.MigrationID == OrgIDLogsMigrationID {
				found++
			}
		}
		assert.Equal(t, 1, found, name)
	}
}

func TestOrgIDLogsMigrationSQL(t *testing.T) {
	m := orgIDLogsMigration()
	require.Len(t, m.UpItems, 4)
	want := map[string]bool{"logs_v2": false, "distributed_logs_v2": false, "logs_v2_resource": false, "distributed_logs_v2_resource": false}
	for _, op := range m.UpItems {
		sql := op.OnCluster("c1").ToSQL()
		assert.Contains(t, sql, "ON CLUSTER c1")
		assert.Contains(t, sql, "ADD COLUMN IF NOT EXISTS org_id LowCardinality(String) DEFAULT ''")
		for tbl := range want {
			if strings.Contains(sql, "bylonis_logs."+tbl+" ON") {
				want[tbl] = true
			}
		}
	}
	for tbl, ok := range want {
		assert.True(t, ok, tbl)
	}
}

func TestOrgIDLogsMigrationsNature(t *testing.T) {
	manager := newTestMigrationManager(t)
	// todo ADD COLUMN es sincrono
	checkSchemaMigrationRecordExactNature(t, manager, []SchemaMigrationRecord{orgIDLogsMigration()}, nil)
}
