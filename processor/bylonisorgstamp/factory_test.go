package bylonisorgstamp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor/processortest"
)

type fakeAuth map[string]any

func (f fakeAuth) GetAttribute(n string) any { return f[n] }
func (f fakeAuth) GetAttributeNames() []string {
	var o []string
	for k := range f {
		o = append(o, k)
	}
	return o
}

func ctxWith(a client.AuthData) context.Context {
	return client.NewContext(context.Background(), client.Info{Auth: a})
}

func TestLogsStampAndOverwrite(t *testing.T) {
	sink := new(consumertest.LogsSink)
	p, err := NewFactory().CreateLogs(context.Background(), processortest.NewNopSettings(NewFactory().Type()), &Config{}, sink)
	require.NoError(t, err)

	mk := func(forged string) plog.Logs {
		ld := plog.NewLogs()
		rl := ld.ResourceLogs().AppendEmpty()
		rl.Resource().Attributes().PutStr("host.name", "h")
		if forged != "" {
			rl.Resource().Attributes().PutStr(OrgAttribute, forged)
		}
		rl.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		return ld
	}
	get := func() (string, bool) {
		v, ok := sink.AllLogs()[len(sink.AllLogs())-1].ResourceLogs().At(0).Resource().Attributes().Get(OrgAttribute)
		return v.Str(), ok
	}

	// clave con org
	require.NoError(t, p.ConsumeLogs(ctxWith(fakeAuth{OrgAttribute: "org-a"}), mk("")))
	v, ok := get()
	assert.True(t, ok)
	assert.Equal(t, "org-a", v)

	// atributo falsificado se sobrescribe
	require.NoError(t, p.ConsumeLogs(ctxWith(fakeAuth{OrgAttribute: "org-a"}), mk("org-victima")))
	v, _ = get()
	assert.Equal(t, "org-a", v)

	// clave sin org: no estampa y elimina el falsificado
	require.NoError(t, p.ConsumeLogs(ctxWith(fakeAuth{}), mk("org-victima")))
	_, ok = get()
	assert.False(t, ok)

	// sin auth en el contexto
	require.NoError(t, p.ConsumeLogs(context.Background(), mk("org-victima")))
	_, ok = get()
	assert.False(t, ok)
}

func TestMetricsAndTraces(t *testing.T) {
	f := NewFactory()
	ms := new(consumertest.MetricsSink)
	pm, err := f.CreateMetrics(context.Background(), processortest.NewNopSettings(f.Type()), &Config{}, ms)
	require.NoError(t, err)
	md := pmetric.NewMetrics()
	r := md.ResourceMetrics().AppendEmpty()
	r.Resource().Attributes().PutStr(OrgAttribute, "forged")
	require.NoError(t, pm.ConsumeMetrics(ctxWith(fakeAuth{OrgAttribute: "org-b"}), md))
	v, _ := ms.AllMetrics()[0].ResourceMetrics().At(0).Resource().Attributes().Get(OrgAttribute)
	assert.Equal(t, "org-b", v.Str())

	ts := new(consumertest.TracesSink)
	pt, err := f.CreateTraces(context.Background(), processortest.NewNopSettings(f.Type()), &Config{}, ts)
	require.NoError(t, err)
	td := ptrace.NewTraces()
	td.ResourceSpans().AppendEmpty().Resource().Attributes().PutStr(OrgAttribute, "forged")
	require.NoError(t, pt.ConsumeTraces(ctxWith(fakeAuth{}), td))
	_, ok := ts.AllTraces()[0].ResourceSpans().At(0).Resource().Attributes().Get(OrgAttribute)
	assert.False(t, ok)
}
