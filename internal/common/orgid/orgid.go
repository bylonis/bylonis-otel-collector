// Package orgid extrae la organizacion (EPIC MSP, ADR-001 D3) del resource de
// la telemetria. La org la estampa el collector/receptor autenticado en el
// atributo de resource `bylonis.org_id`; si no existe, org_id es ” y el
// comportamiento es el de siempre.
package orgid

import (
	"encoding/json"
	"strings"

	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/bylonis/bylonis-otel-collector/constants"
)

// FromAttributes devuelve bylonis.org_id de un mapa de atributos (” si no existe).
func FromAttributes(attrs pcommon.Map) string {
	v, ok := attrs.Get(constants.OrgIDResourceAttribute)
	if !ok {
		return ""
	}
	return v.AsString()
}

// FromResource devuelve bylonis.org_id de un resource (” si no existe).
func FromResource(res pcommon.Resource) string {
	return FromAttributes(res.Attributes())
}

// FromStringMap devuelve bylonis.org_id de un mapa string->string (” si no existe).
func FromStringMap(m map[string]string) string {
	return m[constants.OrgIDResourceAttribute]
}

// FromResourceJSON extrae bylonis.org_id del JSON de labels de un resource.
func FromResourceJSON(resourceJSON string) string {
	if !strings.Contains(resourceJSON, constants.OrgIDResourceAttribute) {
		return ""
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(resourceJSON), &m); err != nil {
		return ""
	}
	return m[constants.OrgIDResourceAttribute]
}
