// Package bylonisbearertokenauth wraps the bearertokenauth extension so that a
// rejected request never gets the token it sent back in the error.
//
// The upstream extension answers an invalid token with
// "scheme or token does not match: <received header>", and the OTLP receivers
// return that text in the 401 body (HTTP) and in the Unauthenticated status
// (gRPC). Clients log it, so ingestion keys ended up in logs. The wrapper keeps
// the component type, the config and every other behaviour (key file reload,
// client side for exporters); only the server errors change.
package bylonisbearertokenauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/bearertokenauthextension"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"
	"go.opentelemetry.io/collector/extension/extensionauth"
	"google.golang.org/grpc/credentials"
)

// The same messages as bylonis_ingest_auth, so both ingestion paths answer alike.
var (
	errMissingHeader = errors.New("missing or empty authorization header")
	errInvalidKey    = errors.New("invalid ingest key")
)

// NewFactory returns the bearertokenauth factory with the wrapped extension.
func NewFactory() extension.Factory {
	upstream := bearertokenauthextension.NewFactory()
	return extension.NewFactory(
		upstream.Type(),
		upstream.CreateDefaultConfig,
		func(ctx context.Context, set extension.Settings, cfg component.Config) (extension.Extension, error) {
			inner, err := upstream.Create(ctx, set, cfg)
			if err != nil {
				return nil, err
			}
			r := &redactedAuth{Extension: inner}
			if c, ok := cfg.(*bearertokenauthextension.Config); ok {
				r.header, r.scheme = c.Header, c.Scheme
			}
			return r, nil
		},
		upstream.Stability(),
	)
}

var (
	_ extensionauth.Server     = (*redactedAuth)(nil)
	_ extensionauth.HTTPClient = (*redactedAuth)(nil)
	_ extensionauth.GRPCClient = (*redactedAuth)(nil)
)

type redactedAuth struct {
	extension.Extension // Start and Shutdown
	header              string
	scheme              string
}

// Authenticate delegates to the upstream extension and replaces its errors.
func (r *redactedAuth) Authenticate(ctx context.Context, headers map[string][]string) (context.Context, error) {
	// Same lookup as the upstream extension.
	vals, ok := headers[strings.ToLower(r.header)]
	if !ok {
		vals, ok = headers[r.header]
	}
	if !ok || len(vals) == 0 {
		return ctx, errMissingHeader
	}
	// An empty token never authenticates. The upstream extension would accept
	// "Bearer " when the key file has an empty line (a trailing newline).
	if strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(vals[0]), r.scheme)) == "" {
		return ctx, errInvalidKey
	}
	srv, ok := r.Extension.(extensionauth.Server)
	if !ok {
		return ctx, errInvalidKey
	}
	newCtx, err := srv.Authenticate(ctx, headers)
	if err != nil {
		return ctx, errInvalidKey
	}
	return newCtx, nil
}

// RoundTripper keeps the client side (exporters) untouched.
func (r *redactedAuth) RoundTripper(base http.RoundTripper) (http.RoundTripper, error) {
	c, ok := r.Extension.(extensionauth.HTTPClient)
	if !ok {
		return nil, fmt.Errorf("%T is not an HTTP client authenticator", r.Extension)
	}
	return c.RoundTripper(base)
}

// PerRPCCredentials keeps the client side (exporters) untouched.
func (r *redactedAuth) PerRPCCredentials() (credentials.PerRPCCredentials, error) {
	c, ok := r.Extension.(extensionauth.GRPCClient)
	if !ok {
		return nil, fmt.Errorf("%T is not a gRPC client authenticator", r.Extension)
	}
	return c.PerRPCCredentials()
}
