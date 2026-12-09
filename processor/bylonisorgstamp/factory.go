// Package bylonisorgstamp stamps the resource attribute bylonis.org_id from the identity authenticated by
// bylonis_ingest_auth, overwriting whatever the client sent.
package bylonisorgstamp

import (
	"context"

	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor"
	"go.opentelemetry.io/collector/processor/processorhelper"

	"github.com/bylonis/bylonis-otel-collector/processor/bylonisorgstamp/internal/metadata"
)

// OrgAttribute is the resource attribute that carries the org.
const OrgAttribute = "bylonis.org_id"

// Config of the processor. It has no options.
type Config struct{}

// NewFactory creates the factory of the bylonis_org_stamp processor.
func NewFactory() processor.Factory {
	return processor.NewFactory(
		metadata.Type,
		func() component.Config { return &Config{} },
		processor.WithLogs(createLogs, metadata.LogsStability),
		processor.WithMetrics(createMetrics, metadata.MetricsStability),
		processor.WithTraces(createTraces, metadata.TracesStability),
	)
}

var caps = consumer.Capabilities{MutatesData: true}

// stamp removes any client-provided bylonis.org_id and sets the authenticated one, if the key has an org.
func stamp(ctx context.Context, res pcommon.Resource) {
	attrs := res.Attributes()
	attrs.Remove(OrgAttribute)
	if a := client.FromContext(ctx).Auth; a != nil {
		if org, ok := a.GetAttribute(OrgAttribute).(string); ok && org != "" {
			attrs.PutStr(OrgAttribute, org)
		}
	}
}

func createLogs(ctx context.Context, set processor.Settings, _ component.Config, next consumer.Logs) (processor.Logs, error) {
	return processorhelper.NewLogs(ctx, set, &Config{}, next, func(ctx context.Context, ld plog.Logs) (plog.Logs, error) {
		rl := ld.ResourceLogs()
		for i := 0; i < rl.Len(); i++ {
			stamp(ctx, rl.At(i).Resource())
		}
		return ld, nil
	}, processorhelper.WithCapabilities(caps))
}

func createMetrics(ctx context.Context, set processor.Settings, _ component.Config, next consumer.Metrics) (processor.Metrics, error) {
	return processorhelper.NewMetrics(ctx, set, &Config{}, next, func(ctx context.Context, md pmetric.Metrics) (pmetric.Metrics, error) {
		rm := md.ResourceMetrics()
		for i := 0; i < rm.Len(); i++ {
			stamp(ctx, rm.At(i).Resource())
		}
		return md, nil
	}, processorhelper.WithCapabilities(caps))
}

func createTraces(ctx context.Context, set processor.Settings, _ component.Config, next consumer.Traces) (processor.Traces, error) {
	return processorhelper.NewTraces(ctx, set, &Config{}, next, func(ctx context.Context, td ptrace.Traces) (ptrace.Traces, error) {
		rs := td.ResourceSpans()
		for i := 0; i < rs.Len(); i++ {
			stamp(ctx, rs.At(i).Resource())
		}
		return td, nil
	}, processorhelper.WithCapabilities(caps))
}
