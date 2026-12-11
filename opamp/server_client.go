package opamp

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync/atomic"

	"github.com/bylonis/bylonis-otel-collector/byloniscol"
	"github.com/bylonis/bylonis-otel-collector/constants"
	"github.com/google/uuid"
	"github.com/knadh/koanf"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/rawbytes"
	"github.com/open-telemetry/opamp-go/client"
	"github.com/open-telemetry/opamp-go/client/types"
	"github.com/open-telemetry/opamp-go/protobufs"
	"go.uber.org/multierr"
	"go.uber.org/zap"
)

// serverClient is the implementation of the Opamp client
// that connects to the Opamp server and manages the agent configuration
// and the collector lifecycle.
// It implements the client.OpAMPClient interface.
// It is responsible for:
// 1. Connecting to the Opamp server
// 2. Sending the current agent configuration to the Opamp server
// 3. Receiving the remote configuration from the Opamp server
// 4. Applying the remote configuration to the agent
// 5. Sending the updated agent configuration to the Opamp server
type serverClient struct {
	baseClient
	logger                *zap.Logger
	opampClient           client.OpAMPClient
	configManager         *agentConfigManager
	managerConfig         AgentManagerConfig
	token                 string
	receivedInitialConfig []byte
	runningNopConfig      atomic.Bool
	instanceId            uuid.UUID
}

type NewServerClientOpts struct {
	Logger           *zap.Logger
	Config           *AgentManagerConfig
	WrappedCollector *byloniscol.WrappedCollector

	CollectorConfigPath string

	// Token is sent to the OpAMP server as "Authorization: Bearer <token>" when the
	// WebSocket connection opens. Empty sends no header, for servers that do not check it.
	Token string
}

// NewServerClient creates a new OpAmp client
func NewServerClient(args *NewServerClientOpts) (Client, error) {
	clientLogger := args.Logger.With(zap.String("component", "opamp-server-client"))

	configManager := NewAgentConfigManager(args.Logger)

	svrClient := &serverClient{
		baseClient: baseClient{
			coll:        args.WrappedCollector,
			err:         make(chan error, 1),
			stopped:     make(chan bool),
			logger:      clientLogger,
			isReloading: atomic.Bool{},
		},
		logger:           clientLogger,
		configManager:    configManager,
		managerConfig:    *args.Config,
		token:            args.Token,
		runningNopConfig: atomic.Bool{},
	}
	svrClient.createInstanceId()

	var err error
	svrClient.receivedInitialConfig, err = os.ReadFile(args.CollectorConfigPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read default config: %s", err)
	}

	dynamicConfig, err := NewDynamicConfig(args.CollectorConfigPath, svrClient.reload, clientLogger)
	if err != nil {
		return nil, fmt.Errorf("failed to create collector config: %v", err)
	}
	svrClient.configManager.Set(dynamicConfig)

	svrClient.opampClient = client.NewWebSocket(NewWrappedLogger(clientLogger.Sugar()))

	return svrClient, nil
}

// authHeader returns the headers of the OpAMP connection: the bearer token when there is
// one, none otherwise.
func authHeader(token string) http.Header {
	if token == "" {
		return nil
	}
	return http.Header{"Authorization": []string{"Bearer " + token}}
}

func keyVal(key, val string) *protobufs.KeyValue {
	return &protobufs.KeyValue{
		Key: key,
		Value: &protobufs.AnyValue{
			Value: &protobufs.AnyValue_StringValue{StringValue: val},
		},
	}
}

func (s *serverClient) createInstanceId() {

	uid, err := uuid.NewV7()
	if err != nil {
		panic(err)
	}
	s.instanceId = uid
}

func (s *serverClient) createAgentDescription() *protobufs.AgentDescription {
	hostname, _ := os.Hostname()

	// Create Agent description.
	return &protobufs.AgentDescription{
		IdentifyingAttributes: []*protobufs.KeyValue{
			keyVal("service.name", "bylonis-otel-collector"),
			keyVal("service.version", constants.Version),
		},
		NonIdentifyingAttributes: []*protobufs.KeyValue{
			keyVal("os.family", runtime.GOOS),
			keyVal("host.name", hostname),
			keyVal("capabilities.lbexporter", constants.SupportLbExporterConfig),
		},
	}
}

// agentCapabilities are the capabilities the collector reports to the OpAMP server.
const agentCapabilities = protobufs.AgentCapabilities_AgentCapabilities_ReportsStatus |
	protobufs.AgentCapabilities_AgentCapabilities_AcceptsRemoteConfig |
	protobufs.AgentCapabilities_AgentCapabilities_ReportsRemoteConfig |
	protobufs.AgentCapabilities_AgentCapabilities_ReportsEffectiveConfig |
	protobufs.AgentCapabilities_AgentCapabilities_ReportsHealth

