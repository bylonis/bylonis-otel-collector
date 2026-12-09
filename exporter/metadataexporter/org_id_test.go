package metadataexporter

import (
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"

	"github.com/bylonis/bylonis-otel-collector/utils"
)

type orgFakeBatch struct {
	driver.Batch
	rows [][]any
}

func (b *orgFakeBatch) Append(v ...any) error { b.rows = append(b.rows, v); return nil }

func TestValueAccumulatorAppendsOrgID(t *testing.T) {
	b := &orgFakeBatch{}
	va := &valueAccumulator{
		stmt:             b,
		shouldSkipFromDB: func(string) bool { return false },
		shouldSkipUVT:    func(string) bool { return false },
		addToUVT:         func(string, any) {},
		orgID:            "org-a",
	}
	require.NoError(t, va.record("a.b", pcommon.NewValueStr("x"), utils.TagTypeBodyField, 1))
	require.NoError(t, va.record("n", pcommon.NewValueDouble(2), utils.TagTypeBodyField, 1))
	require.NoError(t, va.record("f", pcommon.NewValueBool(true), utils.TagTypeBodyField, 1))
	require.Len(t, b.rows, 3)
	for _, r := range b.rows {
		require.Len(t, r, 7)
		require.Equal(t, "org-a", r[6])
	}
}

func TestAppendTypeSetAppendsOrgID(t *testing.T) {
	ta := &typesAccumulator{}
	ta.record("body.path", maskString)
	b := &orgFakeBatch{}
	require.NoError(t, appendTypeSet(ta, "logs", "body", "org-b", b, 5))
	require.Len(t, b.rows, 1)
	require.Len(t, b.rows[0], 6)
	require.Equal(t, "org-b", b.rows[0][5])
}
