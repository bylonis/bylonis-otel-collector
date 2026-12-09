package orgid

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/collector/pdata/pcommon"
)

func TestFromResource(t *testing.T) {
	res := pcommon.NewResource()
	assert.Equal(t, "", FromResource(res))
	res.Attributes().PutStr("bylonis.org_id", "org-a")
	assert.Equal(t, "org-a", FromResource(res))
}

func TestFromResourceJSON(t *testing.T) {
	assert.Equal(t, "", FromResourceJSON(`{"service.name":"x"}`))
	assert.Equal(t, "org-b", FromResourceJSON(`{"service.name":"x","bylonis.org_id":"org-b"}`))
	assert.Equal(t, "", FromResourceJSON(`not json bylonis.org_id`))
}

func TestFromStringMap(t *testing.T) {
	assert.Equal(t, "", FromStringMap(map[string]string{"a": "b"}))
	assert.Equal(t, "o", FromStringMap(map[string]string{"bylonis.org_id": "o"}))
}