// Start starts the Opamp client
// It connects to the Opamp server and starts the Opamp client
func (s *serverClient) Start(ctx context.Context) error {
	if err := s.opampClient.SetAgentDescription(s.createAgentDescription()); err != nil {
		s.logger.Error("error while setting agent description", zap.Error(err))

		return err
	}

	if s.token == "" {
		s.logger.Warn("no OpAMP token (BYLONIS_OTEL_COLLECTOR_OPAMP_TOKEN): connecting to the OpAMP server without authentication")
	}

	settings := types.StartSettings{
		OpAMPServerURL: s.managerConfig.ServerEndpoint,
		Header:         authHeader(s.token),
		InstanceUid:    types.InstanceUid(s.instanceId),
		Callbacks: types.Callbacks{
			OnConnect: func(ctx context.Context) {
				s.logger.Info("Connected to the server. Applying default config.")
			},
			OnConnectFailed: func(ctx context.Context, err error) {
				s.logger.Error("Failed to connect to the server: %v", zap.Error(err))
			},
			OnError: func(ctx context.Context, err *protobufs.ServerErrorResponse) {
				s.logger.Error("Server returned an error response: %v", zap.String("", err.ErrorMessage))
			},
			GetEffectiveConfig: func(ctx context.Context) (*protobufs.EffectiveConfig, error) {
				// if collector's running in Noop mode,
				// override reading the copy.yaml; send default config
				var override []byte
				if s.runningNopConfig.Load() {
					override = s.receivedInitialConfig
				}

				cfg, err := s.configManager.CreateEffectiveConfigMsg(override)
				if err != nil {
					return nil, err
				}
				return cfg, nil
			},
			OnMessage: s.onMessageFuncHandler,
		},
	}

	// The health goes first: the client refuses the ReportsHealth capability while it has no health to report.
	err := s.opampClient.SetHealth(&protobufs.ComponentHealth{Healthy: false})
	if err != nil {
		return err
	}

	// The capabilities are set on the client before Start, not in StartSettings.Capabilities: that field is
	// deprecated, and the client logs an error on every start when it is used (#36).
	capabilities := agentCapabilities
	if err := s.opampClient.SetCapabilities(&capabilities); err != nil {
		return fmt.Errorf("failed to set the OpAMP capabilities: %w", err)
	}

	// Apply the noop config before connecting (#23). The server may send the remote config as soon as the client
	// connects: applied after it, the noop config would replace it, and the collector would stay without receivers
	// while reporting the remote config as effective (the same remote config again is not reloaded, its hash is
	// already the current one).
	noopConfig, err := s.initialNopConfig()
	if err != nil {
		return fmt.Errorf("failed to get noop config: %s", err)
	}

	s.runningNopConfig.Store(true)
	if err := s.reload(noopConfig); err != nil {
		return fmt.Errorf("failed to start with noop config: %s", err)
	}

	err = s.opampClient.Start(ctx, settings)
	if err != nil {
		s.logger.Error("Error while starting opamp client", zap.Error(err))
		s.coll.Shutdown()
		return err
	}

	// Watch for any async errors from the collector and initiate a shutdown
	go s.ensureRunning()
	return nil
}

// initialNopConfig adds Nopreceiver under `reciever` and strips off all the recievers under pipelines
// and adds nop receiver to start collector regardless of connecting with the ByLonis OpAMP server
// this enables Collector to start in a No Operation state; enabling extensions so to bypass healthchecks in
// docker and helm installation
func (s *serverClient) initialNopConfig() ([]byte, error) {
	k := koanf.New(".")
	if err := k.Load(rawbytes.Provider(s.receivedInitialConfig), yaml.Parser()); err != nil {
		return nil, fmt.Errorf("failed loading initial config file: %s", err)
	}

	if !k.Exists("receivers.nop") {
		err := k.Set("receivers.nop", map[string]any{})
		if err != nil {
			return nil, fmt.Errorf("failed to set nop receiver: %s", err)
		}
	}

	if !k.Exists("exporters.nop") {
		err := k.Set("exporters.nop", map[string]any{})
		if err != nil {
			return nil, fmt.Errorf("failed to set nop exporter: %s", err)
		}
	}

	for _, key := range k.Keys() {
		// Delete all service.pipelines.*.receivers keys
		if strings.HasPrefix(key, "service.pipelines.") && strings.HasSuffix(key, ".receivers") {
			k.Delete(key)
			err := k.Set(key, []any{"nop"})
			if err != nil {
				return nil, fmt.Errorf("failed to set nop receiver: %s", err)
			}
		}

		// delete the processors
		if strings.HasPrefix(key, "service.pipelines.") && strings.HasSuffix(key, ".processors") {
			k.Delete(key)
		}

		// delete the exporters
		if strings.HasPrefix(key, "service.pipelines.") && strings.HasSuffix(key, ".exporters") {
			k.Delete(key)
			err := k.Set(key, []any{"nop"})
			if err != nil {
				return nil, fmt.Errorf("failed to set nop exporter: %s", err)
			}
		}
	}

	// Marshal to YAML
	return k.Marshal(yaml.Parser())
}

