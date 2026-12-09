package metadata

import (
	"go.opentelemetry.io/collector/component"
)

var (
	Type      = component.MustNewType("bylonis_ingest_auth")
	ScopeName = "github.com/bylonis/bylonis-otel-collector/extension/bylonisingestauth"
)

const (
	ExtensionStability = component.StabilityLevelBeta
)
