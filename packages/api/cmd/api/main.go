package main

// @title           Tomoshibi API
// @version         1.0
// @description     Web scraping, crawling, and AI data extraction API.
// @BasePath        /v1
import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "github.com/Michael-Obele/tomoshibi/internal/api/docs" // swagger docs side-effect; keep at app root

	"github.com/Michael-Obele/tomoshibi/internal/app"
	"github.com/Michael-Obele/tomoshibi/internal/config"
	"github.com/Michael-Obele/tomoshibi/pkg/logger"
)

// bridgeStateDir resolves where the browser bridge keeps its state. An empty
// return disables the bridge.
func bridgeStateDir() string {
	if dir := os.Getenv("BRIDGE_STATE_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "tomoshi")
}

// bridgeCodeTTL is how long a pairing code stays valid (BRIDGE_CODE_TTL, a Go
// duration). Zero means "use the bridge default", not "expire now".
func bridgeCodeTTL() time.Duration {
	raw := strings.TrimSpace(os.Getenv("BRIDGE_CODE_TTL"))
	if raw == "" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		logger.Log.Warn("Ignoring BRIDGE_CODE_TTL: want a positive duration like 24h or 720h", "value", raw)
		return 0
	}
	return d
}

// bridgeTrustedPeers lists extra peers allowed to open the bridge socket. Empty
// means loopback only, which is the right answer when the API runs on the host.
//
// A containerised API needs one entry because Docker rewrites a published port's
// source address to the bridge gateway; docker-compose.yml names that gateway as
// host.docker.internal.
func bridgeTrustedPeers() []string {
	raw := os.Getenv("BRIDGE_TRUSTED_PEERS")
	if raw == "" {
		return nil
	}
	var peers []string
	for _, part := range strings.Split(raw, ",") {
		if peer := strings.TrimSpace(part); peer != "" {
			peers = append(peers, peer)
		}
	}
	return peers
}

// shutdownTimeout bounds graceful shutdown (env SHUTDOWN_TIMEOUT seconds,
// default 20s).
//
// Keep this below the platform's kill grace period or the process is
// SIGKILLed mid-drain, which defeats the point. On Fly.io that is
// kill_timeout in fly.toml.
func shutdownTimeout() time.Duration {
	if raw := os.Getenv("SHUTDOWN_TIMEOUT"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 20 * time.Second
}

func main() {
	if err := run(); err != nil {
		// logger may be nil if we failed before Init.
		if logger.Log != nil {
			logger.Log.Error("Fatal error", "error", err)
		} else {
			fmt.Printf("Fatal error: %v\n", err)
		}
		os.Exit(1)
	}
}

// run wires up the process and blocks until a shutdown signal arrives.
// It is separate from main so deferred cleanup actually executes: os.Exit
// in main would skip every defer, which is how the browser used to leak.
func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}

	logger.Init(cfg.App.LogLevel)
	logger.Log.Info("Starting Tomoshibi API", "port", cfg.Server.Port, "mode", cfg.Server.Mode)

	// Signal context: SIGTERM is routine, not exceptional. Fly.io's
	// auto_stop sends it whenever the machine idles down, so this path runs
	// constantly in normal operation rather than only on deploys.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Stop reacting to further signals once the first arrives, so a second
	// Ctrl-C during the drain can force an exit instead of being swallowed.
	go func() {
		<-ctx.Done()
		stop()
	}()

	// Auto-generate Swagger Docs in debug mode
	if cfg.Server.Mode == "debug" {
		logger.Log.Info("Auto-generating Swagger docs...")
		cmd := exec.Command("go", "run", "github.com/swaggo/swag/cmd/swag@latest", "init", "-d", "./cmd/api,./internal/api/handlers,./internal/domain", "-g", "main.go", "-o", "internal/api/docs", "--parseDependency", "--parseInternal")
		// Assuming we're running from the root of the project
		output, err := cmd.CombinedOutput()
		if err != nil {
			logger.Log.Error("Failed to auto-generate swagger docs", "error", err, "output", string(output))
		} else {
			logger.Log.Info("Swagger docs auto-generated successfully")
		}
	}

	bridgeDir := bridgeStateDir()
	var bridgePeers []string
	var bridgeTTL time.Duration
	if bridgeDir != "" {
		bridgePeers = bridgeTrustedPeers()
		bridgeTTL = bridgeCodeTTL()
	}
	opts := app.Options{
		Port: cfg.Server.Port,
		// Desktop preserves today's :port bind for unkeyed Docker/Fly deploys.
		// Mobile library callers must never set AllowUnauthenticatedLAN.
		BindLAN:                 true,
		AllowUnauthenticatedLAN: true,
		APIKeys:                 cfg.App.APIKeys,
		AllowEval:               cfg.Control.AllowEval,
		RedisURL:                cfg.Redis.URL,
		EnableWorker:            os.Getenv("DISABLE_WORKER") != "true",
		EnableChromedp:          true,
		EnableBridge:            bridgeDir != "",
		BridgeStateDir:          bridgeDir,
		BridgeTrustedPeers:      bridgePeers,
		BridgeCodeTTL:           bridgeTTL,
		CompatAddr:              cfg.Search.CompatAddr,
		HandoffTimeout:          time.Duration(cfg.Control.HandoffTimeout) * time.Second,
		MaxSessions:             cfg.Control.MaxSessions,
		IdleMinutes:             cfg.Control.IdleMinutes,
		ServerMode:              cfg.Server.Mode,
		LogLevel:                cfg.App.LogLevel,
		ChromeRecycleAfter:      cfg.App.ChromeRecycleAfter,
		RateLimitRPM:            cfg.App.RateLimitRPM,
		BraveAPIKey:             cfg.Brave.APIKey,
		SearXNGEndpoint:         cfg.Search.SearXNGEndpoint,
		StealthEnabled:          cfg.Search.StealthEnabled,
		DisableNativeSearch:     !cfg.Search.NativeEnabled,
		EnginesPath:             cfg.Search.EnginesPath,
		WebshareAPIKey:          cfg.Search.WebshareAPIKey,

		WebshareProxyURL:    cfg.Search.WebshareProxyURL,
		ProxyTier1:          cfg.Search.ProxyTier1,
		ProxyTier2:          cfg.Search.ProxyTier2,
		ProxyBudgetGB:       cfg.Search.ProxyBudgetGB,
		DynamicEngine:       cfg.App.DynamicEngine,
		DynamicCDPURL:       cfg.App.DynamicCDPURL,
		ConsentMode:         cfg.App.ConsentMode,
		SolverURL:           cfg.AntiBot.SolverURL,
		SolverToken:         cfg.AntiBot.SolverToken,
		DisableTelemetry:    !cfg.Telemetry.Enabled,
		TelemetryDir:        cfg.Telemetry.Dir,
		TelemetryRetainDays: cfg.Telemetry.RetainDays,
		ShutdownTimeout:     shutdownTimeout(),
		ScreenshotMaxHeight: cfg.App.ScreenshotMaxHeight,
	}
	application, err := app.New(opts)
	if err != nil {
		return fmt.Errorf("failed to initialise app: %w", err)
	}
	return application.Run(ctx)
}
