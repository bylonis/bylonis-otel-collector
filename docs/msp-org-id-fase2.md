# MSP fase 2: `org_id` en metricas, meter y trazas

Parte de bylonis/bylonis#1598 y #1603. Continua la fase 1 (logs, migracion 1006, PR #25 con
`docs/msp-org-id.md`). Mismo patron: columna `org_id LowCardinality(String) DEFAULT ''`, fuera
de la clave de ordenacion, y el exporter la rellena con el atributo de resource `bylonis.org_id`
(`''` si no existe: sin cambios para houston/lumina). Constantes en `constants/org.go` (identicas
a las de la fase 1) y helpers en `internal/common/orgid`.

## 1. Migraciones (ids por base de datos)

El id 1007 propuesto ya existe en `bylonis_metrics`, asi que se usa el siguiente libre de cada lista:

| BD | id | Tablas con `ADD COLUMN IF NOT EXISTS org_id` (+ `distributed_`) | MVs modificadas (`MODIFY QUERY`) |
|---|---|---|---|
| bylonis_metrics | 1010 | samples_v4, exp_hist, time_series_v4, _6hrs, _1day, _1week, samples_v4_agg_5m, samples_v4_agg_30m, metadata | samples_v4_agg_5m_mv / _30m_mv (org_id en SELECT y GROUP BY), time_series_v4_6hrs_mv / _1day_mv / _1week_mv |
| bylonis_traces | 1014 | bylonis_index_v3, bylonis_error_index_v2, traces_v3_resource | (ninguna) |
| bylonis_meter | 6 | samples, samples_agg_1d | samples_agg_1d_mv (org_id en SELECT y GROUP BY) |

Todas son `ON CLUSTER`, idempotentes y de solo metadatos (no mutan datos). Las columnas se añaden
antes de modificar las MVs; el `down` revierte las MVs a su query anterior y luego borra columnas.
Los alias distribuidos heredados de trazas ya no existen (los elimina la migracion 1013 de trazas).

Orden de despliegue: **migrator primero**. Los INSERT de los exporters incluyen `org_id` (y los de
`traces_v3_resource`/`bylonis_error_index_v2`, que no llevan lista de columnas, añaden un argumento),
asi que un collector nuevo contra un esquema sin migrar falla al preparar el batch.

## 2. Exporters

- `bylonisclickhousemetrics`: `org_id` en `samples_v4`, `time_series_v4`, `exp_hist` y `metadata`. Se estampa por
  resource en `prepareBatch` (`batch.stampOrgID`), sin tocar los `process*`.
- `bylonisclickhousemeter`: `org_id` en `samples` (consumo facturable; el INSERT tenia un `?` de mas, ahora
  coincide columnas/placeholders).
- `clickhousetracesexporter`: `org_id` en `bylonis_index_v3` (span), `bylonis_error_index_v2` y
  `traces_v3_resource` (a partir del JSON de labels del resource).

## 3. Tablas de claves/atributos: evaluacion

> Resuelto en la fase 3 (`docs/msp-org-id-fase3.md`): ClickHouse SI permite añadir una columna nueva al final del
> ORDER BY en el mismo ALTER que la crea, asi que no hacen falta tablas `_v2`. Lo de abajo es el analisis original.

No se tocan en esta fase. Su ORDER BY es (nombre, tipo, valor...) sin fingerprint, asi que dos orgs con la
misma clave colapsan en una fila de `ReplacingMergeTree`:

| Tabla | BD | Estado |
|---|---|---|
| logs_attribute_keys, logs_resource_keys (+MVs v1) | bylonis_logs | pendiente |
| tag_attributes_v2 | bylonis_logs, bylonis_traces | pendiente |
| span_attributes_keys, top_level_operations | bylonis_traces | pendiente |
| metadata (metricas; ya lleva `org_id` fuera de la clave), updated_metadata | bylonis_metrics | pendiente: org en ORDER BY |
| field_keys, attributes_metadata (este ya diferencia por fingerprint) | bylonis_metadata | pendiente |
| trace_summary (MV por trace_id), root_operations, dependency_graph_minutes*, capacity_* | traces/metrics | revisar; trace_id es unico global, el resto agrega sin org |

Por que no se recrean ya: (a) ClickHouse no permite cambiar el ORDER BY de una tabla existente; hay que crear
`<tabla>_v2` con `org_id` al inicio, copiar con `INSERT SELECT` y `EXCHANGE TABLES`; (b) el backend (queries de
autocompletado/atributos) y los exporters leen y escriben esas tablas por nombre, de modo que un cambio solo
en el collector dejaria los datos nuevos en una tabla que el backend no lee; (c) la columna `org_id` ya esta
en las tablas de datos, asi que la aislacion por row policy funciona; lo que falta es solo la desduplicacion
de claves entre orgs.

Plan propuesto (fase 2b, necesita cambios coordinados en backend):
1. Crear `*_v2` con `org_id` al inicio del ORDER BY (instalaciones nuevas: directamente en la migracion de
   creacion de esquema; existentes: tabla paralela + `INSERT SELECT` con `org_id=''` + `EXCHANGE TABLES`).
2. El exporter escribe en la v2 (flag) y el backend lee de la v2 con la row policy.
3. Retirar la tabla antigua tras una release (politica de compat).
Son tablas pequeñas: el coste de la copia es bajo.

## 4. Riesgos y pendiente

- Filas antiguas quedan con `org_id=''`: la row policy las ocultaria a las orgs hijas; hace falta backfill
  (o policy para la org raiz) antes de activar el modo msp (fase 4).
- Las MVs `capacity_*` y la tabla `usage` no llevan `org_id` (no son telemetria de cliente).
- Pendiente: estampado/sobrescritura de `bylonis.org_id` en el receptor autenticado (fase 3), tablas de claves
  (2b), backfill, row policies y benchmark.
