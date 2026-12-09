package bylonisingestauth

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.uber.org/zap"
)

const keysFile = "# comentario\n" +
	"acme\t2999-12-31\tkey-acme\torg-acme\n" +
	"viejo\t2000-01-01\tkey-old\torg-acme\n" +
	"tenant\t-\tkey-tenant\n" +
	"key-plain\n"

func newExt(t *testing.T, content string, requireOrg bool) (*ingestAuth, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "keys")
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	a := newIngestAuth(&Config{Filename: p, Header: "Authorization", Scheme: "Bearer", RequireOrg: requireOrg}, zap.NewNop())
	require.NoError(t, a.Start(context.Background(), componenttest.NewNopHost()))
	t.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	return a, p
}

func auth(a *ingestAuth, key string) (context.Context, error) {
	return a.Authenticate(context.Background(), map[string][]string{"authorization": {"Bearer " + key}})
}

func TestKeyWithOrgExposesOrg(t *testing.T) {
	a, _ := newExt(t, keysFile, false)
	ctx, err := auth(a, "key-acme")
	require.NoError(t, err)
	assert.Equal(t, "org-acme", client.FromContext(ctx).Auth.GetAttribute(OrgAttribute))
}

func TestKeyWithoutOrgHasNoAttribute(t *testing.T) {
	a, _ := newExt(t, keysFile, false)
	for _, k := range []string{"key-tenant", "key-plain"} {
		ctx, err := auth(a, k)
		require.NoError(t, err)
		assert.Nil(t, client.FromContext(ctx).Auth.GetAttribute(OrgAttribute))
	}
}

func TestRejects(t *testing.T) {
	a, _ := newExt(t, keysFile, false)
	_, err := auth(a, "nope")
	assert.Error(t, err)
	_, err = auth(a, "key-old") // caducada
	assert.Error(t, err)
	_, err = a.Authenticate(context.Background(), map[string][]string{})
	assert.Error(t, err)
	_, err = a.Authenticate(context.Background(), map[string][]string{"authorization": {"key-acme"}}) // sin esquema
	assert.Error(t, err)
}

func TestRequireOrgRejectsKeysWithoutOrg(t *testing.T) {
	a, _ := newExt(t, keysFile, true)
	_, err := auth(a, "key-tenant")
	assert.ErrorContains(t, err, "no org")
	_, err = auth(a, "key-plain")
	assert.Error(t, err)
	_, err = auth(a, "key-acme")
	assert.NoError(t, err)
}

func TestMalformedLinesNeverAccepted(t *testing.T) {
	a, _ := newExt(t, "x\tfecha-mala\tk1\torg\nx\t-\tk2\torg con espacio\ny\t-\n", false)
	for _, k := range []string{"k1", "k2", "y"} {
		_, err := auth(a, k)
		assert.Error(t, err, k)
	}
}

func TestReloadOnFileChange(t *testing.T) {
	a, p := newExt(t, keysFile, false)
	_, err := auth(a, "key-new")
	require.Error(t, err)

	// Reemplazo atómico, como hace el backend.
	tmp := p + ".tmp"
	require.NoError(t, os.WriteFile(tmp, []byte("nuevo\t-\tkey-new\torg-new\n"), 0o600))
	require.NoError(t, os.Rename(tmp, p))

	require.Eventually(t, func() bool {
		ctx, err := auth(a, "key-new")
		return err == nil && client.FromContext(ctx).Auth.GetAttribute(OrgAttribute) == "org-new"
	}, 5*time.Second, 20*time.Millisecond)
	_, err = auth(a, "key-acme") // la revocada deja de valer
	assert.Error(t, err)
}

func TestExpiryIsEvaluatedAtAuthTime(t *testing.T) {
	a, _ := newExt(t, "a\t2030-01-01\tk\torg\n", false)
	a.now = func() time.Time { return time.Date(2030, 1, 1, 23, 0, 0, 0, time.UTC) }
	_, err := auth(a, "k")
	assert.NoError(t, err)
	a.now = func() time.Time { return time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC) }
	_, err = auth(a, "k")
	assert.Error(t, err)
}

func TestReadErrorKeepsPreviousKeys(t *testing.T) {
	a, p := newExt(t, keysFile, false)
	require.NoError(t, os.Remove(p))
	a.reload()
	_, err := auth(a, "key-acme")
	assert.NoError(t, err)
}

func TestConfigValidate(t *testing.T) {
	assert.Error(t, (&Config{Header: "Authorization"}).Validate())
	assert.NoError(t, (&Config{Filename: "x", Header: "Authorization"}).Validate())
}
