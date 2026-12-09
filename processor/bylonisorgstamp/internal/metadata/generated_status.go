package metadata

import (
	"go.opentelemetry.io/collector/component"
)

var (
	Type      = component.MustNewType("bylonis_org_stamp")
	ScopeName = "github.com/bylonis/bylonis-otel-collector/processor/bylonisorgstamp"
)

const (
	LogsStability    = component.StabilityLevelBeta
	MetricsStability = component.StabilityLevelBeta
	TracesStability  = component.StabilityLevelBeta
)
