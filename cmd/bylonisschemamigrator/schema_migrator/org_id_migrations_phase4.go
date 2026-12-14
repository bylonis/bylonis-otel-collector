package schemamigrator

// MSP fase 4: org_id en las tablas derivadas de trazas que la fase 3 dejaba pendientes (bylonis/bylonis#1780).
//
// dependency_graph_minutes_v2 (mapa de servicios) y trace_summary (rango y numero de spans de un trace) se llenan por
// vistas materializadas desde bylonis_index_v3, que ya lleva org_id, pero no tenian la columna ni, por tanto, row
// policy: el mapa de servicios de cada hija mostraba los servicios de todas. Misma tecnica que la fase 3: columna
// nueva al final de la clave en un solo ALTER, ADD COLUMN en la distributed_, y las MVs proyectan org_id (columna antes
// que MVs). Las filas anteriores quedan con org_id = ” y se reconstruyen con docs/msp-org-id-fase4.md.

const (
	// OrgIDTraceDerivedMigrationID va despues de la 1015 (fase 3) de TracesMigrations.
	OrgIDTraceDerivedMigrationID = 1016
)

// OrgIDTraceDerivedTables son las tablas derivadas de trazas y su ORDER BY actual (sin org_id).
var OrgIDTraceDerivedTables = []OrgIDKeyTable{
	{"bylonis_traces", "dependency_graph_minutes_v2", "timestamp, src, dest, deployment_environment, k8s_cluster_name, k8s_namespace_name"},
	{"bylonis_traces", "trace_summary", "trace_id"},
}

// traceDerivedMVNames son las vistas que alimentan esas tablas.
var traceDerivedMVNames = map[string]bool{
	"trace_summary_mv":                               true,
	"dependency_graph_minutes_db_calls_mv_v2":        true,
	"dependency_graph_minutes_messaging_calls_mv_v2": true,
	"dependency_graph_minutes_service_calls_mv_v2":   true,
}

// traceDerivedMVOps devuelve las MVs de las tablas derivadas. Con withOrg proyectan org_id (y el self-join del mapa de
// llamadas entre servicios exige la misma org en los dos lados); sin él son las queries anteriores a esta fase.
func traceDerivedMVOps(withOrg bool) []Operation {
	const src = "bylonis_traces.bylonis_index_v3"
	if !withOrg {
		var ops []Operation
		for _, op := range spanIndexV3MaterializedViews("bylonis_index_v3") {
			if mv, ok := op.(ModifyQueryMaterializedViewOperation); ok && traceDerivedMVNames[mv.ViewName] {
				ops = append(ops, op)
			}
		}
		return ops
	}
	dependency := func(view, destExpr string) Operation {
		return ModifyQueryMaterializedViewOperation{
			Database: "bylonis_traces",
			ViewName: view,
			Query: `SELECT
						resource_string_service$$name AS src,
						` + destExpr + ` AS dest,
						quantilesState(0.5, 0.75, 0.9, 0.95, 0.99)(toFloat64(duration_nano)) AS duration_quantiles_state,
						countIf(status_code = 2) AS error_count,
						count(*) AS total_count,
						toStartOfMinute(timestamp) AS timestamp,
						resources_string['deployment.environment'] AS deployment_environment,
						resources_string['k8s.cluster.name'] AS k8s_cluster_name,
						resources_string['k8s.namespace.name'] AS k8s_namespace_name,
						org_id
					FROM ` + src + `
					WHERE (dest != '') AND (kind != 2)
					GROUP BY
						timestamp,
						src,
						dest,
						deployment_environment,
						k8s_cluster_name,
						k8s_namespace_name,
						org_id`,
		}
	}
	return []Operation{
		ModifyQueryMaterializedViewOperation{
			Database: "bylonis_traces",
			ViewName: "trace_summary_mv",
			Query: `SELECT
						trace_id,
						min(timestamp) AS start,
						max(timestamp) AS end,
						toUInt64(count()) AS num_spans,
						org_id
					FROM ` + src + `
					GROUP BY trace_id, org_id`,
		},
		dependency("dependency_graph_minutes_db_calls_mv_v2", "attribute_string_db$$system"),
		dependency("dependency_graph_minutes_messaging_calls_mv_v2", "attribute_string_messaging$$system"),
		ModifyQueryMaterializedViewOperation{
			Database: "bylonis_traces",
			ViewName: "dependency_graph_minutes_service_calls_mv_v2",
			Query: `SELECT
						A.resource_string_service$$name AS src,
						B.resource_string_service$$name AS dest,
						quantilesState(0.5, 0.75, 0.9, 0.95, 0.99)(toFloat64(B.duration_nano)) AS duration_quantiles_state,
						countIf(B.status_code = 2) AS error_count,
						count(*) AS total_count,
						toStartOfMinute(B.timestamp) AS timestamp,
						B.resources_string['deployment.environment'] AS deployment_environment,
						B.resources_string['k8s.cluster.name'] AS k8s_cluster_name,
						B.resources_string['k8s.namespace.name'] AS k8s_namespace_name,
						B.org_id AS org_id
					FROM ` + src + ` AS A, ` + src + ` AS B
					WHERE (A.resource_string_service$$name != B.resource_string_service$$name) AND (A.span_id = B.parent_span_id)
						AND B.span_id != '' AND A.span_id != '' AND A.org_id = B.org_id
					GROUP BY
						timestamp,
						src,
						dest,
						deployment_environment,
						k8s_cluster_name,
						k8s_namespace_name,
						org_id`,
		},
	}
}

// orgIDTraceDerivedMigration: columna y clave de dependency_graph_minutes_v2 y trace_summary, y despues las MVs que las
// llenan. El down solo devuelve las MVs a su query anterior: una columna de la clave no se puede quitar.
func orgIDTraceDerivedMigration() SchemaMigrationRecord {
	up := orgIDKeysOps(OrgIDTraceDerivedTables)
	up = append(up, traceDerivedMVOps(true)...)
	return SchemaMigrationRecord{MigrationID: OrgIDTraceDerivedMigrationID, UpItems: up, DownItems: traceDerivedMVOps(false)}
}
