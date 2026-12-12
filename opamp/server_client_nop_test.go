package opamp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/open-telemetry/opamp-go/client"
	"github.com/open-telemetry/opamp-go/client/types"
	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/otelcol"
	"go.uber.org/zap"

	"github.com/bylonis/bylonis-otel-collector/byloniscol"
)

// instantRemoteConfigClient is an OpAMP client whose server sends the remote config as soon as it connects: Start
// delivers it to the agent before returning. The embedded client is nil: any other call fails the test with a panic.
type instantRemoteConfigClient struct {
	client.OpAMPClient
	remoteConfig []byte
	// configPath is the collector config file; atStart is what it had when Start was called.
	configPath string
	atStart    []byte
}

func (c *instantRemoteConfigClient) Start(ctx context.Context, settings types.StartSettings) error {
	contents, err := os.ReadFile(c.configPath)
	if err != nil {
		return err
	}
	c.atStart = contents

	settings.Callbacks.OnMessage(ctx, &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
		Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigFile{
			"collector.yaml": {Body: c.remoteConfig, ContentType: "text/yaml"},
		}},
		ConfigHash: []byte("remote"),
	}})
	return nil
}

func (c *instantRemoteConfigClient) Stop(context.Context) error { return nil }

func (c *instantRemoteConfigClient) SetAgentDescription(*protobufs.AgentDescription) error {
	return nil
}

func (c *instantRemoteConfigClient) SetHealth(*protobufs.ComponentHealth) error { return nil }

func (c *instantRemoteConfigClient) SetCapabilities(*protobufs.AgentCapabilities) error { return nil }

func (c *instantRemoteConfigClient) SetRemoteConfigStatus(*protobufs.RemoteConfigStatus) error {
	return nil
}

func (c *instantRemoteConfigClient) UpdateEffectiveConfig(context.Context) error { return nil }

const nopTestStartConfig = `receivers:
  otlp:
    protocols:
      http:
        endpoint: 127.0.0.1:0
exporters:
  debug: {}
service:
  telemetry:
    metrics:
      level: none
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [debug]
`

const nopTestRemoteConfig = `receivers:
  otlp:
    protocols:
      http:
        endpoint: 127.0.0.1:0
exporters:
  debug:
    verbosity: basic
service:
  telemetry:
    metrics:
      level: none
  pipelines:
    traces:
      receivers: [otlp]
      exporters: [debug]
`

// The remote config sent right after the client connects is the one that stays (#23). Before, Start applied the noop
// config after connecting: when the remote config came first, the noop config replaced it, and the collector stayed
// without receivers while reporting the remote config as effective.
func TestRemoteConfigRightAfterConnectingIsNotReplacedByTheNoopConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "collector.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(nopTestStartConfig), 0o600))

	coll := byloniscol.New(byloniscol.WrappedCollectorSettings{
		ConfigPaths: []string{configPath},
		Version:     "0.0.1-nop-order-test",
	})
	c, err := NewServerClient(&NewServerClientOpts{
		Logger:              zap.NewNop(),
		Config:              &AgentManagerConfig{ServerEndpoint: "ws://127.0.0.1:1/v1/opamp"},
		CollectorConfigPath: configPath,
		WrappedCollector:    coll,
	})
	require.NoError(t, err)
	svrClient := c.(*serverClient)
	fake := &instantRemoteConfigClient{remoteConfig: []byte(nopTestRemoteConfig), configPath: configPath}
	svrClient.opampClient = fake

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	require.NoError(t, svrClient.Start(ctx))
	t.Cleanup(func() { coll.Shutdown() })

	onDisk, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.Equal(t, nopTestRemoteConfig, string(onDisk), "the remote config stays")
	require.False(t, svrClient.runningNopConfig.Load())
	require.Equal(t, otelcol.StateRunning, coll.GetState())
	require.Contains(t, string(fake.atStart), "nop", "the noop config is applied before connecting")
}
