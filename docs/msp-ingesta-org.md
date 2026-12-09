# Ingesta con clave por organización (MSP)

Parte de bylonis/bylonis#1598 y #1604 (ADR-001, D3). Cada clave de ingesta OTLP pertenece a una organización
(`org_id`) y el collector estampa el atributo de resource `bylonis.org_id` con ella, sobrescribiendo lo que traiga el
cliente. Así el fingerprint de las series (que cubre los resource attributes) separa a dos orgs con las mismas etiquetas.

## Componentes

| Componente | Tipo | Función |
|---|---|---|
| `bylonis_ingest_auth` | extension (authenticator) | Autentica la clave del header, comprueba caducidad y `require_org`, y deja el org en el contexto de auth (`client.Info.Auth`, atributo `bylonis.org_id`). Vigila el fichero y recarga en caliente. |
| `bylonis_org_stamp` | processor (logs, métricas, trazas) | Elimina SIEMPRE el `bylonis.org_id` entrante en cada resource y, si la clave tiene org, lo fija con el de la clave. |

## Configuración

```yaml
extensions:
  bylonis_ingest_auth/ingest:
    filename: /etc/bylonis/ingest/keys
    require_org: true        # tenants msp: una clave sin org se rechaza. Por defecto false.
    # header: Authorization  # por defecto
    # scheme: Bearer         # por defecto

receivers:
  otlp:
    protocols:
      grpc: { auth: { authenticator: bylonis_ingest_auth/ingest } }
      http: { auth: { authenticator: bylonis_ingest_auth/ingest } }

processors:
  bylonis_org_stamp: {}

service:
  extensions: [bylonis_ingest_auth/ingest]
  pipelines:
    logs: { receivers: [otlp], processors: [bylonis_org_stamp, batch], exporters: [...] }
```

Reglas de colocación:

- `bylonis_org_stamp` va **antes** de `batch` (y de cualquier processor que re-agrupe): el contexto de auth se pierde
  al agrupar. Y antes de los exporters, que calculan el fingerprint.
- Solo en pipelines cuyo receiver usa `bylonis_ingest_auth`. En una pipeline sin auth el processor se limita a quitar
  cualquier `bylonis.org_id` (no hay org que estampar).
- Sustituye a `bearertokenauth/ingest`; el formato antiguo sigue valiendo (ver abajo).

## Formato del fichero de claves

Una clave por línea, UTF-8, separador TAB. Las líneas vacías y las que empiezan por `#` se ignoran.

```
nombre<TAB>caduca<TAB>clave[<TAB>org_id]
```

- `caduca`: `AAAA-MM-DD` (UTC; la clave vale todo ese día) o `-`/vacío para no caducar. La caducidad se evalúa al
  autenticar, no solo al escribir el fichero.
- `org_id`: opcional, sin espacios. Sin él la clave no estampa atributo (comportamiento actual) y, con
  `require_org: true`, se rechaza.
- Una línea sin TAB es una clave sin org (formato plano de `ingest/keys`: compatible hacia atrás).
- Las líneas mal formadas se descartan con un aviso en el log y nunca se aceptan.

Ejemplo:

```
# nombre	caduca	clave	org_id
acme-prod	2027-06-30	3f9c...e1	8c1d2a56-...-org-acme
acme-rotando	2026-12-31	a41b...07	8c1d2a56-...-org-acme
```

## Recarga en caliente

La extensión vigila el directorio del fichero (fsnotify) y recarga al crearse, modificarse o reemplazarse el fichero
(reemplazo atómico `mv`, como hace `ingest-key.sh`). Si la lectura falla, se conservan las claves anteriores. No hace
falta reiniciar. Una clave borrada del fichero deja de valer en cuanto se recarga.

## Lo que se garantiza

- Un cliente no puede declarar su org: `bylonis.org_id` entrante se elimina siempre; solo lo fija la clave.
- Un mensaje de error de auth nunca incluye la clave.

## Cómo lo generará el backend (otra tarea de #1604)

El backend es la fuente de verdad (PostgreSQL): tabla de claves de ingesta (`org_id`, nombre, hash o clave, caducidad,
estado). Para el collector genera el fichero con una línea por clave activa y no caducada, con la columna `org_id`,
y lo escribe de forma atómica (fichero temporal en el mismo directorio + `mv`, modo 0640, gid 0 como hoy) en la ruta
que monta el collector. Al crear, rotar o revocar una clave se regenera el fichero; no hay que tocar el collector.
Las claves del propio despliegue (tenant) y las extra (`extra-keys`) se pueden incluir sin org mientras el modo no sea
`msp`; en `msp` toda clave lleva org. Pendiente en el backend: ver el PR.
