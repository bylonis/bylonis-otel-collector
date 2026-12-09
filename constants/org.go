package constants

// OrgIDResourceAttribute es el atributo de resource donde el collector (o el
// receptor autenticado) estampa la organizacion dueña de la telemetria
// (EPIC MSP, ADR-001 D3). Si no existe, org_id queda vacio y el comportamiento
// es el de siempre.
const OrgIDResourceAttribute = "bylonis.org_id"

// OrgIDColumn es el nombre de la columna de ClickHouse que guarda la org.
const OrgIDColumn = "org_id"
