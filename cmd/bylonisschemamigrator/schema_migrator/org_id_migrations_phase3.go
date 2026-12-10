package schemamigrator

import (
	"strings"

	"github.com/bylonis/bylonis-otel-collector/constants"
)

// Migraciones de fase 3 del EPIC MSP (bylonis/bylonis#1598, #1603): org_id en
// las tablas de claves/atributos (autocompletado). A diferencia de las fases
// 1 y 2, aqui org_id SI entra en la clave de ordenacion, para que dos orgs con
// el mismo nombre/valor de atributo sean filas distintas y no se colapsen en un
// merge de ReplacingMergeTree.
//
// ClickHouse solo permite ampliar el ORDER BY añadiendo una columna NUEVA al
// final de la clave, y en el mismo ALTER que la crea (ver AlterTableAddColumnToOrderBy).
// La columna no puede llevar DEFAULT <expresion> (ClickHouse lo prohibe en una
// columna que entra en la clave): se usa el default del tipo, que para String
// es ” (igual que DEFAULT ”).
const (
	OrgIDKeysLogsMigrationID     = 1007
	OrgIDKeysLogsV2MigrationID   = 2002
	OrgIDKeysMetricsMigrationID  = 1011
	OrgIDKeysTracesMigrationID   = 1015
	OrgIDKeysMetadataMigrationID = 1002
)

// orgIDKeyColumn es org_id sin DEFAULT explicito (requisito para entrar en la clave).
func orgIDKeyColumn() Column {
	return Column{Name: constants.OrgIDColumn, Type: LowCardinalityColumnType{ColumnTypeString}}
}

// AlterTableAddColumnToOrderBy añade una columna nueva y la añade al final de
// la clave de ordenacion en un unico ALTER:
//
//	ALTER TABLE db.t ON CLUSTER c ADD COLUMN IF NOT EXISTS org_id ..., MODIFY ORDER BY (<OrderBy>)
//
// Es solo de metadatos (no reescribe partes) y repetirlo cuando ya esta aplicado
// no falla (verificado en ClickHouse 25.5, tablas Replicated*). Se ejecuta en
// modo sincrono (ForceMigrate) para que respete el orden con el resto de la migracion.
type AlterTableAddColumnToOrderBy struct {
	cluster  string
	Database string
	Table    string
	Column   Column
	// OrderBy es la clave COMPLETA resultante, con la columna nueva al final.
	OrderBy string
}

func (a AlterTableAddColumnToOrderBy) OnCluster(cluster string) Operation {
	a.cluster = cluster
	return &a
}

func (a AlterTableAddColumnToOrderBy) WithReplication() Operation { return &a }

func (a AlterTableAddColumnToOrderBy) ShouldWaitForDistributionQueue() (bool, string, string) {
	return false, a.Database, a.Table
}

func (a AlterTableAddColumnToOrderBy) IsMutation() bool    { return false }
func (a AlterTableAddColumnToOrderBy) IsIdempotent() bool  { return true }
func (a AlterTableAddColumnToOrderBy) IsLightweight() bool { return true }
func (a AlterTableAddColumnToOrderBy) ForceMigrate() bool  { return true }

func (a AlterTableAddColumnToOrderBy) ToSQL() string {
	var sql strings.Builder
	sql.WriteString("ALTER TABLE ")
	sql.WriteString(a.Database)
	sql.WriteString(".")
	sql.WriteString(a.Table)
	if a.cluster != "" {
		sql.WriteString(" ON CLUSTER ")
		sql.WriteString(a.cluster)
	}
	sql.WriteString(" ADD COLUMN IF NOT EXISTS ")
	sql.WriteString(a.Column.ToSQL())
	sql.WriteString(", MODIFY ORDER BY ")
	sql.WriteString(a.OrderBy)
	return sql.String()
}

// AlterTableDropColumnSync es un DROP COLUMN IF EXISTS en modo sincrono, la
// primera mitad de "borrar la columna y recrearla en la clave de ordenacion".
// Solo se usa en metrics.metadata (ver orgIDKeysMetricsMigration).
//
// Si la columna ya esta en la clave, la recreacion ya ocurrio (una columna de la
// clave no se puede borrar: ClickHouse responde "Missing columns") y el DROP se
// salta (SkippableOperation). Asi la migracion se puede repetir cuando quedo
// aplicada pero sin registrar.
type AlterTableDropColumnSync struct {
	AlterTableDropColumn
}

func (a AlterTableDropColumnSync) SkipQuery() string {
	return columnInSortingKeyQuery(a.Database, a.Table, a.Column.Name)
}

