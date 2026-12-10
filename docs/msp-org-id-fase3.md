# MSP fase 3: `org_id` en las tablas de claves/atributos (autocompletado)

Parte de bylonis/bylonis#1598 y #1603. Cierra el punto 3 de `docs/msp-org-id-fase2.md` ("tablas de
claves/atributos"). La suite de fuga cruzada encontro una fuga real: `GET /fields/values` de un usuario de la
org A devolvia VALORES de atributos de la org B, porque estas tablas no tenian `org_id` ni row policy.

## 1. Lo que la fase 2 daba por imposible y si se puede

ClickHouse no permite modificar el ORDER BY de una tabla existente, SALVO un caso: en UN SOLO `ALTER` se
puede crear una columna NUEVA y añadirla AL FINAL de la clave de ordenacion. Verificado en un ClickHouse
25.5.6 real (cluster de un shard, `ReplicatedReplacingMergeTree`, `ReplicatedAggregatingMergeTree`,
`ReplicatedMergeTree`, `ON CLUSTER`):

```sql
ALTER TABLE db.t ON CLUSTER c ADD COLUMN IF NOT EXISTS org_id LowCardinality(String),
                              MODIFY ORDER BY (<clave actual>, org_id)
```

Resultados de la prueba:

- Solo metadatos: no reescribe partes, no hay mutacion.
- Dos filas con la misma clave y orgs distintas coexisten tras `OPTIMIZE ... FINAL`; la misma org si colapsa.
- Las filas antiguas quedan con `org_id = ''` (default del tipo).
- Repetir el ALTER cuando ya esta aplicado no falla (idempotente).
- Las `Distributed` siguen funcionando con solo `ADD COLUMN` (sin ORDER BY).
- Restricciones que NO se pueden saltar: (a) la columna NO puede llevar `DEFAULT <expresion>` (error 36
  "Newly added column org_id has a default expression"): se usa el default del tipo, que para String es `''`;
  (b) la columna tiene que ser NUEVA en ese mismo ALTER ("Existing column org_id is used in the expression
  that was added to the sorting key"); (c) no hay `down` posible para la clave (una columna de la clave no se
  puede quitar), asi que las migraciones solo tienen down donde es posible (MVs).

Implementacion: operacion `AlterTableAddColumnToOrderBy` (sincrona, `ForceMigrate`) en
`cmd/bylonisschemamigrator/schema_migrator/org_id_migrations_phase3.go`. Ademas se ejecuto TODA la secuencia
de migraciones de este repo (squashed + listas de logs v2, metricas, trazas y metadata, con
`ON CLUSTER` y replicacion) contra ese ClickHouse y las claves quedaron como se indica abajo.

## 2. Migraciones (ids por base de datos / lista)

| Lista | id | Tablas |
|---|---|---|
| LogsMigrations y LogsMigrationsV2 | 1007 | bylonis_logs: `logs_attribute_keys`, `logs_resource_keys`, `tag_attributes_v2` |
| LogsMigrationsV2 | 2002 | bylonis_metadata: `field_keys` (solo existe en el flujo v2) |
| MetricsMigrations | 1011 | bylonis_metrics: `metadata`, `updated_metadata` |
| TracesMigrations | 1015 | bylonis_traces: `tag_attributes_v2`, `span_attributes_keys`, `top_level_operations` (+ MVs) |
| MetadataMigrations | 1002 | bylonis_metadata: `attributes_metadata` (solo columna) |

Cada tabla local con `ADD COLUMN + MODIFY ORDER BY (<clave>, org_id)` y su `distributed_<tabla>` con
`ADD COLUMN`. Claves resultantes:

| Tabla | ORDER BY nuevo |
|---|---|
| logs_attribute_keys, logs_resource_keys | name, datatype, org_id |
| tag_attributes_v2 (logs y trazas) | tag_key, tag_type, tag_data_type, string_value, number_value, org_id |
| field_keys | signal, field_context, field_name, field_data_type, org_id |
| metadata (metricas) | temporality, metric_name, attr_name, attr_type, attr_datatype, attr_string_value, org_id |
| updated_metadata | metric_name, org_id |
| span_attributes_keys | tagKey, tagType, dataType, isColumn, org_id |
| top_level_operations | serviceName, name, org_id |

Casos especiales:

