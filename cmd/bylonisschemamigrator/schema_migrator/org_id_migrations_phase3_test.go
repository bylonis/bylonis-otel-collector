package schemamigrator

import (
	"context"
	"errors"
	"strings"
	"testing"

	mockhouse "github.com/srikanthccv/ClickHouse-go-mock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestOrgIDKeysMigrationsRegisteredOnce(t *testing.T) {
	assert.Equal(t, 1, idCount(LogsMigrations, OrgIDKeysLogsMigrationID))
	assert.Equal(t, 1, idCount(LogsMigrationsV2, OrgIDKeysLogsMigrationID))
	assert.Equal(t, 1, idCount(LogsMigrationsV2, OrgIDKeysLogsV2MigrationID))
	assert.Equal(t, 0, idCount(LogsMigrations, OrgIDKeysLogsV2MigrationID))
	assert.Equal(t, 1, idCount(MetricsMigrations, OrgIDKeysMetricsMigrationID))
	assert.Equal(t, 1, idCount(TracesMigrations, OrgIDKeysTracesMigrationID))
	assert.Equal(t, 1, idCount(MetadataMigrations, OrgIDKeysMetadataMigrationID))
}

func TestOrgIDKeysMigrationIDsUnique(t *testing.T) {
	for name, list := range map[string][]SchemaMigrationRecord{
		"logs": LogsMigrations, "logsV2": LogsMigrationsV2, "metrics": MetricsMigrations,
		"traces": TracesMigrations, "metadata": MetadataMigrations,
	} {
		seen := map[uint64]bool{}
		for _, m := range list {
			assert.False(t, seen[m.MigrationID], "%s: id duplicado %d", name, m.MigrationID)
			seen[m.MigrationID] = true
		}
	}
}

func TestAlterTableAddColumnToOrderBySQL(t *testing.T) {
	op := AlterTableAddColumnToOrderBy{
		Database: "bylonis_logs", Table: "logs_attribute_keys",
		Column: orgIDKeyColumn(), OrderBy: "(name, datatype, org_id)",
	}
	assert.Equal(t,
		"ALTER TABLE bylonis_logs.logs_attribute_keys ON CLUSTER c1 ADD COLUMN IF NOT EXISTS org_id LowCardinality(String), MODIFY ORDER BY (name, datatype, org_id)",
		op.OnCluster("c1").ToSQL())
	// ClickHouse prohibe DEFAULT <expresion> en una columna que entra en la clave
	assert.NotContains(t, op.ToSQL(), "DEFAULT")
	// sincrono y sin mutacion: respeta el orden dentro de la migracion
	assert.True(t, op.ForceMigrate())
	assert.False(t, op.IsMutation())
	assert.True(t, op.IsIdempotent())
}

func requireOrderByEndsWithOrg(t *testing.T, sqls []string, db, table, key string) {
	t.Helper()
	want := "ALTER TABLE " + db + "." + table + " ON CLUSTER c1 ADD COLUMN IF NOT EXISTS org_id LowCardinality(String), MODIFY ORDER BY (" + key + ", org_id)"
	assert.Contains(t, sqls, want)
	// su distributed solo recibe la columna
	found := false
	for _, s := range sqls {
		if strings.Contains(s, "ALTER TABLE "+db+".distributed_"+table+" ON CLUSTER c1 ADD COLUMN IF NOT EXISTS org_id") {
			found = true
			assert.NotContains(t, s, "ORDER BY")
		}
	}
	assert.True(t, found, "%s.distributed_%s sin ADD COLUMN", db, table)
}

func TestOrgIDKeysLogsMigrationSQL(t *testing.T) {
	sqls := opsSQL(orgIDKeysLogsMigration().UpItems)
	requireOrderByEndsWithOrg(t, sqls, "bylonis_logs", "logs_attribute_keys", "name, datatype")
	requireOrderByEndsWithOrg(t, sqls, "bylonis_logs", "logs_resource_keys", "name, datatype")
	requireOrderByEndsWithOrg(t, sqls, "bylonis_logs", "tag_attributes_v2", "tag_key, tag_type, tag_data_type, string_value, number_value")
	sqls = opsSQL(orgIDKeysLogsV2Migration().UpItems)
	requireOrderByEndsWithOrg(t, sqls, "bylonis_metadata", "field_keys", "signal, field_context, field_name, field_data_type")
}