// columnInSortingKeyQuery cuenta si la columna esta en la clave de ordenacion de
// la tabla (1) o no (0, tambien si no existe).
func columnInSortingKeyQuery(db, table, column string) string {
	return "SELECT count() FROM system.columns WHERE database = '" + db + "' AND table = '" + table +
		"' AND name = '" + column + "' AND is_in_sorting_key"
}

func (a AlterTableDropColumnSync) OnCluster(cluster string) Operation {
	a.AlterTableDropColumn.cluster = cluster
	return &a
}

func (a AlterTableDropColumnSync) WithReplication() Operation { return &a }
func (a AlterTableDropColumnSync) IsMutation() bool           { return false }
func (a AlterTableDropColumnSync) ForceMigrate() bool         { return true }

// OrgIDKeyTable describe una tabla de claves y su ORDER BY actual (sin org_id).
type OrgIDKeyTable struct {
	Database string
	Table    string
	// OrderBy son las columnas de la clave actual, sin parentesis.
	OrderBy string
}

// NewOrderBy devuelve la clave con org_id al final.
func (t OrgIDKeyTable) NewOrderBy() string {
	return "(" + t.OrderBy + ", " + constants.OrgIDColumn + ")"
}

var (
	OrgIDKeysLogsTables = []OrgIDKeyTable{
		{"bylonis_logs", "logs_attribute_keys", "name, datatype"},
		{"bylonis_logs", "logs_resource_keys", "name, datatype"},
		{"bylonis_logs", "tag_attributes_v2", "tag_key, tag_type, tag_data_type, string_value, number_value"},
	}
	OrgIDKeysFieldKeysTable = OrgIDKeyTable{MetadataDB, constants.LocalFieldKeysTable,
		"signal, field_context, " + constants.FieldKeysTableNameColumn + ", " + constants.FieldKeysTableDataTypeColumn}
	// metrics.metadata ya tiene org_id (fase 2, fuera de la clave): se borra y se recrea en la clave.
	OrgIDKeysMetricsMetadataTable = OrgIDKeyTable{"bylonis_metrics", "metadata",
		"temporality, metric_name, attr_name, attr_type, attr_datatype, attr_string_value"}
	OrgIDKeysMetricsTables = []OrgIDKeyTable{
		{"bylonis_metrics", "updated_metadata", "metric_name"},
	}
	OrgIDKeysTracesTables = []OrgIDKeyTable{
		{"bylonis_traces", "tag_attributes_v2", "tag_key, tag_type, tag_data_type, string_value, number_value"},
		{"bylonis_traces", "span_attributes_keys", "tagKey, tagType, dataType, isColumn"},
		{"bylonis_traces", "top_level_operations", "serviceName, name"},
	}
	// Tablas que solo reciben la columna (sin cambiar la clave): ya se diferencian
	// por fingerprint (que incluye la org) y solo necesitan la columna para la row policy.
	OrgIDKeysMetadataColumnOnly = []string{"attributes_metadata"}
)

// orgIDKeysOps genera, por cada tabla local, el ALTER (ADD COLUMN + MODIFY ORDER BY)
// y, por su distributed_, un ADD COLUMN simple.
func orgIDKeysOps(tables []OrgIDKeyTable) []Operation {
	var ops []Operation
	for _, t := range tables {
		ops = append(ops, AlterTableAddColumnToOrderBy{Database: t.Database, Table: t.Table, Column: orgIDKeyColumn(), OrderBy: t.NewOrderBy()})
	}
	for _, t := range tables {
		ops = append(ops, AlterTableAddColumn{Database: t.Database, Table: "distributed_" + t.Table, Column: orgIDKeyColumn()})
	}
	return ops
}

// orgIDKeysLogsMigration: logs_attribute_keys, logs_resource_keys y tag_attributes_v2.
// Las MVs v1 (attribute_keys_*_final_mv / resource_keys_*) leen de la tabla legada
// `logs` (sin org_id) y en el flujo v2 ya estan borradas (1000): no se tocan.
// Sin DownItems: una columna de la clave de ordenacion no se puede quitar.
func orgIDKeysLogsMigration() SchemaMigrationRecord {
	return SchemaMigrationRecord{MigrationID: OrgIDKeysLogsMigrationID, UpItems: orgIDKeysOps(OrgIDKeysLogsTables), DownItems: []Operation{}}
}

