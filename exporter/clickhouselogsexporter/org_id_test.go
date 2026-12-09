package clickhouselogsexporter

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/bylonis/bylonis-otel-collector/constants"
	"github.com/bylonis/bylonis-otel-collector/utils/fingerprint"
)

func TestOrgIDFromResource(t *testing.T) {
	r := pcommon.NewResource()
	assert.Equal(t, "", orgIDFromResource(r))
	r.Attributes().PutStr(constants.OrgIDResourceAttribute, "org-a")
	assert.Equal(t, "org-a", orgIDFromResource(r))
}

func TestOrgIDFromResourceJSON(t *testing.T) {
	assert.Equal(t, "", orgIDFromResourceJSON(`{"service.name":"x"}`))
	assert.Equal(t, "org-b", orgIDFromResourceJSON(`{"service.name":"x","bylonis.org_id":"org-b"}`))
	assert.Equal(t, "", orgIDFromResourceJSON(`not json bylonis.org_id`))
}

// Dos orgs con las mismas etiquetas deben tener fingerprints distintos, y sin
// org el fingerprint no cambia respecto al comportamiento anterior.
func TestResourceFingerprintDiffersPerOrg(t *testing.T) {
	base := map[string]any{"service.name": "api", "host.name": "h1"}
	withOrg := func(o string) map[string]any {
		m := map[string]any{constants.OrgIDResourceAttribute: o}
		for k, v := range base {
			m[k] = v
		}
		return m
	}
	h := fingerprint.ResourceHierarchy()
	fa := fingerprint.CalculateFingerprint(withOrg("a"), h)
	fb := fingerprint.CalculateFingerprint(withOrg("b"), h)
	assert.NotEqual(t, fa, fb)
	assert.NotEqual(t, fa, fingerprint.CalculateFingerprint(base, h))
}

func TestInsertTemplatesIncludeOrgID(t *testing.T) {
	for name, tpl := range map[string]string{"logs": insertLogsSQLTemplateV2, "logsJSON": insertLogsSQLTemplateV2WithBodyJSON, "resource": insertLogsResourceSQLTemplate} {
		cols := strings.Count(tpl[:strings.Index(tpl, ") VALUES")], ",") + 1
		ph := strings.Count(tpl[strings.Index(tpl, "VALUES"):], "?")
		assert.Equal(t, cols, ph, name)
		assert.Contains(t, tpl, "org_id", name)
	}
}
