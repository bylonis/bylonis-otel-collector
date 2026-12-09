package clickhousetracesexporter

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

func TestNewStructuredSpanV3OrgID(t *testing.T) {
	span := ptrace.NewSpan()
	scope := pcommon.NewInstrumentationScope()

	res := pcommon.NewResource()
	got, err := newStructuredSpanV3(0, "fp", span, "svc", res, scope, storageConfig{})
	require.NoError(t, err)
	require.Equal(t, "", got.OrgID)

	res.Attributes().PutStr("bylonis.org_id", "org-a")
	got, err = newStructuredSpanV3(0, "fp", span, "svc", res, scope, storageConfig{})
	require.NoError(t, err)
	require.Equal(t, "org-a", got.OrgID)
}

func TestInsertTraceSQLIncludesOrgID(t *testing.T) {
	cols := insertTraceSQLTemplateV2[strings.Index(insertTraceSQLTemplateV2, "(")+1 : strings.Index(insertTraceSQLTemplateV2, ")")]
	require.True(t, strings.HasSuffix(strings.TrimSpace(cols), "org_id"))
	values := insertTraceSQLTemplateV2[strings.Index(insertTraceSQLTemplateV2, "VALUES"):]
	require.Equal(t, strings.Count(cols, ",")+1, strings.Count(values, "?"))
}
