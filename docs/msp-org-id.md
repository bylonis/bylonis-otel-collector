# MSP: `org_id` en las tablas de telemetria del collector

Parte de bylonis/bylonis#1598 y #1603. ADR-001 (D2, D3): columna `org_id LowCardinality(String)`
en tablas compartidas, aislamiento con `ROW POLICY ... USING org_id = getSetting('SQL_bylonis_org')`.

## 1. Hallazgo critico: dedup por fingerprint

Los fingerprints se calculan con un hash de TODOS los atributos de resource:

- Logs/trazas: `utils/fingerprint.CalculateFingerprint` -> `FingerprintHash(attributes)` ordena y hashea
  todas las claves/valores del resource (la parte "legible" del prefijo solo usa la jerarquia conocida).
- Metricas/meter: `internal/common/fingerprint.NewFingerprint` encadena resource -> scope -> punto; el hash
  del resource incluye todos sus atributos.

Si dos orgs envian series/resources con las mismas etiquetas, hoy el fingerprint coincide y las tablas
`ReplacingMergeTree` (`time_series_v4*`, `logs_v2_resource`, `traces_v3_resource`, metadata, keys...) colapsan
las filas en un merge (perdida de datos y fuga de existencia de series entre orgs).

**Solucion adoptada (D3):** el collector estampa el atributo de resource `bylonis.org_id` (sobrescribiendo
cualquier valor del cliente) ANTES de llegar a los exporters. Como el hash cubre todos los atributos, el
fingerprint pasa a ser distinto por org sin tocar el algoritmo, y los labels JSON de `time_series`/`resource`
contienen la org. Sin atributo, el fingerprint es identico al actual (houston/lumina no cambian).
Esto lo comprueba `TestResourceFingerprintDiffersPerOrg`.

Quedan dos casos que el fingerprint NO resuelve y requieren `org_id` en la ORDER BY de tablas nuevas:
tablas de claves/atributos sin fingerprint (`logs_attribute_keys`, `logs_resource_keys`, `tag_attributes_v2`,
`span_attributes*`, `top_level_operations`, `metadata` de metricas, `attributes_metadata`, `field_keys`, ...).
Su ORDER BY es (nombre, tipo, ...): dos orgs con la misma clave colapsan en una fila, y la fila quedaria
con un solo `org_id`. Con `org_id` solo como columna fuera del sort key, la fila de una org "tapa" la otra.
Hay que re-crear esas tablas con `org_id` al inicio del ORDER BY (son pequenas) -> fase 2.

## 2. Inventario por señal

Convenciones: toda tabla local tiene su `distributed_<tabla>` (Distributed, `cityHash64(rand())` salvo
indicacion). BD: `bylonis_<señal>`. TTL por defecto 15 dias (logs/trazas), 30 (metricas), 1 año (meter).

### Metricas (`bylonis_metrics`)
| Tabla | Motor | ORDER BY | PARTITION | Notas |
|---|---|---|---|---|
| samples_v4 | MergeTree | env, temporality, metric_name, fingerprint, unix_milli | toDate(unix_milli/1000) | muestras; el fingerprint ya acota |
| time_series_v4 (+_6hrs, _1day, _1week) | ReplacingMergeTree | env, temporality, metric_name, fingerprint, unix_milli | idem | dedup por fingerprint -> necesita org en el fingerprint; `_6hrs/_1day/_1week` se llenan por MV (`time_series_v4_*_mv`, `*_separate_attrs`) |
| samples_v4_agg_5m / _30m | AggregatingMergeTree | env, temporality, metric_name, fingerprint, unix_milli | idem | MV `samples_v4_agg_*_mv` desde samples_v4: el GROUP BY debe incluir org_id |
| exp_hist | MergeTree | env, temporality, metric_name, fingerprint, unix_milli | idem | |
| metadata | AggregatingMergeTree | temporality, metric_name, attr_name, attr_type, attr_datatype, attr_string_value | last_reported | sin fingerprint: org en ORDER BY (fase 2) |
| updated_metadata | MergeTree | metric_name | - | metadata editada (por org en fase 2) |
| capacity_daily / capacity_series | Aggregating / Replacing | env, temporality, metric_name, fingerprint[, unix_milli] | mes | MVs `capacity_*_mv` |
| usage | MergeTree | tenant, collector_id, exporter_id, timestamp | - | uso interno del collector (TTL 3 dias); `tenant` ya existe |
| samples_v2 / time_series_v2 | legado | | | sin uso |