// orgIDKeysLogsV2Migration: bylonis_metadata.field_keys (solo flujo de logs v2).
func orgIDKeysLogsV2Migration() SchemaMigrationRecord {
	return SchemaMigrationRecord{MigrationID: OrgIDKeysLogsV2MigrationID, UpItems: orgIDKeysOps([]OrgIDKeyTable{OrgIDKeysFieldKeysTable}), DownItems: []Operation{}}
}

// orgIDKeysMetricsMigration: updated_metadata y metadata de metricas. metadata ya
// tenia org_id (migracion 1010, fuera de la clave) y ClickHouse no deja meter en
// la clave una columna existente, asi que se borra y se vuelve a crear en el mismo
// ciclo. Es seguro: hasta ahora nada estampa org (todo ”) y es una tabla derivada
// que los exporters repueblan al reportar (TTL 30 dias). distributed_metadata ya
// tiene la columna y no se toca.
//
// Se puede repetir en cualquier estado (#31): sin aplicar, con solo el DROP, con
// el ADD hecho o entera. El DROP se salta si org_id ya esta en la clave y el resto
// son ADD COLUMN IF NOT EXISTS + MODIFY ORDER BY con la clave final, que ClickHouse
// acepta sin cambios cuando ya estan aplicados.
func orgIDKeysMetricsMigration() SchemaMigrationRecord {
	m := OrgIDKeysMetricsMetadataTable
	up := []Operation{
		AlterTableDropColumnSync{AlterTableDropColumn{Database: m.Database, Table: m.Table, Column: Column{Name: constants.OrgIDColumn}}},
		AlterTableAddColumnToOrderBy{Database: m.Database, Table: m.Table, Column: orgIDKeyColumn(), OrderBy: m.NewOrderBy()},
	}
	up = append(up, orgIDKeysOps(OrgIDKeysMetricsTables)...)
	return SchemaMigrationRecord{MigrationID: OrgIDKeysMetricsMigrationID, UpItems: up, DownItems: []Operation{}}
}

// topLevelOperationsMVQueries son las queries de las MVs que alimentan
// top_level_operations (leen de bylonis_index_v3, que ya lleva org_id).
func topLevelOperationsMVQueries(withOrg bool) (root, sub string) {
	selRoot, selSub, cond := "", "", ""
	if withOrg {
		selRoot = ",\n\t\t\t\t\t\torg_id"
		selSub = ",\n\t\t\t\t\t\tA.org_id AS org_id"
		cond = " AND A.org_id = B.org_id"
	}
	root = `SELECT DISTINCT
						name,
						resource_string_service$$name as serviceName` + selRoot + `
					FROM bylonis_traces.bylonis_index_v3
					WHERE parent_span_id = ''`
	sub = `SELECT DISTINCT
						name,
						resource_string_service$$name AS serviceName` + selSub + `
					FROM bylonis_traces.bylonis_index_v3 AS A, bylonis_traces.bylonis_index_v3 AS B
					WHERE (A.resource_string_service$$name != B.resource_string_service$$name) AND (A.parent_span_id = B.span_id) AND B.span_id != '' AND A.span_id != ''` + cond
	return root, sub
}

func topLevelOperationsMVOps(withOrg bool) []Operation {
	root, sub := topLevelOperationsMVQueries(withOrg)
	return []Operation{
		ModifyQueryMaterializedViewOperation{Database: "bylonis_traces", ViewName: "root_operations", Query: root},
		ModifyQueryMaterializedViewOperation{Database: "bylonis_traces", ViewName: "sub_root_operations", Query: sub},
	}
}

// orgIDKeysTracesMigration: tag_attributes_v2, span_attributes_keys y
// top_level_operations de trazas; las MVs root_operations/sub_root_operations
// propagan org_id a top_level_operations (columna antes que MVs). El down solo
// devuelve las MVs a su query anterior: las columnas de la clave se quedan.
func orgIDKeysTracesMigration() SchemaMigrationRecord {
	up := orgIDKeysOps(OrgIDKeysTracesTables)
	up = append(up, topLevelOperationsMVOps(true)...)
	return SchemaMigrationRecord{MigrationID: OrgIDKeysTracesMigrationID, UpItems: up, DownItems: topLevelOperationsMVOps(false)}
}

// orgIDKeysMetadataMigration: attributes_metadata solo recibe la columna (su clave
// ya incluye fingerprints que llevan la org); la row policy necesita la columna.
func orgIDKeysMetadataMigration() SchemaMigrationRecord {
	up, down := orgIDAddDropColumns("bylonis_metadata", withDistributed(OrgIDKeysMetadataColumnOnly...))
	return SchemaMigrationRecord{MigrationID: OrgIDKeysMetadataMigrationID, UpItems: up, DownItems: down}
}
