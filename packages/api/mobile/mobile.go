// Package mobile is the gobind-safe wrapper around internal/app for the
// Android shell app: basic types only, JSON in and out. It never sets
// AllowUnauthenticatedLAN, so LAN bind always requires an API key.
package mobile

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"time"

	"github.com/Michael-Obele/tomoshibi/internal/app"
)

// config is the Start payload; port "" defaults to 7431 inside app.New.
type config struct {
	Port      string `json:"port"`
	DataDir   string `json:"dataDir"`
	APIKey    string `json:"apiKey"`
	BindLAN   bool   `json:"bindLAN"`
	AllowEval bool   `json:"allowEval"`
}

// status is the Stop/Status payload; Error carries the last start or Run failure.
type status struct {
	Running bool   `json:"running"`
	Addr    string `json:"addr,omitempty"`
	Port    string `json:"port"`
	DataDir string `json:"data_dir"`
	BindLAN bool   `json:"bind_lan"`
	Error   string `json:"error,omitempty"`
}

var (
	mu sync.Mutex
	// lifeMu serializes Start/Stop so concurrent Starts cannot orphan the
	// first instance; Status polls keep using mu and never block on a drain.
	lifeMu  sync.Mutex
	cur     *app.App
	curCfg  config
	cancel  context.CancelFunc
	done    chan struct{}
	lastErr string
)

// buildStatusLocked snapshots state; mu must be held. Running is only
// reported while Run has not returned (done still open).
func buildStatusLocked() status {
	st := status{Port: curCfg.Port, DataDir: curCfg.DataDir, BindLAN: curCfg.BindLAN, Error: lastErr}
	if cur != nil {
		st.Addr = cur.Addr()
		if st.Addr != "" {
			if _, port, err := net.SplitHostPort(st.Addr); err == nil {
				st.Port = port
			}
		}
		select {
		case <-done:
		default:
			st.Running = true
		}
	}
	if st.Port == "" {
		st.Port = "7431"
	}
	return st
}

func marshalStatus(st status) string {
	b, err := json.Marshal(st)
	if err != nil {
		return fmt.Sprintf(`{"running":false,"error":%q}`, "status marshal: "+err.Error())
	}
	return string(b)
}

func snapshotLocked() string {
	return marshalStatus(buildStatusLocked())
}

// statusWithError reports current state with a validation error overlaid,
// without touching the running instance or its recorded last error.
func statusWithError(msg string) string {
	mu.Lock()
	st := buildStatusLocked()
	mu.Unlock()
	st.Error = msg
	return marshalStatus(st)
}

// Status reports the current server state as JSON; safe from any goroutine.
func Status() string {
	mu.Lock()
	defer mu.Unlock()
	return snapshotLocked()
}

// stopCurrent shuts the running app down (if any) and clears the slot. It
// drops mu while waiting so Status polls never block behind a drain.
func stopCurrent() {
	mu.Lock()
	a, cancelFn, doneCh := cur, cancel, done
	mu.Unlock()
	if a == nil {
		return
	}
	if cancelFn != nil {
		cancelFn()
	}
	ctx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	_ = a.Shutdown(ctx)
	if doneCh != nil {
		<-doneCh
	}
	mu.Lock()
	if cur == a {
		cur, cancel, done = nil, nil, nil
	}
	mu.Unlock()
}

// Start stops any running instance, builds a mobile-shaped app (static-only,
// no Redis/worker/bridge/compat, loopback unless LAN+key), and serves it in
// the background. The result is a JSON status string. Config validation
// happens before the old instance is stopped, so a rejected restart leaves
// a healthy server running.
func Start(configJSON string) string {
	lifeMu.Lock()
	defer lifeMu.Unlock()

	var cfg config
	if err := json.Unmarshal([]byte(configJSON), &cfg); err != nil {
		return statusWithError("invalid config: " + err.Error())
	}
	if cfg.DataDir == "" {
		return statusWithError("dataDir is required")
	}
	// Mirror resolveBind's rule here so the refusal lands before any stop.
	if cfg.BindLAN && cfg.APIKey == "" {
		return statusWithError("BindLAN requires at least one API key: refusing to bind 0.0.0.0 without authentication")
	}

	// Restart replaces: the old instance must release its port first.
	stopCurrent()

	var apiKeys []string
	if cfg.APIKey != "" {
		apiKeys = []string{cfg.APIKey}
	}
	a, err := app.New(app.Options{
		Port:      cfg.Port,
		BindLAN:   cfg.BindLAN,
		APIKeys:   apiKeys,
		AllowEval: cfg.AllowEval,
		DataDir:   cfg.DataDir,
		// AllowUnauthenticatedLAN deliberately stays false: LAN requires a key.
		RedisURL:       "",
		EnableWorker:   false,
		EnableChromedp: false,
		EnableBridge:   false,
		CompatAddr:     "",
		ServerMode:     "release",
		TelemetryDir:   filepath.Join(cfg.DataDir, "telemetry"),
		// Native search stays enabled (zero value); all key/proxy fields zero.
	})
	mu.Lock()
	curCfg = cfg
	if err != nil {
		cur, cancel, done = nil, nil, nil
		lastErr = err.Error()
		s := snapshotLocked()
		mu.Unlock()
		return s
	}
	ctx, cancelFn := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	cur, cancel, done, lastErr = a, cancelFn, doneCh, ""
	s := snapshotLocked()
	mu.Unlock()

	go func() {
		runErr := a.Run(ctx)
		mu.Lock()
		if cur == a && runErr != nil {
			lastErr = runErr.Error()
		}
		mu.Unlock()
		close(doneCh)
	}()
	return s
}

// Stop gracefully shuts the server down and reports the resulting status;
// safe to call when nothing is running.
func Stop() string {
	lifeMu.Lock()
	defer lifeMu.Unlock()
	stopCurrent()
	mu.Lock()
	defer mu.Unlock()
	return snapshotLocked()
}
