package bylonisclickhousemetrics

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/zap"

	internalmetadata "github.com/bylonis/bylonis-otel-collector/exporter/bylonisclickhousemetrics/internal/metadata"
	"github.com/bylonis/bylonis-otel-collector/pkg/pdatagen/pmetricsgen"
)

func newOrgIDTestExporter(t *testing.T) *clickhouseMetricsExporter {
	exp, err := NewClickHouseExporter(
		WithLogger(zap.NewNop()),
		WithConfig(&Config{}),
		WithMeter(noop.NewMeterProvider().Meter(internalmetadata.ScopeName)),
	)
	require.NoError(t, err)
	return exp
}

func TestPrepareBatchOrgID(t *testing.T) {
	exp := newOrgIDTestExporter(t)

	metrics := pmetricsgen.GenerateHistogramMetrics(1, 1, 1, 1, 1, 0, 0)
	metrics.ResourceMetrics().At(0).Resource().Attributes().PutStr("bylonis.org_id", "org-a")
	batch := exp.prepareBatch(context.Background(), metrics)
	require.NotEmpty(t, batch.samples)
	require.NotEmpty(t, batch.ts)
	require.NotEmpty(t, batch.metadata)
	for _, s := range batch.samples {
		require.Equal(t, "org-a", s.orgID)
	}
	for _, s := range batch.ts {
		require.Equal(t, "org-a", s.orgID)
	}
	for _, s := range batch.metadata {
		require.Equal(t, "org-a", s.orgID)
	}
}

func TestPrepareBatchOrgIDExponentialHistogram(t *testing.T) {
	exp := newOrgIDTestExporter(t)
	exp.enableExpHist = true
	metrics := pmetricsgen.GenerateExponentialHistogramMetrics(2, 1, 1, 1, 1, 22, 0, 0)
	metrics.ResourceMetrics().At(0).Resource().Attributes().PutStr("bylonis.org_id", "org-e")
	batch := exp.prepareBatch(context.Background(), metrics)
	require.NotEmpty(t, batch.expHist)
	for _, e := range batch.expHist {
		require.Equal(t, "org-e", e.orgID)
	}
}

// Cada resource lleva su propia org aunque compartan batch.
func TestPrepareBatchOrgIDPerResource(t *testing.T) {
	exp := newOrgIDTestExporter(t)
	metrics := pmetricsgen.GenerateGaugeMetrics(1, 1, 1, 1, 1, 0, 0)
	other := pmetricsgen.GenerateGaugeMetrics(1, 1, 1, 1, 1, 0, 0)
	other.ResourceMetrics().MoveAndAppendTo(metrics.ResourceMetrics())
	require.Equal(t, 2, metrics.ResourceMetrics().Len())
	metrics.ResourceMetrics().At(0).Resource().Attributes().PutStr("bylonis.org_id", "org-a")
	// el segundo resource no tiene org
	batch := exp.prepareBatch(context.Background(), metrics)
	orgs := map[string]int{}
	for _, s := range batch.samples {
		orgs[s.orgID]++
	}
	require.Greater(t, orgs["org-a"], 0)
	require.Greater(t, orgs[""], 0)
	require.Len(t, orgs, 2)
}

func TestInsertSQLIncludesOrgID(t *testing.T) {
	for name, tmpl := range map[string]string{"samples": samplesSQLTmpl, "ts": timeSeriesSQLTmpl, "exp_hist": expHistSQLTmpl, "metadata": metadataSQLTmpl} {
		cols := tmpl[strings.Index(tmpl, "(")+1 : strings.Index(tmpl, ")")]
		require.True(t, strings.HasSuffix(cols, "org_id"), name)
		require.Equal(t, strings.Count(cols, ",")+1, strings.Count(tmpl[strings.Index(tmpl, "VALUES"):], "?"), name)
	}
}
