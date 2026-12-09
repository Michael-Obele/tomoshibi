package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Michael-Obele/tomoshibi/pkg/logger"
	"github.com/gin-gonic/gin"
)

func TestMain(m *testing.M) {
	logger.Init("error")
	gin.SetMode(gin.TestMode)
	os.Exit(m.Run())
}

func TestResolveBind(t *testing.T) {
	tests := []struct {
		name    string
		opts    Options
		want    string
		wantErr bool
	}{
		{name: "loopback default", opts: Options{Port: "7431"}, want: "127.0.0.1:7431"},
		{name: "empty port defaults", opts: Options{}, want: "127.0.0.1:7431"},
		{name: "ephemeral loopback", opts: Options{Port: "0"}, want: "127.0.0.1:0"},
		{name: "LAN with key", opts: Options{Port: "7431", BindLAN: true, APIKeys: []string{"secret"}}, want: "0.0.0.0:7431"},
		{name: "LAN unauthenticated opt-in", opts: Options{Port: "7431", BindLAN: true, AllowUnauthenticatedLAN: true}, want: "0.0.0.0:7431"},
		{name: "opt-in without BindLAN stays loopback", opts: Options{Port: "7431", AllowUnauthenticatedLAN: true}, want: "127.0.0.1:7431"},
		{name: "LAN without key", opts: Options{Port: "7431", BindLAN: true}, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveBind(tc.opts)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolveBind(%+v) = %q, want error", tc.opts, got)
				}
				if !strings.Contains(err.Error(), "BindLAN") || !strings.Contains(err.Error(), "API key") {
					t.Fatalf("error %q does not name the BindLAN/API-key rule", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolveBind(%+v): %v", tc.opts, err)
			}
			if got != tc.want {
				t.Fatalf("resolveBind(%+v) = %q, want %q", tc.opts, got, tc.want)
			}
		})
	}
}

func TestNewRefusesLANWithoutKey(t *testing.T) {
	_, err := New(Options{Port: "0", BindLAN: true, LogLevel: "error", ServerMode: "test"})
	if err == nil {
		t.Fatal("New with BindLAN and no API key succeeded, want error")
	}
	if !strings.Contains(err.Error(), "BindLAN") {
		t.Fatalf("error %q does not name the BindLAN rule", err)
	}
}

// Zero-value Options keep config.Load's native/telemetry defaults; the
// lifecycle test opts native out explicitly to stay network-free.
func TestZeroValueDefaults(t *testing.T) {
	cfg, _, _ := buildConfig(Options{})
	if !cfg.Search.NativeEnabled {
		t.Fatal("zero-value Options: native search disabled, want Load default enabled")
	}
	if !cfg.Telemetry.Enabled {
		t.Fatal("zero-value Options: telemetry disabled, want Load default enabled")
	}
	if cfg.Telemetry.RetainDays != 14 {
		t.Fatalf("zero-value Options: telemetry retain = %d, want Load default 14", cfg.Telemetry.RetainDays)
	}

	cfg, _, _ = buildConfig(Options{DisableNativeSearch: true, DisableTelemetry: true})
	if cfg.Search.NativeEnabled {
		t.Fatal("DisableNativeSearch ignored: native search still enabled")
	}
	if cfg.Telemetry.Enabled {
		t.Fatal("DisableTelemetry ignored: telemetry still enabled")
	}
}

func testOptions(dataDir string) Options {
	return Options{
		Port:                "0",
		ServerMode:          "test",
		LogLevel:            "error",
		DataDir:             dataDir,
		DisableNativeSearch: true,
		RedisURL:            "",
		EnableWorker:        false,
		EnableChromedp:      false,
		EnableBridge:        false,
		CompatAddr:          "",
	}
}

func pollHealth(t *testing.T, base string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := client.Get(base + "/health")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("server at %s never answered /health (last error: %v)", base, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Shutdown before Run never serves the compat listener, so server
// shutdown alone cannot free it; teardown must close the raw listener.
func TestShutdownBeforeRunClosesCompatListener(t *testing.T) {
	opts := testOptions(t.TempDir())
	opts.DisableNativeSearch = false // compat only listens when native loaded
	opts.CompatAddr = "127.0.0.1:0"
	a, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.compatListener == nil {
		t.Fatal("compat listener not created, want one so the leak is exercised")
	}
	addr := a.compatListener.Addr().String()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("compat addr %s still bound after Shutdown-before-Run: %v", addr, err)
	}
	_ = ln.Close()
}

func TestLifecycle(t *testing.T) {
	// Two cycles prove a fresh App can start after the first shuts down;
	// cycle one stops via Shutdown, cycle two via ctx cancellation.
	for cycle := 0; cycle < 2; cycle++ {
		t.Run(fmt.Sprintf("cycle%d", cycle), func(t *testing.T) {
			a, err := New(testOptions(t.TempDir()))
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			addr := a.Addr()
			if !strings.HasPrefix(addr, "127.0.0.1:") || strings.HasSuffix(addr, ":0") {
				t.Fatalf("Addr() = %q, want a real ephemeral loopback port", addr)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			runErr := make(chan error, 1)
			go func() { runErr <- a.Run(ctx) }()

			base := "http://" + addr
			pollHealth(t, base)

			resp, err := http.Get(base + "/v1/control")
			if err != nil {
				t.Fatalf("GET /v1/control: %v", err)
			}
			var status struct {
				Enabled bool `json:"enabled"`
				Limits  struct {
					MaxSessions    int `json:"max_sessions"`
					IdleMinutes    int `json:"idle_minutes"`
					HandoffSeconds int `json:"handoff_seconds"`
				} `json:"limits"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
				_ = resp.Body.Close()
				t.Fatalf("decode /v1/control: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /v1/control = %d, want 200", resp.StatusCode)
			}
			if status.Enabled {
				t.Fatal("control lane enabled with the bridge off, want enabled:false")
			}
			if status.Limits.MaxSessions != 8 || status.Limits.IdleMinutes != 10 || status.Limits.HandoffSeconds != 300 {
				t.Fatalf("control limits = %+v, want the Load defaults 8/10/300", status.Limits)
			}

			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer shutdownCancel()
			if cycle == 0 {
				if err := a.Shutdown(shutdownCtx); err != nil {
					t.Fatalf("Shutdown: %v", err)
				}
			} else {
				cancel()
			}
			select {
			case err := <-runErr:
				if err != nil {
					t.Fatalf("Run returned %v, want nil", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("Run did not return after shutdown")
			}
			if err := a.Shutdown(shutdownCtx); err != nil {
				t.Fatalf("second Shutdown (idempotent): %v", err)
			}
			if a.runCtx == nil || a.runCtx.Err() == nil {
				t.Fatal("internal run context not cancelled by Shutdown")
			}
		})
	}
}
