package schemamigrator

import (
	"strconv"

	"github.com/bylonis/bylonis-otel-collector/constants"
)

// Migraciones de fase 2 del EPIC MSP (bylonis/bylonis#1598, #1603): org_id en
// metricas, meter y trazas. La fase 1 (logs, id 1006) vive en otro PR; los ids
// de aqui son los siguientes libres de cada lista (los ids son por base de datos).
const (
	OrgIDMetricsMigrationID = 1010
	OrgIDTracesMigrationID  = 1014
	OrgIDMeterMigrationID   = 6
)

// orgIDColumnPhase2 es la misma definicion que usa la fase 1: DEFAULT ” deja la
// ingesta actual intacta (los escritores que no conocen la columna insertan ”).
func orgIDColumnPhase2() Column {
	return Column{Name: constants.OrgIDColumn, Type: LowCardinalityColumnType{ColumnTypeString}, Default: "''"}
}

func orgIDAddDropColumns(db string, tables []string) (up, down []Operation) {
	for _, t := range tables {
		up = append(up, AlterTableAddColumn{Database: db, Table: t, Column: orgIDColumnPhase2()})
		down = append(down, AlterTableDropColumn{Database: db, Table: t, Column: Column{Name: constants.OrgIDColumn}})
	}
	return up, down
}

// withDistributed devuelve cada tabla local seguida de su distributed_<tabla>.
func withDistributed(tables ...string) []string {
	out := make([]string, 0, len(tables)*2)
	for _, t := range tables {
		out = append(out, t, "distributed_"+t)
	}
	return out
}

// OrgIDMetricsTables son las tablas locales de bylonis_metrics que llevan org_id.
var OrgIDMetricsTables = []string{
	"samples_v4", "exp_hist", "time_series_v4", "time_series_v4_6hrs", "time_series_v4_1day",
	"time_series_v4_1week", "samples_v4_agg_5m", "samples_v4_agg_30m", "metadata",
}

func timeSeriesMVQuery(withOrg bool, bucketMs int64, src string) string {
	org := ""
	if withOrg {
		org = "\n\t\t\t\t\t\t\torg_id,"
	}
	return `SELECT
							env,` + org + `
							temporality,
							metric_name,
							description,
							unit,
							type,
							is_monotonic,
							fingerprint,
							floor(unix_milli / ` + strconv.FormatInt(bucketMs, 10) + `) * ` + strconv.FormatInt(bucketMs, 10) + ` AS unix_milli,
							labels,
							attrs,
							scope_attrs,
							resource_attrs,
							__normalized
						FROM ` + src
}

func agg5mMVQuery(withOrg bool) string {
	sel, grp := "", ""
	if withOrg {
		sel, grp = "\n\t\t\t\t\t\t\torg_id,", "\n\t\t\t\t\t\t\torg_id,"
	}
	return `SELECT
							env,` + sel + `
							temporality,
							metric_name,
							fingerprint,
							intDiv(unix_milli, 300000) * 300000 as unix_milli,
							anyLast(value) as last,
							min(value) as min,
							max(value) as max,
							sum(value) as sum,
							count(*) as count
						FROM bylonis_metrics.samples_v4
						WHERE bitAnd(flags, 1) = 0
						GROUP BY
							env,` + grp + `
							temporality,
							metric_name,
							fingerprint,
							unix_milli;`
}

func agg30mMVQuery(withOrg bool) string {
	sel, grp := "", ""
	if withOrg {
		sel, grp = "\n\t\t\t\t\t\t\torg_id,", "\n\t\t\t\t\t\t\torg_id,"
	}
	return `SELECT
							env,` + sel + `
							temporality,
							metric_name,
							fingerprint,
							intDiv(unix_milli, 1800000) * 1800000 AS unix_milli,
							anyLast(last) AS last,
							min(min) AS min,
							max(max) AS max,
							sum(sum) AS sum,
							sum(count) AS count
						FROM bylonis_metrics.samples_v4_agg_5m
						GROUP BY
							env,` + grp + `
							temporality,
							metric_name,
							fingerprint,
							unix_milli;`
}

