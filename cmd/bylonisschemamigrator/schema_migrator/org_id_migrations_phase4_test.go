package schemamigrator

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOrgIDTraceDerivedMigrationRegisteredOnce(t *testing.T) {
	assert.Equal(t, 1, idCount(TracesMigrations, OrgIDTraceDerivedMigrationID))
	// va despues de la fase 3 (1015) y no esta en ninguna otra lista
	assert.Greater(t, OrgIDTraceDerivedMigrationID, OrgIDKeysTracesMigrationID)
	for name, list := range map[string][]SchemaMigrationRecord{"logs": LogsMigrations, "logsV2": LogsMigrationsV2, "metrics": MetricsMigrations, "metadata": MetadataMigrations} {
		assert.Equal(t, 0, idCount(list, OrgIDTraceDerivedMigrationID), name)
	}
}

func TestOrgIDTraceDerivedMigrationSQL(t *testing.T) {
	m := orgIDTraceDerivedMigration()
	sqls := opsSQL(m.UpItems)
	requireOrderByEndsWithOrg(t, sqls, "bylonis_traces", "dependency_graph_minutes_v2", "timestamp, src, dest, deployment_environment, k8s_cluster_name, k8s_namespace_name")
	requireOrderByEndsWithOrg(t, sqls, "bylonis_traces", "trace_summary", "trace_id")

	// la columna va antes que las MVs que la proyectan
	lastAlter, firstMV, mvs := -1, -1, 0
	for i, s := range sqls {
		if strings.Contains(s, "MODIFY QUERY") {
			if firstMV < 0 {
				firstMV = i
			}
			mvs++
			assert.Contains(t, s, "org_id")
			assert.Contains(t, s, "GROUP BY")
		} else {
			lastAlter = i
		}
	}
	assert.Equal(t, 4, mvs)
	assert.Less(t, lastAlter, firstMV)

	for _, s := range sqls {
		// ninguna MV agrupa sin org: dos organizaciones no se mezclan en un mismo agregado
		if strings.Contains(s, "MODIFY QUERY") {
			group := s[strings.Index(s, "GROUP BY"):]
			assert.Contains(t, group, "org_id", s)
		}
		// el self-join del mapa de llamadas no cruza organizaciones
		if strings.Contains(s, "dependency_graph_minutes_service_calls_mv_v2") {
			assert.Contains(t, s, "A.org_id = B.org_id")
		}
	}
}

func TestOrgIDTraceDerivedMigrationDown(t *testing.T) {
	down := opsSQL(orgIDTraceDerivedMigration().DownItems)
	// el down devuelve las 4 MVs a su query anterior: sin org_id
	assert.Len(t, down, 4)
	for _, s := range down {
		assert.Contains(t, s, "MODIFY QUERY")
		assert.NotContains(t, s, "org_id")
	}
}

func TestOrgIDTraceDerivedNoDuplicateOrderByWithPhase3(t *testing.T) {
	// la fase 4 no toca ninguna tabla de la fase 3 ni de otra fase
	phase3 := map[string]bool{}
	for _, s := range opsSQL(orgIDKeysTracesMigration().UpItems) {
		if strings.Contains(s, "MODIFY ORDER BY") {
			phase3[strings.Fields(s)[2]] = true
		}
	}
	n := 0
	for _, s := range opsSQL(orgIDTraceDerivedMigration().UpItems) {
		if strings.Contains(s, "MODIFY ORDER BY") {
			n++
			assert.False(t, phase3[strings.Fields(s)[2]], s)
		}
	}
	assert.Equal(t, 2, n)
}