### Logs (`bylonis_logs`)
| Tabla | Motor | ORDER BY | PARTITION | Notas |
|---|---|---|---|---|
| logs_v2 | MergeTree | ts_bucket_start, resource_fingerprint, severity_text, timestamp, id | (toDate(ts), _retention_days, _retention_days_cold) | **fase 1** |
| logs_v2_resource | ReplacingMergeTree | labels, fingerprint, seen_at_ts_bucket_start | idem | **fase 1** (dedup seguro: labels y fingerprint llevan la org) |
| logs_attribute_keys / logs_resource_keys | ReplacingMergeTree | name, datatype | - | fase 2 (org en ORDER BY); MVs `attribute_keys_*_final_mv` / `resource_keys_*` (solo flujo v1) |
| tag_attributes_v2 | ReplacingMergeTree | tag_key, tag_type, tag_data_type, string_value, number_value | dia | fase 2 |
| usage | MergeTree | tenant, ... | | uso interno |
| bylonis_metadata.field_keys (flag v2) | ReplacingMergeTree | signal, field_context, field_name, field_data_type | dia | fase 2 |
| logs, tag_attributes (legado) | | | | sin uso |

### Trazas (`bylonis_traces`)
| Tabla | Motor | ORDER BY | Notas |
|---|---|---|---|
| bylonis_index_v3 | MergeTree | ts_bucket_start, resource_fingerprint, has_error, name, timestamp | fase 2 |
| traces_v3_resource | ReplacingMergeTree | labels, fingerprint, seen_at_ts_bucket_start | dedup seguro con org en labels |
| trace_summary (+MV) | AggregatingMergeTree | trace_id | agregado por trace_id: org en el MV |
| tag_attributes_v2 | ReplacingMergeTree | tag_key, tag_type, ... | fase 2 (org en ORDER BY) |
| dependency_graph_minutes_v2 (+3 MV), usage_explorer (+MV), top_level_operations, span_attributes(_keys), durationSort(+MV), las tablas heredadas v2 de trazas (índices de spans y de errores y spans) | varios (legado/v2) | | revisar cuales siguen escribiendose; los MV deben propagar org_id |

### Meter (`bylonis_meter`)
`samples` (MergeTree, temporality, metric_name, fingerprint, dia; TTL 1 año), `samples_agg_1d` (+MV
`samples_agg_1d_mv`). Es el consumo facturable: debe llevar org_id y la MV agrupar por el.

### Metadata y analitica
`bylonis_metadata.attributes_metadata` (Replacing; ORDER BY data_source, unix_milli, resource_fingerprint,
attrs_fingerprint -> el fingerprint lleva la org), `column_evolution_metadata` (global, sin org),
`bylonis_analytics.rule_state_history_v0` y `anomaly_evaluations_v0` (de la app, no de este collector: `rule_id`
ya es por org en PG; se estudia aparte).

## 3. ALTER y ORDER BY

ClickHouse no permite añadir una columna al inicio del ORDER BY de una tabla existente (solo se pueden
añadir columnas nuevas al final de la clave, y solo las creadas en el mismo ALTER). Opciones:

1. **Recomendada para tablas existentes:** `ADD COLUMN IF NOT EXISTS org_id LowCardinality(String) DEFAULT ''`
   fuera de la clave. Es metadata-only (instantanea, ON CLUSTER, idempotente) y las filas existentes quedan
   con `''`. Las consultas ya estan acotadas por `resource_fingerprint`/`fingerprint`, que (con la org en el
   hash) son disjuntos por org; la row policy filtra `org_id` como guarda adicional (PREWHERE sobre una columna
   LowCardinality barata). Coste esperado pequeño; medirlo en el benchmark del issue 1603.
   Backfill del org de la org actual: `ALTER TABLE ... UPDATE org_id = '<id>' WHERE org_id = ''` (mutacion
   pesada: hacerlo por particion/fuera de hora) o, mejor, `MODIFY COLUMN org_id DEFAULT '<id>'` para filas
   futuras y tratar `''` como "org raiz" en la policy durante la transicion.
2. **Instalaciones nuevas:** una migracion de "esquema nuevo" que crea las tablas con `org_id` al inicio del
   ORDER BY (`ts_bucket_start`/`fingerprint` despues). Para instalaciones existentes seria una tabla nueva +
   `INSERT SELECT` + `EXCHANGE TABLES`: costoso y solo si el benchmark lo exige.
3. Tablas pequeñas de claves/atributos: re-crear con org en el ORDER BY (necesario para el dedup, ver 1).

Riesgo del DEFAULT `''`: la policy `org_id = getSetting(...)` oculta las filas `''` a las hijas; el backfill o
una policy para la org raiz debe cubrirlas antes de activar el modo `msp`.

## 4. Estrategia por tabla

| Tabla / grupo | Fuente de org_id | Dedup | MV / agregado |
|---|---|---|---|
| logs_v2, logs_v2_resource | resource `bylonis.org_id` | fingerprint + labels con org | - |
| samples_v4, exp_hist | resource `bylonis.org_id` (campo nuevo en batch) | n/a | - |
| time_series_v4* | idem | fingerprint con org (hash del resource) | MVs 6hrs/1day/1week: copiar org_id |
| samples_v4_agg_*, capacity_*, meter agg | idem | n/a | MV: añadir org_id al SELECT y al GROUP BY |
| bylonis_index_v3, traces_v3_resource, trace_summary | resource `bylonis.org_id` | fingerprint con org | MV trace_summary |
| tablas de claves/atributos (ver §2) | resource/atributos del batch | org en ORDER BY (tabla nueva) | MVs de logs v1 |
| meter.samples | resource | n/a | agregado diario |

## 5. Riesgos
- Orden de despliegue: el exporter de logs INSERTa `org_id`; el migrator debe haber corrido antes (flujo
  normal: migrator primero). Un collector nuevo contra un esquema sin migrar falla al preparar el batch.
- Si algun cliente envia `bylonis.org_id` propio y no se sobrescribe antes, podria suplantar org: el receptor
  autenticado debe pisarlo (D3, pendiente en la extension de claves).
- `getSetting('SQL_bylonis_org')` en Distributed/MV: validado en spike; revisar de nuevo con MV encadenadas.
- Cardinalidad: `LowCardinality(String)` aguanta cientos de orgs; con millares evaluar `String` + skip index.
- Particiones: no se añade org a PARTITION BY (evita explosion de parts); retencion por org por mutacion/DROP.

## 6. Plan por fases
1. **Fase 1 (este PR):** migracion 1006 (`LogsMigrations` y `LogsMigrationsV2`): `org_id` en `logs_v2`,
   `logs_v2_resource` y sus Distributed; exporter de logs escribe `org_id` desde `bylonis.org_id` (vacio si no
   hay). Sin cambios para instalaciones sin el atributo.
2. **Fase 2:** metricas (samples/time_series/exp_hist, MVs agg) y meter; trazas; tablas de claves/atributos
   con org en ORDER BY; metadataexporter.
3. **Fase 3:** estampado/sobrescritura de `bylonis.org_id` en el receptor autenticado (D3), rechazo de claves
   sin org en modo `msp`.
4. **Fase 4:** backfill, row policies y benchmark (issue 1603).
