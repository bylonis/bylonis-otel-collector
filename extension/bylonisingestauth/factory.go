// Package bylonisingestauth authenticates OTLP ingest with a key file in which every key may belong to an org.
package bylonisingestauth

import (
	"context"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"

	"github.com/bylonis/bylonis-otel-collector/extension/bylonisingestauth/internal/metadata"
)

// NewFactory creates the factory of the bylonis_ingest_auth extension.
func NewFactory() extension.Factory {
	return extension.NewFactory(
		metadata.Type,
		func() component.Config { return &Config{Header: "Authorization", Scheme: "Bearer"} },
		func(_ context.Context, set extension.Settings, cfg component.Config) (extension.Extension, error) {
			return newIngestAuth(cfg.(*Config), set.Logger), nil
		},
		metadata.ExtensionStability,
	)
}
