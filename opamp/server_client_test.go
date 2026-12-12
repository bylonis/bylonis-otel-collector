package opamp

import (
	"context"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bylonis/bylonis-otel-collector/byloniscol"
	"github.com/gorilla/websocket"
	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

func TestNewClient(t *testing.T) {
	// FIXME(srikanthccv): this test interferes with other tests that use the same port.
	// Remove the sleep and find a better way to fix this.
	time.Sleep(5 * time.Second)
	srv := StartMockServer(t)
	t.Cleanup(func() { srv.Close() })

	var conn atomic.Value
	srv.OnWSConnect = func(c *websocket.Conn) {
		conn.Store(c)
	}
	var connected int64
	var authorization atomic.Value
	srv.OnConnect = func(r *http.Request) {
		authorization.Store(r.Header.Get("Authorization"))
	}

	var capabilities atomic.Uint64
	srv.OnMessage = func(msg *protobufs.AgentToServer) *protobufs.ServerToAgent {
		if atomic.LoadInt64(&connected) == 0 {
			capabilities.Store(msg.GetCapabilities())
		}
		fileContents, err := os.ReadFile("testdata/coll-config-path-changed.yaml")
		assert.NoError(t, err)
		atomic.AddInt64(&connected, 1)
		var resp *protobufs.ServerToAgent = &protobufs.ServerToAgent{}
		if atomic.LoadInt64(&connected) == 1 {
			resp = &protobufs.ServerToAgent{
				RemoteConfig: &protobufs.AgentRemoteConfig{
					Config: &protobufs.AgentConfigMap{
						ConfigMap: map[string]*protobufs.AgentConfigFile{
							"collector.yaml": {
								Body:        fileContents,
								ContentType: "text/yaml",
							},
						},
					},
				},
			}
		}
		return resp
	}

	core, logs := observer.New(zapcore.DebugLevel)
	logger := zap.New(core)
	cnt := 0
	reloadFunc := func(contents []byte) error {
		cnt++
		return nil
	}

	_, err := NewDynamicConfig("./testdata/coll-config-path.yaml", reloadFunc, logger)
	require.NoError(t, err)

	// maintain a cop of the original config file and restore it after the test
	fileContents, err := os.ReadFile("testdata/coll-config-path.yaml")
	require.NoError(t, err)
	defer func() {
		err := os.WriteFile("testdata/coll-config-path.yaml", fileContents, 0644)
		require.NoError(t, err)
	}()

	coll := byloniscol.New(byloniscol.WrappedCollectorSettings{
		ConfigPaths: []string{"./testdata/coll-config-path.yaml"},
		Version:     "0.0.1-server-client-test",
	})

	svrClient, err := NewServerClient(&NewServerClientOpts{
		Logger: logger,
		Config: &AgentManagerConfig{
			ServerEndpoint: "ws://" + srv.Endpoint,
		},
		CollectorConfigPath: "./testdata/coll-config-path.yaml",
		WrappedCollector:    coll,
		Token:               "test-opamp-token",
	})

	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	// Start the client.
	err = svrClient.Start(ctx)
	t.Cleanup(func() {
		_ = svrClient.Stop(ctx)
	})
	require.NoError(t, err)

	// Wait for the client to connect.
	assert.Eventually(t, func() bool {
		return atomic.LoadInt64(&connected) == 1
	}, 15*time.Second, 10*time.Millisecond)

	// The token goes in the WebSocket upgrade request.
	assert.Equal(t, "Bearer test-opamp-token", authorization.Load())

	// The server gets the capabilities in the first message, set with SetCapabilities and not with the deprecated
	// StartSettings.Capabilities, which made the client log an error on every start (#36).
	assert.Equal(t, uint64(protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus|
		protobufs.AgentCapabilities_AgentCapabilities_AcceptsRemoteConfig|
		protobufs.AgentCapabilities_AgentCapabilities_ReportsRemoteConfig|
		protobufs.AgentCapabilities_AgentCapabilities_ReportsEffectiveConfig|
		protobufs.AgentCapabilities_AgentCapabilities_ReportsHealth), capabilities.Load())
	assert.Empty(t, logs.FilterMessageSnippet("apabilities").All(), "no log about the capabilities")
}

func TestAuthHeader(t *testing.T) {
	assert.Nil(t, authHeader(""), "no token, no header: servers that do not check it keep working")
	assert.Equal(t, http.Header{"Authorization": []string{"Bearer abc"}}, authHeader("abc"))
}
