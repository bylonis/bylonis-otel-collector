package clickhouselogsexporter

import (
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jellydator/ttlcache/v3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/bylonis/bylonis-otel-collector/utils"
)

type fakeBatch struct {
	driver.Batch
	rows [][]any
}

func (b *fakeBatch) Append(v ...any) error { b.rows = append(b.rows, v); return nil }

func lastArg(r []any) any { return r[len(r)-1] }

// La cache de claves ya vistas incluye la org: la segunda org con la misma clave
// debe insertar su fila en logs_attribute_keys/logs_resource_keys y en tag_attributes_v2.
func TestKeysCacheIsPerOrg(t *testing.T) {
	e := &clickhouseLogsExporter{
		logger:    zap.NewNop(),
		keysCache: ttlcache.New(ttlcache.WithTTL[string, struct{}](ttlcache.NoTTL)),
	}
	tags, attrKeys, resKeys := &fakeBatch{}, &fakeBatch{}, &fakeBatch{}
	attrs := attributeMap{StringData: map[string]string{"http.method": "GET"}}

	for _, org := range []string{"org-a", "org-b", "org-a", ""} {
		require.NoError(t, e.addAttrsToTagStatement(tags, attrKeys, resKeys, utils.TagTypeAttribute, attrs, nil, org))
		require.NoError(t, e.addAttrsToTagStatement(tags, attrKeys, resKeys, utils.TagTypeResource, attrs, nil, org))
	}

	orgsOf := func(b *fakeBatch) []any {
		var out []any
		for _, r := range b.rows {
			out = append(out, lastArg(r))
		}
		return out
	}
	// una fila de clave por org distinta (org-a repetida no reinserta)
	require.Equal(t, []any{"org-a", "org-b", ""}, orgsOf(attrKeys))
	require.Equal(t, []any{"org-a", "org-b", ""}, orgsOf(resKeys))
	// tag_attributes_v2 no usa cache: una fila por llamada, con la org al final
	require.Equal(t, []any{"org-a", "org-a", "org-b", "org-b", "org-a", "org-a", "", ""}, orgsOf(tags))
}
