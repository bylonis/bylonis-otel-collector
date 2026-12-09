package schemamigrator

import "github.com/bylonis/bylonis-otel-collector/constants"

// OrgIDLogsMigrationID es el id compartido por las listas de migraciones de logs
// (LogsMigrations y LogsMigrationsV2) que añade org_id.
const OrgIDLogsMigrationID = 1006

func orgIDColumn() Column {
	// DEFAULT '' mantiene la ingesta actual intacta: los escritores que no
	// conocen la columna insertan '' (sin org).
	return Column{Name: constants.OrgIDColumn, Type: LowCardinalityColumnType{ColumnTypeString}, Default: "''"}
}

// orgIDLogsMigration añade org_id a las tablas de logs y sus Distributed.
// La columna queda fuera de la clave de ordenacion (ALTER no puede cambiarla);
// ver docs/msp-org-id.md. Es idempotente (ADD COLUMN IF NOT EXISTS).
func orgIDLogsMigration() SchemaMigrationRecord {
	tables := []string{"logs_v2", "distributed_logs_v2", "logs_v2_resource", "distributed_logs_v2_resource"}
	up := make([]Operation, 0, len(tables))
	down := make([]Operation, 0, len(tables))
	for _, t := range tables {
		up = append(up, AlterTableAddColumn{Database: "bylonis_logs", Table: t, Column: orgIDColumn()})
		down = append(down, AlterTableDropColumn{Database: "bylonis_logs", Table: t, Column: Column{Name: constants.OrgIDColumn}})
	}
	return SchemaMigrationRecord{MigrationID: OrgIDLogsMigrationID, UpItems: up, DownItems: down}
}
