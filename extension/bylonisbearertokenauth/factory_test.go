package bylonisbearertokenauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/bearertokenauthextension"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension/extensionauth"
	"go.opentelemetry.io/collector/extension/extensiontest"
)

func newAuth(t *testing.T, mutate func(*bearertokenauthextension.Config)) *redactedAuth {
	t.Helper()
	f := NewFactory()
	cfg := f.CreateDefaultConfig().(*bearertokenauthextension.Config)
	mutate(cfg)
	ext, err := f.Create(context.Background(), extensiontest.NewNopSettings(f.Type()), cfg)
	require.NoError(t, err)
	require.NoError(t, ext.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { assert.NoError(t, ext.Shutdown(context.Background())) })
	return ext.(*redactedAuth)
}

func TestFactoryKeepsUpstreamType(t *testing.T) {
	assert.Equal(t, component.MustNewType("bearertokenauth"), NewFactory().Type())
	assert.Equal(t, bearertokenauthextension.NewFactory().Stability(), NewFactory().Stability())
}

func TestAuthenticateNeverEchoesToken(t *testing.T) {
	p := filepath.Join(t.TempDir(), "keys")
	require.NoError(t, os.WriteFile(p, []byte("key-acme\nkey-web-01\n"), 0o600))
	a := newAuth(t, func(c *bearertokenauthextension.Config) { c.Filename = p })

	tests := []struct {
		name    string
		headers map[string][]string
		wantErr error
	}{
		{"valid key", map[string][]string{"authorization": {"Bearer key-acme"}}, nil},
		{"second key", map[string][]string{"Authorization": {"Bearer key-web-01"}}, nil},
		{"wrong key", map[string][]string{"authorization": {"Bearer wrong-secret-123"}}, errInvalidKey},
		{"no scheme", map[string][]string{"authorization": {"wrong-secret-123"}}, errInvalidKey},
		{"other scheme", map[string][]string{"authorization": {"Basic wrong-secret-123"}}, errInvalidKey},
		{"no header", map[string][]string{"x-other": {"wrong-secret-123"}}, errMissingHeader},
		{"empty header", map[string][]string{"authorization": {}}, errMissingHeader},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := a.Authenticate(context.Background(), tt.headers)
			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
			assert.NotContains(t, err.Error(), "wrong-secret-123")
			assert.NotContains(t, err.Error(), "key-acme")
		})
	}
}

func TestAuthenticateRejectsEmptyToken(t *testing.T) {
	p := filepath.Join(t.TempDir(), "keys")
	// A trailing newline leaves an empty line in the key file.
	require.NoError(t, os.WriteFile(p, []byte("key-acme\n"), 0o600))
	a := newAuth(t, func(c *bearertokenauthextension.Config) { c.Filename = p })
	for _, v := range []string{"Bearer ", "Bearer", " Bearer  ", ""} {
		_, err := a.Authenticate(context.Background(), map[string][]string{"authorization": {v}})
		require.ErrorIs(t, err, errInvalidKey, "%q", v)
	}
	_, err := a.Authenticate(context.Background(), map[string][]string{"authorization": {"Bearer key-acme"}})
	require.NoError(t, err)
}

func TestAuthenticateCustomHeader(t *testing.T) {
	a := newAuth(t, func(c *bearertokenauthextension.Config) {
		c.Header = "X-Ingest-Key"
		c.Scheme = ""
		c.BearerToken = "key-acme"
	})
	_, err := a.Authenticate(context.Background(), map[string][]string{"x-ingest-key": {"key-acme"}})
	require.NoError(t, err)
	_, err = a.Authenticate(context.Background(), map[string][]string{"x-ingest-key": {"wrong-secret-123"}})
	require.ErrorIs(t, err, errInvalidKey)
	_, err = a.Authenticate(context.Background(), map[string][]string{"authorization": {"Bearer key-acme"}})
	require.ErrorIs(t, err, errMissingHeader)
}

func TestClientSideUnchanged(t *testing.T) {
	a := newAuth(t, func(c *bearertokenauthextension.Config) { c.BearerToken = "key-acme" })

	var _ extensionauth.HTTPClient = a
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
	}))
	defer srv.Close()
	rt, err := a.RoundTripper(http.DefaultTransport)
	require.NoError(t, err)
	resp, err := (&http.Client{Transport: rt}).Get(srv.URL)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, "Bearer key-acme", got)

	creds, err := a.PerRPCCredentials()
	require.NoError(t, err)
	md, err := creds.GetRequestMetadata(context.Background())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"authorization": "Bearer key-acme"}, md)
}
