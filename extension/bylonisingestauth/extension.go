package bylonisingestauth

import (
	"context"
	"crypto/subtle"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fsnotify/fsnotify"
	"go.opentelemetry.io/collector/client"
	"go.opentelemetry.io/collector/component"
	"go.uber.org/zap"
)

type authData struct{ org string }

func (a *authData) GetAttribute(name string) any {
	if name == OrgAttribute && a.org != "" {
		return a.org
	}
	return nil
}

func (a *authData) GetAttributeNames() []string {
	if a.org == "" {
		return nil
	}
	return []string{OrgAttribute}
}

type ingestAuth struct {
	cfg     *Config
	logger  *zap.Logger
	entries atomic.Pointer[[]keyEntry]
	now     func() time.Time

	mu   sync.Mutex
	stop chan struct{}
	done chan struct{}
}

func newIngestAuth(cfg *Config, logger *zap.Logger) *ingestAuth {
	a := &ingestAuth{cfg: cfg, logger: logger, now: time.Now}
	empty := []keyEntry{}
	a.entries.Store(&empty)
	return a
}

// reload re-reads the file. On a read error the previous keys stay in force.
func (a *ingestAuth) reload() {
	data, err := os.ReadFile(a.cfg.Filename)
	if err != nil {
		a.logger.Error("cannot read ingest key file, keeping previous keys", zap.Error(err))
		return
	}
	entries, warnings := parseKeys(string(data))
	for _, w := range warnings {
		a.logger.Warn("ingest key file", zap.String("warning", w))
	}
	a.entries.Store(&entries)
	a.logger.Info("ingest keys loaded", zap.Int("keys", len(entries)))
}

func (a *ingestAuth) Start(_ context.Context, _ component.Host) error {
	a.reload()
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	// Watch the directory: atomic replacement (mv) swaps the inode.
	if err := w.Add(filepath.Dir(a.cfg.Filename)); err != nil {
		_ = w.Close()
		return err
	}
	a.mu.Lock()
	a.stop, a.done = make(chan struct{}), make(chan struct{})
	stop, done := a.stop, a.done
	a.mu.Unlock()
	target := filepath.Clean(a.cfg.Filename)
	go func() {
		defer close(done)
		defer w.Close()
		for {
			select {
			case <-stop:
				return
			case ev, ok := <-w.Events:
				if !ok {
					return
				}
				if filepath.Clean(ev.Name) == target {
					a.reload()
				}
			case err, ok := <-w.Errors:
				if !ok {
					return
				}
				a.logger.Error("ingest key watcher", zap.Error(err))
			}
		}
	}()
	return nil
}

func (a *ingestAuth) Shutdown(_ context.Context) error {
	a.mu.Lock()
	stop, done := a.stop, a.done
	a.stop, a.done = nil, nil
	a.mu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	return nil
}

// Authenticate implements extensionauth.Server. On success the org of the key
// (if any) is exposed in the client auth data as bylonis.org_id.
func (a *ingestAuth) Authenticate(ctx context.Context, headers map[string][]string) (context.Context, error) {
	vals, ok := headers[strings.ToLower(a.cfg.Header)]
	if !ok {
		vals, ok = headers[a.cfg.Header]
	}
	if !ok || len(vals) == 0 {
		return ctx, errors.New("missing or empty authorization header")
	}
	got := vals[0]
	if a.cfg.Scheme != "" {
		prefix := a.cfg.Scheme + " "
		if !strings.HasPrefix(got, prefix) {
			return ctx, errors.New("invalid ingest key")
		}
		got = strings.TrimPrefix(got, prefix)
	}
	now := a.now()
	var match *keyEntry
	entries := *a.entries.Load()
	for i := range entries {
		e := &entries[i]
		// No early exit: constant time over the whole list.
		if subtle.ConstantTimeCompare([]byte(e.key), []byte(got)) == 1 && match == nil {
			match = e
		}
	}
	if match == nil {
		return ctx, errors.New("invalid ingest key")
	}
	if !match.expires.IsZero() && !now.Before(match.expires) {
		return ctx, errors.New("ingest key expired")
	}
	if match.org == "" && a.cfg.RequireOrg {
		return ctx, errors.New("ingest key has no org")
	}
	info := client.FromContext(ctx)
	info.Auth = &authData{org: match.org}
	return client.NewContext(ctx, info), nil
}
