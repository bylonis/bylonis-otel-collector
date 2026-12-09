package bylonisclickhousemeter

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/bylonis/bylonis-otel-collector/pkg/pdatagen/pmetricsgen"
)

func TestPrepareBatchOrgID(t *testing.T) {
	exp, err := NewClickHouseExporter(zap.NewNop(), &Config{DSN: "tcp://localhost:9000?database=default"})
	require.NoError(t, err)
	defer func() { require.NoError(t, exp.Shutdown(context.Background())) }()

	// con org en el resource
	metrics := pmetricsgen.GenerateSumMetrics(1, 1, 1, 1, 1, 0, 0)
	metrics.ResourceMetrics().At(0).Resource().Attributes().PutStr("bylonis.org_id", "org-a")
	batch := exp.prepareBatch(context.Background(), metrics)
	require.NotEmpty(t, batch.samples)
	for _, s := range batch.samples {
		require.Equal(t, "org-a", s.orgID)
	}

	// sin org: comportamiento actual
	metrics = pmetricsgen.GenerateSumMetrics(1, 1, 1, 1, 1, 0, 0)
	batch = exp.prepareBatch(context.Background(), metrics)
	require.NotEmpty(t, batch.samples)
	for _, s := range batch.samples {
		require.Equal(t, "", s.orgID)
	}
}

func TestSamplesSQLIncludesOrgID(t *testing.T) {
	require.True(t, strings.Contains(samplesSQLTmpl, "value, org_id)"))
	// una columna por placeholder
	require.Equal(t, 11, strings.Count(samplesSQLTmpl, "?"))
}