func TestOrgIDKeysMetricsMigrationSQL(t *testing.T) {
	m := orgIDKeysMetricsMigration()
	sqls := opsSQL(m.UpItems)
	requireOrderByEndsWithOrg(t, sqls, "bylonis_metrics", "updated_metadata", "metric_name")
	// metadata ya tenia org_id (fase 2): se borra ANTES de recrearla en la clave, y sincrono
	require.GreaterOrEqual(t, len(sqls), 2)
	assert.Equal(t, "ALTER TABLE bylonis_metrics.metadata ON CLUSTER c1 DROP COLUMN IF EXISTS org_id", sqls[0])
	assert.Equal(t, "ALTER TABLE bylonis_metrics.metadata ON CLUSTER c1 ADD COLUMN IF NOT EXISTS org_id LowCardinality(String), MODIFY ORDER BY (temporality, metric_name, attr_name, attr_type, attr_datatype, attr_string_value, org_id)", sqls[1])
	assert.True(t, m.UpItems[0].ForceMigrate())
	assert.False(t, m.UpItems[0].IsMutation())
	// distributed_metadata ya tiene la columna: no se toca
	for _, s := range sqls {
		assert.NotContains(t, s, "distributed_metadata")
	}
}

func TestOrgIDKeysTracesMigrationSQL(t *testing.T) {
	m := orgIDKeysTracesMigration()
	sqls := opsSQL(m.UpItems)
	requireOrderByEndsWithOrg(t, sqls, "bylonis_traces", "tag_attributes_v2", "tag_key, tag_type, tag_data_type, string_value, number_value")
	requireOrderByEndsWithOrg(t, sqls, "bylonis_traces", "span_attributes_keys", "tagKey, tagType, dataType, isColumn")
	requireOrderByEndsWithOrg(t, sqls, "bylonis_traces", "top_level_operations", "serviceName, name")
	// las MVs que alimentan top_level_operations propagan org_id, despues de las columnas
	lastAlter, firstMV, mvs := -1, -1, 0
	for i, s := range sqls {
		if strings.Contains(s, "MODIFY QUERY") {
			if firstMV < 0 {
				firstMV = i
			}
			mvs++
			assert.Contains(t, s, "org_id")
		} else {
			lastAlter = i
		}
	}
	assert.Equal(t, 2, mvs)
	assert.Less(t, lastAlter, firstMV)
	// el self-join de sub_root_operations no mezcla orgs
	for _, s := range sqls {
		if strings.Contains(s, "sub_root_operations") {
			assert.Contains(t, s, "A.org_id = B.org_id")
		}
	}
	// el down devuelve las MVs a su query sin org
	for _, s := range opsSQL(m.DownItems) {
		assert.NotContains(t, s, "org_id")
	}
}

func TestOrgIDKeysMetadataMigrationSQL(t *testing.T) {
	sqls := opsSQL(orgIDKeysMetadataMigration().UpItems)
	requireAddColumnOn(t, sqls, "bylonis_metadata", withDistributed("attributes_metadata"))
}

func TestOrgIDKeysNoTableTouchedByDuplicateAlter(t *testing.T) {
	// ninguna tabla debe recibir dos MODIFY ORDER BY en la misma lista
	count := map[string]int{}
	for _, mg := range []SchemaMigrationRecord{orgIDKeysLogsMigration(), orgIDKeysLogsV2Migration(), orgIDKeysMetricsMigration(), orgIDKeysTracesMigration()} {
		for _, s := range opsSQL(mg.UpItems) {
			if strings.Contains(s, "MODIFY ORDER BY") {
				count[strings.Fields(s)[2]]++
			}
		}
	}
	for tbl, n := range count {
		assert.Equal(t, 1, n, tbl)
	}
	assert.Len(t, count, 9)
}

const metadataOrgIDInKeyQuery = "SELECT count() FROM system.columns WHERE database = 'bylonis_metrics' AND table = 'metadata' AND name = 'org_id' AND is_in_sorting_key"

func TestOrgIDKeysMetricsDropSkipsWhenOrgIDInKey(t *testing.T) {
	// #31: con la 1011 aplicada pero sin registrar, el DROP de org_id (ya en la
	// clave) falla con "Missing columns". El DROP comprueba antes si org_id esta en
	// la clave, tambien tras OnCluster/WithReplication (que devuelven un puntero).
	drop := orgIDKeysMetricsMigration().UpItems[0]
	for _, op := range []Operation{drop, drop.OnCluster("c1"), drop.OnCluster("c1").WithReplication()} {
		skippable, ok := op.(SkippableOperation)
		require.True(t, ok, "%T", op)
		assert.Equal(t, metadataOrgIDInKeyQuery, skippable.SkipQuery())
	}
}