func metricsMVOps(withOrg bool) []Operation {
	mv := func(name, query string) Operation {
		return ModifyQueryMaterializedViewOperation{Database: "bylonis_metrics", ViewName: name, Query: query}
	}
	return []Operation{
		mv("samples_v4_agg_5m_mv", agg5mMVQuery(withOrg)),
		mv("samples_v4_agg_30m_mv", agg30mMVQuery(withOrg)),
		mv("time_series_v4_6hrs_mv", timeSeriesMVQuery(withOrg, 21600000, "bylonis_metrics.time_series_v4")),
		mv("time_series_v4_1day_mv", timeSeriesMVQuery(withOrg, 86400000, "bylonis_metrics.time_series_v4_6hrs")),
		mv("time_series_v4_1week_mv", timeSeriesMVQuery(withOrg, 604800000, "bylonis_metrics.time_series_v4_1day")),
	}
}

// orgIDMetricsMigration añade org_id a samples/time_series/exp_hist/metadata, a
// los agregados y sus Distributed, y propaga la columna en las MVs de agregado y
// de time_series. Las columnas se añaden antes de modificar las MVs. Idempotente.
func orgIDMetricsMigration() SchemaMigrationRecord {
	up, down := orgIDAddDropColumns("bylonis_metrics", withDistributed(OrgIDMetricsTables...))
	// up: columnas primero, luego MVs; down: MVs (sin org) primero, luego columnas.
	up = append(up, metricsMVOps(true)...)
	down = append(metricsMVOps(false), down...)
	return SchemaMigrationRecord{MigrationID: OrgIDMetricsMigrationID, UpItems: up, DownItems: down}
}

// OrgIDTracesTables son las tablas locales de bylonis_traces que llevan org_id.
// Los alias distributed_signoz_* ya no existen (los elimina la migracion 1013).
var OrgIDTracesTables = withDistributed("bylonis_index_v3", "bylonis_error_index_v2", "traces_v3_resource")

func orgIDTracesMigration() SchemaMigrationRecord {
	up, down := orgIDAddDropColumns("bylonis_traces", OrgIDTracesTables)
	return SchemaMigrationRecord{MigrationID: OrgIDTracesMigrationID, UpItems: up, DownItems: down}
}

func meterAggMVQuery(withOrg bool) string {
	sel, grp := "", ""
	if withOrg {
		sel, grp = "\n\t\t\t\t\t\t\torg_id,", "\n\t\t\t\t\t\t\torg_id,"
	}
	return `SELECT` + sel + `
							temporality,
							metric_name,
							description,
							unit,
							type,
							is_monotonic,
							labels,
							fingerprint,
							intDiv(unix_milli,86400000) * 86400000 as unix_milli,
							anyLast(value) as last,
							min(value) as min,
							max(value) as max,
							sum(value) as sum,
							count(*) as count
						FROM bylonis_meter.samples
						GROUP BY` + grp + `
							temporality,
							metric_name,
							fingerprint,
							description,
							unit,
							type,
							is_monotonic,
							labels,
							unix_milli;`
}

// orgIDMeterMigration: el meter es el consumo facturable, debe llevar org_id.
func orgIDMeterMigration() SchemaMigrationRecord {
	up, down := orgIDAddDropColumns("bylonis_meter", withDistributed("samples", "samples_agg_1d"))
	mv := func(withOrg bool) Operation {
		return ModifyQueryMaterializedViewOperation{Database: "bylonis_meter", ViewName: "samples_agg_1d_mv", Query: meterAggMVQuery(withOrg)}
	}
	up = append(up, mv(true))
	down = append([]Operation{mv(false)}, down...)
	return SchemaMigrationRecord{MigrationID: OrgIDMeterMigrationID, UpItems: up, DownItems: down}
}