- **metrics.metadata**: la migracion 1010 (fase 2) ya le habia añadido `org_id` (con DEFAULT, fuera de la
  clave) y ClickHouse no deja meter en la clave una columna existente. La migracion 1011 hace `DROP COLUMN IF
  EXISTS org_id` y luego el ALTER de arriba. Es seguro: es una tabla derivada que los exporters repueblan al
  reportar (TTL 30 dias) y hasta ahora nada estampa org (todo `''`). `distributed_metadata` ya tiene la
  columna y no se toca. La 1011 se puede repetir en cualquier estado (#31): si se interrumpe DESPUES del
  ALTER y antes de registrarse, el reintento se salta el DROP porque `org_id` ya esta en la clave (el DROP
  comprueba `system.columns.is_in_sorting_key` antes de ejecutarse, `SkippableOperation`); el resto de pasos
  ya eran repetibles. La 1007 y la 1015 solo hacen `ADD COLUMN IF NOT EXISTS + MODIFY ORDER BY` con la clave
  final, `ADD COLUMN IF NOT EXISTS` y `MODIFY QUERY`, que ClickHouse acepta sin cambios cuando ya estan
  aplicados (probado en 25.5.6 con `ON CLUSTER` y tablas Replicated).
- **top_level_operations**: la alimentan las MVs `root_operations` y `sub_root_operations` (desde
  `bylonis_index_v3`, que ya lleva `org_id`). La migracion 1015 las modifica (`MODIFY QUERY`) para proyectar
  `org_id`; el self-join de `sub_root_operations` exige `A.org_id = B.org_id`. El down devuelve las MVs a su
  query anterior (las columnas de la clave se quedan).
- **attributes_metadata** (bylonis_metadata): su clave ya incluye `resource_fingerprint`/`attrs_fingerprint`,
  que llevan la org, asi que no colapsa; solo recibe la columna (`DEFAULT ''`, fuera de la clave) porque la
  row policy necesita la columna.
- **logs_attribute_keys / logs_resource_keys y sus MVs v1** (`attribute_keys_*_final_mv`,
  `resource_keys_*`): en el flujo v2 las MVs estan borradas (1000); en el v1 leen de la tabla legada `logs`
  (sin `org_id`) y escribirian `org_id = ''`. No se tocan.

Orden de despliegue: **migrator primero, luego collector**. Los INSERT de las tablas de claves no llevan
lista de columnas (`INSERT INTO db.tabla`), asi que un collector nuevo contra un esquema sin migrar falla al
añadir la columna extra.

## 3. Exporters

Todos leen `bylonis.org_id` del resource (`internal/common/orgid`, `''` si no existe: comportamiento actual).

- `clickhouselogsexporter`: `logs_attribute_keys`, `logs_resource_keys` y `tag_attributes_v2` escriben `org_id`
  como ultima columna.
- `clickhousetracesexporter`: `span_attributes_keys` y `tag_attributes_v2` (tags de span y campos de span).
- `metadataexporter`: `attributes_metadata` (logs, trazas y metricas) y, en el writer JSON de body de logs,
  `tag_attributes_v2` y `field_keys` (este con lista de columnas explicita; un acumulador de tipos por org).
- `bylonisclickhousemetrics`: `metadata` ya escribia `org_id` desde la fase 2; ahora ademas va en la clave.

**Caches en memoria de claves ya vistas**: la cache `keysCache` del exporter de logs y de trazas (y los mapas
de dedup por batch de trazas) se indexaban solo por nombre/tipo, de modo que la segunda org con la misma clave
no habria insertado sus filas. Ahora la clave de cache incluye la org (`utils.OrgScopedKey`; con org vacia la
clave no cambia). Cubierto por `TestKeysCacheIsPerOrg` (logs) y `TestWriteTagBatchV3KeysCacheIsPerOrg` (trazas).
La cache del exporter de metricas (`makeCacheKey(fingerprint, bucket)`) ya es por org porque el fingerprint
del resource incluye `bylonis.org_id`.

## 4. Tablas cubiertas y no cubiertas

Cubiertas (org en la clave): las 9 de la tabla de la seccion 2. Con columna pero sin cambiar clave:
`attributes_metadata`.

No cubiertas / pendientes:

| Tabla | Razon | Plan |
|---|---|---|
| `jsontypeexporter` -> `distributed_field_keys` | inserta `(path, type, last_seen)`, columnas que no existen en `field_keys`; es codigo heredado que hoy no puede escribir; no escribe org | si se reactiva, escribir `org_id` o eliminarlo |
| `updated_metadata` (escritor) | la escribe el backend (metadata editada de metricas), no el collector; la clave ya admite la org | el backend debe escribir `org_id` (la org del usuario) y filtrar por ella |
| `trace_summary` (MV por trace_id), `dependency_graph_minutes*`, `capacity_*` | trace_id es unico global; el resto agrega sin org | revisar en la fase de row policies/benchmark; `capacity_*` y `usage` no son telemetria de cliente |
| `column_evolution_metadata` | esquema de columnas, no datos de cliente | sin cambios |
| Consultas de "claves a saltar" por cardinalidad (`doFetchShouldSkipKeys`, `fetchSkipKeys`) | agregan `uniq(valor)` de todas las orgs; una org muy cardinal puede hacer que se omita la clave tambien para otra (no filtra datos, solo afecta al muestreo de valores) | si hace falta, agrupar por `org_id` |
| Filas antiguas (`org_id = ''`) | siguen en las tablas; la row policy las ocultaria a las orgs hijas | backfill o policy para la org raiz antes del modo msp |

## 5. Row policies que debe crear el backend/provisionado

Para cada tabla (local y `distributed_*`) y cada usuario de org:

```sql
CREATE ROW POLICY <nombre> ON CLUSTER <cluster> ON <db>.<tabla>
  USING org_id = getSetting('SQL_bylonis_org') TO <usuario>;
```

Tablas nuevas de esta fase que necesitan policy (y su `distributed_<tabla>`):

- bylonis_logs: `logs_attribute_keys`, `logs_resource_keys`, `tag_attributes_v2`
- bylonis_traces: `tag_attributes_v2`, `span_attributes_keys`, `top_level_operations`
- bylonis_metrics: `metadata`, `updated_metadata`
- bylonis_metadata: `field_keys`, `attributes_metadata`

Ademas de las de las fases 1 y 2 (logs_v2, logs_v2_resource, tablas de metricas, meter y trazas).