// Stop stops the Opamp client
// It stops the Opamp client and disconnects from the Opamp server
func (s *serverClient) Stop(ctx context.Context) error {
	s.logger.Info("Stopping OpAMP server client")
	close(s.stopped)
	// OpAMP first, so that no remote config arrives any more, then the collector under reloadMux: a reload in
	// progress (Restart = Shutdown + Run) would otherwise start the collector again after this Shutdown, and leave it
	// running with its ports (#23).
	opampErr := s.opampClient.Stop(ctx)
	s.reloadMux.Lock()
	s.coll.Shutdown()
	s.reloadMux.Unlock()
	collErr := <-s.coll.ErrorChan()
	return multierr.Combine(opampErr, collErr)
}

// onMessageFuncHandler is the callback function that is called when the Opamp client receives a message from the Opamp server
func (s *serverClient) onMessageFuncHandler(ctx context.Context, msg *types.MessageData) {
	if msg.RemoteConfig != nil {
		if err := s.onRemoteConfigHandler(ctx, msg.RemoteConfig); err != nil {
			s.logger.Error("error while onRemoteConfigHandler", zap.Error(err))
		}
	}
	// TODO: Handle other message types.
}

// onRemoteConfigHandler is the callback function that is called when the Opamp client receives a remote configuration from the Opamp server
func (s *serverClient) onRemoteConfigHandler(ctx context.Context, remoteConfig *protobufs.AgentRemoteConfig) error {
	changed, err := s.configManager.Apply(remoteConfig)
	remoteCfgStatus := &protobufs.RemoteConfigStatus{
		LastRemoteConfigHash: remoteConfig.GetConfigHash(),
		Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED,
	}

	if err != nil {
		s.logger.Error("failed to apply config", zap.Error(err))

		remoteCfgStatus.Status = protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED
		remoteCfgStatus.ErrorMessage = fmt.Sprintf("failed to apply config changes: %s", err.Error())
	}

	if err := s.opampClient.SetRemoteConfigStatus(remoteCfgStatus); err != nil {
		return fmt.Errorf("failed to set remote config status: %w", err)
	}

	if changed {
		s.runningNopConfig.Store(false)
		if err := s.opampClient.UpdateEffectiveConfig(ctx); err != nil {
			return fmt.Errorf("failed to update effective config: %w", err)
		}
	}
	return nil
}

// reload is the callback function that is called when the agent configuration file changes
func (s *serverClient) reload(contents []byte) error {
	s.reloadMux.Lock()
	s.isReloading.Store(true)
	defer func() {
		s.isReloading.Store(false)
		s.reloadMux.Unlock()
	}()

	collectorConfigPath := s.configManager.agentConfig.path
	rollbackPath := fmt.Sprintf("%s.rollback", collectorConfigPath)

	err := copy(collectorConfigPath, rollbackPath)
	if err != nil {
		return fmt.Errorf("failed to create backup of collector config: %w", err)
	}

	// Create rollback func
	rollbackFunc := func() error {
		return copy(rollbackPath, collectorConfigPath)
	}

	if err := os.WriteFile(collectorConfigPath, contents, 0600); err != nil {
		return fmt.Errorf("failed to update config file %s: %w", collectorConfigPath, err)
	}

	if err := s.coll.Restart(context.Background()); err != nil {
		if rollbackErr := rollbackFunc(); rollbackErr != nil {
			s.logger.Error("Failed to rollbakc the config", zap.Error(rollbackErr))
		}

		// Restart collector with original file
		if rollbackErr := s.coll.Restart(context.Background()); rollbackErr != nil {
			s.logger.Error("Collector failed for restart during rollback", zap.Error(rollbackErr))
		}

		return fmt.Errorf("collector failed to restart: %w", err)
	}

	return nil
}