func TestOrgIDKeysMigrationsRepeatable(t *testing.T) {
	// Cada paso de las migraciones de fase 3 (sin down) se puede repetir en
	// cualquier estado: ADD COLUMN IF NOT EXISTS (+ MODIFY ORDER BY con la clave
	// final), MODIFY QUERY, o una operacion que comprueba antes el estado.
	for _, mg := range []SchemaMigrationRecord{orgIDKeysLogsMigration(), orgIDKeysLogsV2Migration(), orgIDKeysMetricsMigration(), orgIDKeysTracesMigration()} {
		for _, op := range mg.UpItems {
			switch op.(type) {
			case AlterTableAddColumnToOrderBy, AlterTableAddColumn, ModifyQueryMaterializedViewOperation:
				sql := op.ToSQL()
				assert.True(t, strings.Contains(sql, "IF NOT EXISTS") || strings.Contains(sql, "MODIFY QUERY"), "%d: %s", mg.MigrationID, sql)
			default:
				_, ok := op.(SkippableOperation)
				assert.True(t, ok, "%d: %T no se puede repetir", mg.MigrationID, op)
			}
		}
	}
}

func newSkipTestManager(t *testing.T) (*MigrationManager, interface {
	ExpectQueryRow(string) *mockhouse.ExpectedQueryRow
	ExpectQuery(string) *mockhouse.ExpectedQuery
	ExpectationsWereMet() error
}) {
	t.Helper()
	conn, err := mockhouse.NewClickHouseNative(nil)
	require.NoError(t, err)
	m, err := NewMigrationManager(WithClusterName("c1"), WithReplicationEnabled(true), WithConn(conn), WithLogger(zap.NewNop()))
	require.NoError(t, err)
	return m, conn
}

func countRow(n uint64) *mockhouse.Row {
	return mockhouse.NewRow([]mockhouse.ColumnType{{Type: "UInt64", Name: "count()"}}, []any{n})
}

func TestRunOperationSkipsWhenTableIsPastIt(t *testing.T) {
	drop := orgIDKeysMetricsMigration().UpItems[0]
	// org_id ya en la clave: no se espera a colas ni mutaciones, no se ejecuta el
	// DROP ni se registra nada (el mock falla ante cualquier otra llamada).
	m, conn := newSkipTestManager(t)
	conn.ExpectQueryRow(metadataOrgIDInKeyQuery).WillReturnRow(countRow(1))
	require.NoError(t, m.RunOperationWithoutUpdate(context.Background(), drop, OrgIDKeysMetricsMigrationID, MetricsDB))
	require.NoError(t, conn.ExpectationsWereMet())

	m, conn = newSkipTestManager(t)
	conn.ExpectQueryRow(metadataOrgIDInKeyQuery).WillReturnRow(countRow(1))
	require.NoError(t, m.RunOperation(context.Background(), drop, OrgIDKeysMetricsMigrationID, MetricsDB, false))
	require.NoError(t, conn.ExpectationsWereMet())
}

func TestRunOperationRunsWhenTableIsNotPastIt(t *testing.T) {
	drop := orgIDKeysMetricsMigration().UpItems[0]
	// org_id fuera de la clave (o sin columna): sigue el camino normal, que empieza
	// buscando los hosts del cluster; aqui se corta con un error para comprobarlo.
	stop := errors.New("hosts")
	m, conn := newSkipTestManager(t)
	conn.ExpectQueryRow(metadataOrgIDInKeyQuery).WillReturnRow(countRow(0))
	conn.ExpectQuery("SELECT DISTINCT host_address, port FROM system.clusters WHERE host_address NOT IN ['localhost', '127.0.0.1', '::1'] AND cluster = $1").WithArgs("c1").WillReturnError(stop)
	err := m.RunOperationWithoutUpdate(context.Background(), drop, OrgIDKeysMetricsMigrationID, MetricsDB)
	require.ErrorIs(t, err, stop)
	require.NoError(t, conn.ExpectationsWereMet())

	// si la comprobacion falla, no se ejecuta nada
	m, conn = newSkipTestManager(t)
	conn.ExpectQueryRow(metadataOrgIDInKeyQuery).WillReturnRow(countRow(0)).WillReturnError(stop)
	err = m.RunOperationWithoutUpdate(context.Background(), drop, OrgIDKeysMetricsMigrationID, MetricsDB)
	require.ErrorIs(t, err, stop)
	require.NoError(t, conn.ExpectationsWereMet())
}

func TestSkipOperationIgnoresOtherOperations(t *testing.T) {
	// las operaciones que no son SkippableOperation no lanzan ninguna consulta
	m, conn := newSkipTestManager(t)
	for _, op := range orgIDKeysMetricsMigration().UpItems[1:] {
		skip, err := m.skipOperation(context.Background(), op)
		require.NoError(t, err)
		assert.False(t, skip)
	}
	require.NoError(t, conn.ExpectationsWereMet())
}
