# MSP fase 4: `org_id` en el mapa de servicios y el resumen de trazas

Parte de bylonis/bylonis#1598 y #1780. Cierra los pendientes de `docs/msp-org-id-fase3.md` (sección 4) para
`dependency_graph_minutes*` y `trace_summary`.

## 1. La fuga

`bylonis_traces.dependency_graph_minutes_v2` (mapa de servicios) y `bylonis_traces.trace_summary` (rango y número de
spans de un trace) se llenan por vistas materializadas desde `bylonis_index_v3`, que ya lleva `org_id`, pero las tablas no
tenían la columna ni row policy. En un tenant MSP, `POST /api/v1/dependency_graph` de cada hija devolvía el grafo de
**todas** (mismos nodos y aristas, también los servicios de las demás). Se vio al cargar telemetría real en tres hijas de
noc. Los nombres de servicio y sus relaciones de llamada se filtraban; el contenido de spans, logs y métricas, no.

La fase 3 los dejó como pendientes con el argumento «trace_id es único global»: cierto para `trace_summary`, pero la fila
sigue siendo legible por cualquier hija con la policy ausente, y `dependency_graph_minutes_v2` agrega sin org.

## 2. Migración 1016 (`bylonis_traces`)

Misma técnica que la fase 3 (`ADD COLUMN IF NOT EXISTS org_id` + `MODIFY ORDER BY (<clave>, org_id)` en un solo `ALTER`
sobre la tabla local, `ADD COLUMN` en la `distributed_`), y después `MODIFY QUERY` de las 4 MVs (columna antes que MVs).

| Tabla | ORDER BY nuevo |
|---|---|
| `dependency_graph_minutes_v2` | timestamp, src, dest, deployment_environment, k8s_cluster_name, k8s_namespace_name, org_id |
| `trace_summary` | trace_id, org_id |

MVs que proyectan `org_id` y agrupan por él: `dependency_graph_minutes_db_calls_mv_v2`,
`dependency_graph_minutes_messaging_calls_mv_v2`, `dependency_graph_minutes_service_calls_mv_v2` (su self-join exige
`A.org_id = B.org_id`, para no emparejar un span padre de una org con un hijo de otra) y `trace_summary_mv`.

El `down` devuelve las 4 MVs a su query anterior; la columna y la clave se quedan (no se puede quitar una columna de la
clave). Se puede repetir en cualquier estado, como las de la fase 3.

Orden de despliegue: **migrador primero, luego collector**. No cambia ningún exporter: estas tablas solo las llenan las MVs.

## 3. Filas anteriores

Las filas que ya había quedan con `org_id = ''`. Con row policy, ninguna hija las ve; en un tenant sin hijas (standalone)
no hay policy y siguen sirviendo tal cual, así que **solo un tenant MSP necesita reconstruirlas**. Reconstrucción desde
`bylonis_index_v3` (la fuente de verdad), por días para acotar el self-join, tras la migración y con las MVs ya nuevas:

```sql
-- 1) vaciar lo mezclado (en un tenant MSP la mezcla no sirve a nadie)
TRUNCATE TABLE bylonis_traces.dependency_graph_minutes_v2;
TRUNCATE TABLE bylonis_traces.trace_summary;

-- 2) trace_summary: una fila por (trace, org)
INSERT INTO bylonis_traces.trace_summary (trace_id, start, end, num_spans, org_id)
SELECT trace_id, min(timestamp), max(timestamp), toUInt64(count()), org_id
FROM bylonis_traces.bylonis_index_v3 GROUP BY trace_id, org_id;

-- 3) mapa de servicios: llamadas a bases de datos y mensajería (una consulta por cada dest de abajo)
INSERT INTO bylonis_traces.dependency_graph_minutes_v2
  (src, dest, duration_quantiles_state, error_count, total_count, timestamp, deployment_environment, k8s_cluster_name, k8s_namespace_name, org_id)
SELECT resource_string_service$$name, attribute_string_db$$system, quantilesState(0.5, 0.75, 0.9, 0.95, 0.99)(toFloat64(duration_nano)),
       countIf(status_code = 2), count(*), toStartOfMinute(timestamp),
       resources_string['deployment.environment'], resources_string['k8s.cluster.name'], resources_string['k8s.namespace.name'], org_id
FROM bylonis_traces.bylonis_index_v3
WHERE attribute_string_db$$system != '' AND kind != 2
GROUP BY timestamp, resource_string_service$$name, attribute_string_db$$system, resources_string['deployment.environment'],
         resources_string['k8s.cluster.name'], resources_string['k8s.namespace.name'], org_id;
-- idem con attribute_string_messaging$$system, y las llamadas entre servicios (self-join con A.org_id = B.org_id) por día.
```

El detalle exacto de cada consulta (y la comprobación de recuentos) está en bylonis/bylonis, `docs/msp/` del plan de cada tenant.

## 4. Row policies

`bylonis_traces.dependency_graph_minutes_v2` y `bylonis_traces.trace_summary` (y sus `distributed_`) entran en la lista de
`scripts/ops/msp-create-org-policies.sh` de bylonis/bylonis; `verify` falla si una tabla con `org_id` no tiene policy.

## 5. No cubiertas

`durationSort` y `span_attributes` (trazas) están vacías y ninguna ruta de la API las lee (la tabla de duración se asigna
en el reader pero no se consulta): sin fuga, no necesitan `org_id`. `samples_v2` y `time_series_v2` son legado sin lecturas.
Las `usage` de los tres esquemas son medición del despliegue, no telemetría de cliente; `capacity_daily` y `capacity_series`
agregan consumo del despliegue (se revisa con bylonis/bylonis#35).
