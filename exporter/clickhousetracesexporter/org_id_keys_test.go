package clickhousetracesexporter

import (
	"context"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/jellydator/ttlcache/v3"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/zap"
)

// fakeBatch recoge los Append de un INSERT.
type fakeBatch struct {
	driver.Batch
	rows [][]any
}

func (b *fakeBatch) Append(v ...any) error { b.rows = append(b.rows, v); return nil }
func (b *fakeBatch) Send() error           { return nil }
func (b *fakeBatch) Close() error          { return nil }

type fakeConn struct {
	clickhouse.Conn
	batches map[string]*fakeBatch
}

func (c *fakeConn) PrepareBatch(_ context.Context, query string, _ ...driver.PrepareBatchOption) (driver.Batch, error) {
	b := &fakeBatch{}
	c.batches[query] = b
	return b, nil
}

func newTagTestWriter(conn *fakeConn) *SpanWriter {
	hist, _ := noop.NewMeterProvider().Meter("t").Float64Histogram("h")
	return &SpanWriter{
		logger:            zap.NewNop(),
		db:                conn,
		traceDatabase:     "bylonis_traces",
		attributeTableV2:  defaultAttributeTableV2,
		attributeKeyTable: defaultAttributeKeyTable,
		durationHistogram: hist,
		keysCache:         ttlcache.New(ttlcache.WithTTL[string, struct{}](ttlcache.NoTTL)),
	}
}

func orgSpan(org string) *SpanV3 {
	return &SpanV3{
		OrgID: org,
		Name:  "op",
		SpanAttributes: []SpanAttribute{
			{Key: "http.method", TagType: "tag", DataType: "string", StringValue: "GET"},
		},
	}
}

// La cache de claves ya vistas incluye la org: la segunda org con la misma clave
// debe insertar sus filas (si no, perderia su autocompletado). Una org repetida
// en otro batch no vuelve a insertar la clave.
func TestWriteTagBatchV3KeysCacheIsPerOrg(t *testing.T) {
	conn := &fakeConn{batches: map[string]*fakeBatch{}}
	w := newTagTestWriter(conn)
	keyQuery := "INSERT INTO bylonis_traces." + defaultAttributeKeyTable
	tagQuery := "INSERT INTO bylonis_traces." + defaultAttributeTableV2

	require.NoError(t, w.writeTagBatchV3(context.Background(), []*SpanV3{orgSpan("org-a"), orgSpan("org-b")}))
	keys := conn.batches[keyQuery].rows
	require.Len(t, keys, 2)
	require.Equal(t, "org-a", keys[0][len(keys[0])-1])
	require.Equal(t, "org-b", keys[1][len(keys[1])-1])

	// tag_attributes_v2: mismo valor en dos orgs => dos filas, cada una con su org al final
	var orgs []any
	for _, r := range conn.batches[tagQuery].rows {
		if r[1] == "http.method" {
			orgs = append(orgs, r[len(r)-1])
		}
	}
	require.ElementsMatch(t, []any{"org-a", "org-b"}, orgs)

	// segundo batch de org-a: la clave ya esta en cache; org-c si inserta
	require.NoError(t, w.writeTagBatchV3(context.Background(), []*SpanV3{orgSpan("org-a"), orgSpan("org-c")}))
	keys = conn.batches[keyQuery].rows
	require.Len(t, keys, 1)
	require.Equal(t, "org-c", keys[0][len(keys[0])-1])

	// sin org: columna '' y comportamiento anterior
	require.NoError(t, w.writeTagBatchV3(context.Background(), []*SpanV3{orgSpan("")}))
	keys = conn.batches[keyQuery].rows
	require.Len(t, keys, 1)
	require.Equal(t, "", keys[0][len(keys[0])-1])
}
