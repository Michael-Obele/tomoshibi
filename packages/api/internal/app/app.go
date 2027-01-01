package app

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Michael-Obele/tomoshibi/internal/api"
	"github.com/Michael-Obele/tomoshibi/internal/api/handlers"
	"github.com/Michael-Obele/tomoshibi/internal/bridge"
	"github.com/Michael-Obele/tomoshibi/internal/config"
	"github.com/Michael-Obele/tomoshibi/internal/control"
	"github.com/Michael-Obele/tomoshibi/internal/domain"
	"github.com/Michael-Obele/tomoshibi/internal/recipe"
	"github.com/Michael-Obele/tomoshibi/internal/scraper"
	"github.com/Michael-Obele/tomoshibi/internal/search"
	"github.com/Michael-Obele/tomoshibi/internal/search/compat"
	"github.com/Michael-Obele/tomoshibi/internal/search/engines"
	"github.com/Michael-Obele/tomoshibi/internal/solver"
	"github.com/Michael-Obele/tomoshibi/internal/telemetry"
	"github.com/Michael-Obele/tomoshibi/internal/worker"
	"github.com/Michael-Obele/tomoshibi/pkg/logger"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
)

// workerDrainGrace bounds the wait for the embedded worker after the HTTP
// drain starts; asynq shutdown can block behind its 15s poll sleep, and
// queued tasks are durable in Redis if we stop waiting.
const workerDrainGrace = 5 * time.Second

// Options is the programmatic wiring for App: no env reads happen here, so a
// library caller (desktop CLI, tests, gomobile later) supplies every value.
type Options struct {
	// Port is the listen port; "" defaults to 7431 and "0" is ephemeral.
	Port string
	// BindLAN requests 0.0.0.0; it is refused without APIKeys unless
	// AllowUnauthenticatedLAN is set (desktop CLI only, never mobile).
	BindLAN                 bool
	AllowUnauthenticatedLAN bool
	// APIKeys enables X-API-Key auth on /v1 when non-empty.
	APIKeys []string
	// AllowEval enables the control lane's arbitrary-JS eval action.
	AllowEval bool
	// DataDir roots on-device state; telemetry lives under DataDir/telemetry.
	DataDir string
	// RedisURL empty means no Redis: no cache, crawl, worker or monitor.
	RedisURL string
	// EnableWorker starts the embedded asynq worker and monitor scheduler.
	EnableWorker bool
	// EnableChromedp attempts the Chrome allocator; a missing Chrome only
	// disables dynamic rendering (the scraper's own warmup degrade).
	EnableChromedp bool
	// DynamicEngine selects the remote CDP engine ("chromium", "obscura");
	// "" mirrors config's "chromium" default.
	DynamicEngine string
	// DynamicCDPURL overrides the remote engine's CDP websocket URL.
	DynamicCDPURL string
	// ConsentMode selects the cookie-consent hook; "" mirrors "accept".
	ConsentMode string
	// EnableBridge plus a non-empty BridgeStateDir enables the browser bridge.
	EnableBridge       bool
	BridgeStateDir     string
	BridgeTrustedPeers []string
	BridgeCodeTTL      time.Duration
	// CompatAddr empty means the SearXNG-compat listener stays off.
	CompatAddr string
	// HandoffTimeout 0 defaults to 5m (the control lane default).
	HandoffTimeout time.Duration
	// MaxSessions and IdleMinutes 0 default to 8 and 10.
	MaxSessions int
	IdleMinutes int

	// ServerMode mirrors config.Server.Mode ("debug", "release", "test");
	// "" defaults to "debug" like config.Load.
	ServerMode string
	// LogLevel mirrors config.App.LogLevel; "" defaults to "info".
	LogLevel            string
	ChromeRecycleAfter  int
	ScreenshotMaxHeight int
	RateLimitRPM        int
	BraveAPIKey         string
	SearXNGEndpoint     string
	StealthEnabled      bool
	// DisableNativeSearch opts out of the native engine layer; the
	// zero value keeps config.Load's default (native search on).
	DisableNativeSearch bool
	EnginesPath         string
	WebshareAPIKey      string
	WebshareProxyURL    string
	ProxyTier1          string
	ProxyTier2          string
	ProxyBudgetGB       string
	SolverURL           string
	SolverToken         string
	// DisableTelemetry opts out of telemetry; the zero value keeps
	// config.Load's default (telemetry on, 14 retained days).
	DisableTelemetry    bool
	TelemetryDir        string
	TelemetryRetainDays int
	// ShutdownTimeout bounds the drain Run starts on ctx cancel; 0 is 20s.
	ShutdownTimeout time.Duration
}

type appState int

const (
	stateNew appState = iota
	stateRunning
	stateStopped
)

// App is one wired Tomoshibi server: built by New, served by Run, torn down
// by Shutdown. The listener is bound in New so Addr reports a real port
// (including ephemeral) before Run starts.
type App struct {
	cfg             *config.Config
	shutdownTimeout time.Duration
	handoff         time.Duration

	listener       net.Listener
	srv            *http.Server
	compatSrv      *http.Server
	compatListener net.Listener

	redisClient     *redis.Client
	chromedpScraper *scraper.ChromedpScraper
	remoteScraper   *scraper.ChromedpScraper
	engineChild     *exec.Cmd
	telemetryStore  *telemetry.Store
	crawlHandler    *handlers.CrawlHandler
	workerServer    *asynq.Server
	workerStarted   bool
	monitorClient   *asynq.Client
	monitorKV       worker.KV
	scraperService  *scraper.Service

	bridgeServer      *bridge.Server
	bridgeState       *bridge.State
	bridgeDir         string
	bridgeRecipeCount int
	controlSvc        *control.Service

	mu            sync.Mutex
	state         appState
	runCtx        context.Context
	runCancel     context.CancelFunc
	serving       atomic.Bool
	compatServing atomic.Bool
	stopCh        chan struct{}
	shutdownDone  chan struct{}
	shutdownOnce  sync.Once
	shutdownErr   error
}

// resolveBind maps Options to a listen address: loopback by default, all
// interfaces only with an API key or the desktop-only unauthenticated opt-in.
func resolveBind(opts Options) (string, error) {
	port := opts.Port
	if port == "" {
		port = "7431"
	}
	if opts.BindLAN {
		if len(opts.APIKeys) == 0 && !opts.AllowUnauthenticatedLAN {
			return "", fmt.Errorf("BindLAN requires at least one API key (or AllowUnauthenticatedLAN): refusing to bind 0.0.0.0 without authentication")
		}
		return net.JoinHostPort("0.0.0.0", port), nil
	}
	return net.JoinHostPort("127.0.0.1", port), nil
}

// buildConfig builds the programmatic config the wiring reads, mirroring the
// defaults config.Load would produce; Options values win when set.
func buildConfig(opts Options) (*config.Config, time.Duration, time.Duration) {
	port := opts.Port
	if port == "" {
		port = "7431"
	}
	mode := opts.ServerMode
	if mode == "" {
		mode = "debug"
	}
	logLevel := opts.LogLevel
	if logLevel == "" {
		logLevel = "info"
	}
	handoff := opts.HandoffTimeout
	if handoff <= 0 {
		handoff = 5 * time.Minute
	}
	maxSessions := opts.MaxSessions
	if maxSessions <= 0 {
		maxSessions = 8
	}
	idleMinutes := opts.IdleMinutes
	if idleMinutes <= 0 {
		idleMinutes = 10
	}
	telemetryDir := opts.TelemetryDir
	if telemetryDir == "" && opts.DataDir != "" {
		telemetryDir = filepath.Join(opts.DataDir, "telemetry")
	}
	if telemetryDir == "" {
		telemetryDir = "data/telemetry"
	}
	telemetryRetainDays := opts.TelemetryRetainDays
	if telemetryRetainDays == 0 {
		telemetryRetainDays = 14
	}
	shutdownTimeout := opts.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = 20 * time.Second
	}
	dynamicEngine := opts.DynamicEngine
	if dynamicEngine == "" {
		dynamicEngine = "chromium"
	}
	consentMode := opts.ConsentMode
	if consentMode == "" {
		consentMode = "accept"
	}
	cfg := &config.Config{
		Server: config.ServerConfig{Port: port, Mode: mode},
		App: config.AppConfig{
			LogLevel:            logLevel,
			ChromeRecycleAfter:  opts.ChromeRecycleAfter,
			ScreenshotMaxHeight: opts.ScreenshotMaxHeight,
			APIKeys:             append([]string(nil), opts.APIKeys...),
			RateLimitRPM:        opts.RateLimitRPM,
			DynamicEngine:       dynamicEngine,
			DynamicCDPURL:       opts.DynamicCDPURL,
			ConsentMode:         consentMode,
		},
		Redis: config.RedisConfig{URL: opts.RedisURL},
		Brave: config.BraveConfig{APIKey: opts.BraveAPIKey},
		Search: config.SearchConfig{
			SearXNGEndpoint:  opts.SearXNGEndpoint,
			StealthEnabled:   opts.StealthEnabled,
			NativeEnabled:    !opts.DisableNativeSearch,
			CompatAddr:       opts.CompatAddr,
			EnginesPath:      opts.EnginesPath,
			WebshareAPIKey:   opts.WebshareAPIKey,
			WebshareProxyURL: opts.WebshareProxyURL,
			ProxyTier1:       opts.ProxyTier1,
			ProxyTier2:       opts.ProxyTier2,
			ProxyBudgetGB:    opts.ProxyBudgetGB,
		},
		AntiBot: config.AntiBotConfig{SolverURL: opts.SolverURL, SolverToken: opts.SolverToken},
		Control: config.ControlConfig{
			MaxSessions:    maxSessions,
			IdleMinutes:    idleMinutes,
			HandoffTimeout: int(handoff / time.Second),
			AllowEval:      opts.AllowEval,
		},
		Telemetry: config.TelemetryConfig{
			Enabled:    !opts.DisableTelemetry,
			Dir:        telemetryDir,
			RetainDays: telemetryRetainDays,
		},
	}
	return cfg, handoff, shutdownTimeout
}

// envFlag reads a boolean env var at call time; empty falls back to def.
func envFlag(name string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def
	}
	switch strings.ToLower(v) {
	case "false", "0", "no", "off":
		return false
	case "true", "1", "yes", "on":
		return true
	default:
		return def
	}
}

// spawnDynamicEngine starts a local CDP engine child and waits for its version
// endpoint before returning. A failure kills the child so it cannot leak.
func spawnDynamicEngine(ctx context.Context, bin, engineName string) (*exec.Cmd, error) {
	args := []string{"serve", "--host", "127.0.0.1", "--port", "9222"}
	if engineName == "obscura" {
		// Explicit /tmp storage: Fly may lack a usable HOME for the default dir.
		storageDir := filepath.Join(os.TempDir(), "tomoshi-obscura")
		_ = os.MkdirAll(storageDir, 0o755)
		args = append(args, "--stealth", "--storage-dir", storageDir)
	}
	cmd := exec.Command(bin, args...)
	// Child output goes to our stdout/stderr so Fly logs show why it died.
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", bin, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 500 * time.Millisecond}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(waitCtx, http.MethodGet, "http://127.0.0.1:9222/json/version", nil)
		if err != nil {
			stopEngineChild(cmd)
			return nil, err
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return cmd, nil
			}
		}
		select {
		case <-waitCtx.Done():
			stopEngineChild(cmd)
			return nil, fmt.Errorf("wait for %s CDP: %w", engineName, waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func stopEngineChild(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		logger.Log.Warn("Dynamic engine child kill failed", "error", err)
	}
	if err := cmd.Wait(); err != nil {
		logger.Log.Warn("Dynamic engine child wait failed", "error", err)
	}
}

func resolveBridgeExtensionDir() string {
	var candidates []string
	if v := os.Getenv("BRIDGE_EXTENSION_DIR"); v != "" {
		candidates = append(candidates, v)
	}
	candidates = append(candidates, "/app/bridge-extension",
		"../bridge/.output/chrome-mv3", "../../bridge/.output/chrome-mv3")
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
	}
	return os.Getenv("BRIDGE_EXTENSION_DIR")
}

// rootHandler puts /bridge in front of gin instead of inside it, so a
// WebSocket upgrade hijacks before any wrapper writes a status.
func rootHandler(router http.Handler, bridgeServer *bridge.Server) http.Handler {
	if bridgeServer == nil {
		return router
	}
	mux := http.NewServeMux()
	mux.Handle("/bridge", http.HandlerFunc(bridgeServer.ServeWS))
	mux.Handle("/", router)
	return mux
}

// New builds exactly what the desktop run() wires today, in the same order.
// Deliberate differences: the bind follows resolveBind, ctx-bound starters
// (bridge, control, monitor scheduler, compat serve) begin in Run, and an
// unparseable worker Redis URL is an error instead of a panic.
func New(opts Options) (*App, error) {
	bindAddr, err := resolveBind(opts)
	if err != nil {
		return nil, err
	}
	cfg, handoff, shutdownTimeout := buildConfig(opts)
	logger.Init(cfg.App.LogLevel)

	a := &App{
		cfg:             cfg,
		shutdownTimeout: shutdownTimeout,
		handoff:         handoff,
		stopCh:          make(chan struct{}),
		shutdownDone:    make(chan struct{}),
	}

	var redisClient *redis.Client
	if opts.RedisURL != "" {
		opt, err := redis.ParseURL(opts.RedisURL)
		if err != nil {
			logger.Log.Warn("Invalid Redis URL", "error", err)
		} else {
			redisClient = redis.NewClient(opt)
			a.redisClient = redisClient
			logger.Log.Info("Redis caching enabled")
		}
	}

	collyScraper := scraper.NewCollyScraper()
	var chromedpScraper *scraper.ChromedpScraper
	var dynScraper domain.Scraper
	selected := cfg.App.DynamicEngine
	synthetic := selected == "obscura"
	noChromium := envFlag("DYNAMIC_NO_CHROMIUM", false)
	useRemote := cfg.App.DynamicCDPURL != "" || synthetic
	engineName := selected
	if engineName == "" || engineName == "chromium" {
		engineName = "obscura"
	}

	if opts.EnableChromedp && !noChromium {
		chromedpScraper = scraper.NewChromedpScraperWithConfig(cfg.App.ChromeRecycleAfter, cfg.App.ScreenshotMaxHeight)
		chromedpScraper.ConsentMode = cfg.App.ConsentMode
		a.chromedpScraper = chromedpScraper
		dynScraper = chromedpScraper
	}

	if useRemote {
		remoteURL := cfg.App.DynamicCDPURL
		spawnFailed := false
		if remoteURL == "" && synthetic {
			if bin := os.Getenv("DYNAMIC_BIN"); bin != "" {
				if st, err := os.Stat(bin); err == nil && !st.IsDir() {
					cmd, err := spawnDynamicEngine(context.Background(), bin, engineName)
					if err != nil {
						spawnFailed = true
						logger.Log.Error("Dynamic engine child failed to become ready", "bin", bin,
							"engine", engineName, "error", err)
					} else {
						a.engineChild = cmd
						remoteURL = "ws://127.0.0.1:9222/devtools/browser"
						logger.Log.Info("Dynamic engine child ready", "bin", bin, "engine", engineName)
					}
				} else {
					spawnFailed = true
					logger.Log.Error("Dynamic engine binary missing", "bin", bin, "engine", engineName,
						"error", err)
				}
			}
		}
		if remoteURL == "" && spawnFailed && chromedpScraper != nil {
			// A dead remote would fail every scrape first; go straight to Chromium.
			logger.Log.Warn("Dynamic engine unavailable, using Chromium", "engine", engineName)
			dynScraper = chromedpScraper
		} else {
			if remoteURL == "" {
				remoteURL = "ws://127.0.0.1:9222/devtools/browser"
				if noChromium && synthetic {
					logger.Log.Error("dynamic rendering unavailable: no DYNAMIC_CDP_URL, DYNAMIC_BIN unset or unreadable")
				}
			}
			remote := scraper.NewChromedpScraperWithEngine(cfg.App.ChromeRecycleAfter, cfg.App.ScreenshotMaxHeight, remoteURL, engineName)
			remote.ConsentMode = cfg.App.ConsentMode
			a.remoteScraper = remote
			if chromedpScraper != nil {
				dynScraper = scraper.NewFallbackScraper(remote, chromedpScraper)
				logger.Log.Info("Dynamic engine fallback enabled", "engine", engineName, "cdp", remoteURL,
					"consent", cfg.App.ConsentMode)
			} else {
				dynScraper = remote
				logger.Log.Info("Dynamic engine enabled without Chromium fallback", "engine", engineName,
					"cdp", remoteURL, "consent", cfg.App.ConsentMode)
			}
		}
	} else if opts.EnableChromedp && noChromium {
		logger.Log.Error("dynamic rendering unavailable: DYNAMIC_NO_CHROMIUM without synthetic engine or CDP URL")
	}

	var scraperOpts []scraper.Option
	if cfg.AntiBot.SolverURL != "" {
		scraperOpts = append(scraperOpts,
			scraper.WithSolver(solver.NewHTTP(cfg.AntiBot.SolverURL, cfg.AntiBot.SolverToken)))
		logger.Log.Info("Anti-bot solver addon enabled", "url", cfg.AntiBot.SolverURL)
	}

	var bridgeTransport *scraper.BridgeTransport
	if opts.EnableBridge && opts.BridgeStateDir != "" {
		st, err := bridge.NewState(opts.BridgeStateDir, logger.Log, bridge.WithCodeTTL(opts.BridgeCodeTTL))
		if err != nil {
			logger.Log.Warn("Bridge disabled: state init failed", "error", err)
		} else {
			bridgeArgs := []bridge.Option{bridge.WithTrustedPeers(opts.BridgeTrustedPeers...)}
			if envFlag("BRIDGE_AUTO_LAUNCH", true) {
				bin := os.Getenv("BRIDGE_BROWSER_BIN")
				if bin == "" {
					bin = os.Getenv("CHROME_BIN")
				}
				launcher := &bridge.BrowserLauncher{
					Bin:        bin,
					ProfileDir: filepath.Join(opts.BridgeStateDir, "browser-profile"),
					ExtDir:     resolveBridgeExtensionDir(),
				}
				if launcher.Enabled() {
					logger.Log.Info("Bridge browser auto-launch enabled", "bin", launcher.Bin,
						"extension", launcher.ExtDir)
				} else {
					logger.Log.Warn("Bridge browser auto-launch disabled: browser binary or extension missing",
						"bin", launcher.Bin, "extension", launcher.ExtDir)
				}
				bridgeArgs = append(bridgeArgs, bridge.WithBrowserLauncher(launcher))
			}
			a.bridgeServer = bridge.NewServer(st, logger.Log, bridgeArgs...)
			a.bridgeState = st
			a.bridgeDir = opts.BridgeStateDir
			registry := recipe.LoadRegistry(opts.BridgeStateDir)
			for _, w := range registry.Warnings() {
				logger.Log.Warn("Recipe skipped", "reason", w)
			}
			bridgeTransport = scraper.NewBridgeTransport(a.bridgeServer, registry)
			a.bridgeRecipeCount = len(registry.All())
			scraperOpts = append(scraperOpts, scraper.WithBridge(bridgeTransport))
		}
	}
	a.scraperService = scraper.NewService(collyScraper, dynScraper, redisClient, scraperOpts...)

	scrapeHandler := handlers.NewScrapeHandler(a.scraperService)

	var stealthFetcher search.BrowserFetcher
	if cfg.Search.StealthEnabled {
		if chromedpScraper != nil {
			stealthFetcher = chromedpScraper
			logger.Log.Info("Stealth search enabled (reusing chromedp allocator)")
		}
	}

	var recorder telemetry.Recorder = telemetry.Nop{}
	if cfg.Telemetry.Enabled {
		store, err := telemetry.New(cfg.Telemetry.Dir, cfg.Telemetry.RetainDays)
		if err != nil {
			logger.Log.Warn("Telemetry disabled: cannot open store", "dir", cfg.Telemetry.Dir, "error", err)
		} else {
			recorder = store
			a.telemetryStore = store
			logger.Log.Info("Search telemetry recording", "dir", cfg.Telemetry.Dir, "retain_days", cfg.Telemetry.RetainDays)
		}
	}

	var nativeSvc *search.NativeService
	if cfg.Search.NativeEnabled {
		reg, err := engines.LoadRegistry(cfg.Search.EnginesPath)
		if err != nil {
			logger.Log.Warn("Engine registry failed to load; native search disabled", "error", err)
		} else {
			pool := engines.NewProxyPool(engines.ProxyOptions{
				WebshareAPIKey:   cfg.Search.WebshareAPIKey,
				WebshareProxyURL: cfg.Search.WebshareProxyURL,
				Tier1:            cfg.Search.ProxyTier1,
				Tier2:            cfg.Search.ProxyTier2,
				BudgetGB:         cfg.Search.ProxyBudgetGB,
			})
			nativeSvc = search.NewNativeService(engines.NewEngines(reg, pool),
				search.WithMaxPerDomain(reg.Fusion().MaxPerDomain))
			nativeSvc.SetRecorder(recorder)
			logger.Log.Info("Native search engines loaded", "count", len(nativeSvc.Engines()))
		}
	}
	browserSvc := browserSearchRung(bridgeTransport)
	hybrid := search.NewHybridServiceWithLadder(recorder, nativeSvc, browserSvc, cfg.Brave.APIKey, cfg.Search.SearXNGEndpoint, stealthFetcher)
	searchSvc := search.NewCachedService(hybrid, redisClient)
	searchHandler := handlers.NewSearchHandler(searchSvc, handlers.WithScraper(a.scraperService), handlers.WithBrowserSearch(browserSvc), handlers.WithPageFetcher(a.scraperService), handlers.WithBridgeServer(a.bridgeServer))

	// Compat also needs nativeSvc, as today: its handler dereferences the
	// reporter on every search, so a nil native service must not listen.
	if opts.CompatAddr != "" && nativeSvc != nil {
		ln, err := net.Listen("tcp", opts.CompatAddr)
		if err != nil {
			logger.Log.Warn("Compat listener failed", "addr", opts.CompatAddr, "error", err)
		} else {
			a.compatListener = ln
			a.compatSrv = &http.Server{
				Addr:              opts.CompatAddr,
				Handler:           compat.NewHandler(nativeSvc),
				ReadHeaderTimeout: 10 * time.Second,
			}
			logger.Log.Info("SearXNG-compat listener started", "addr", opts.CompatAddr)
		}
	}

	// Crawl handler registers on Redis alone (today's split); only the
	// embedded worker + scheduler follow EnableWorker. Keeping the brief's
	// literal EnableWorker gate here would change DISABLE_WORKER desktops.
	if opts.RedisURL != "" {
		handler, err := handlers.NewCrawlHandler(opts.RedisURL)
		if err != nil {
			logger.Log.Warn("Redis not available, asynchronous crawling disabled", "error", err)
		} else {
			a.crawlHandler = handler
			logger.Log.Info("Asynchronous crawling enabled with Redis")
			if opts.EnableWorker {
				redisOpt, err := worker.RedisClientOpt(opts.RedisURL)
				if err != nil {
					a.closeResources()
					return nil, fmt.Errorf("embedded worker redis config: %w", err)
				}
				logger.Log.Info("Starting Embedded Worker (Monolith Mode)")
				a.workerServer = worker.NewServer(cfg, logger.Log)
				mux := asynq.NewServeMux()
				worker.RegisterHandlers(mux, a.scraperService, logger.Log)
				monitorKV := worker.NewRedisKV(redisClient)
				a.monitorKV = monitorKV
				worker.RegisterMonitorHandler(mux, a.scraperService, monitorKV, logger.Log)
				a.monitorClient = asynq.NewClient(redisOpt)
				if err := a.workerServer.Start(mux); err != nil {
					a.closeResources()
					return nil, fmt.Errorf("embedded worker failed to start: %w", err)
				}
				a.workerStarted = true
			}
		}
	} else {
		logger.Log.Warn("Redis URL not configured, asynchronous crawling disabled")
	}

	bridgeHandler := handlers.NewBridgeHandler(a.bridgeServer)

	controlLimits := control.Limits{
		MaxSessions:    cfg.Control.MaxSessions,
		IdleMinutes:    cfg.Control.IdleMinutes,
		HandoffSeconds: cfg.Control.HandoffTimeout,
	}
	if a.bridgeServer != nil {
		a.controlSvc = control.NewService(a.bridgeServer, cfg.Control.MaxSessions, cfg.Control.IdleMinutes,
			control.WithLogger(logger.Log),
			control.WithHandoffTimeout(handoff),
			control.WithEvalAllowed(cfg.Control.AllowEval))
	}
	controlHandler := handlers.NewControlHandler(a.controlSvc, controlLimits)

	router := api.NewRouter(cfg, logger.Log, scrapeHandler, a.crawlHandler, searchHandler, bridgeHandler, controlHandler, redisClient)

	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		a.closeResources()
		return nil, fmt.Errorf("listen %s: %w", bindAddr, err)
	}
	a.listener = ln
	a.srv = &http.Server{
		Addr:              bindAddr,
		Handler:           rootHandler(router, a.bridgeServer),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	return a, nil
}

// Addr returns the effective listen address, with the real port when the
// configured port was ephemeral.
func (a *App) Addr() string {
	if a == nil {
		return ""
	}
	if a.listener != nil {
		return a.listener.Addr().String()
	}
	if a.srv != nil {
		return a.srv.Addr
	}
	return ""
}

// Run serves until ctx is cancelled (then drains), the server fails, or
// Shutdown is called from another goroutine.
func (a *App) Run(ctx context.Context) error {
	if a == nil {
		return fmt.Errorf("app: Run on nil App")
	}
	a.mu.Lock()
	if a.state != stateNew {
		a.mu.Unlock()
		return fmt.Errorf("app: Run called on an App that is not new")
	}
	a.state = stateRunning
	a.mu.Unlock()

	// Internal ctx parented on the caller's, so Shutdown alone (without a
	// caller cancel) still stops the bridge/control/scheduler tickers.
	runCtx := a.setRunContext(ctx)
	a.startBackground(runCtx)

	serverErr := make(chan error, 1)
	a.serving.Store(true)
	go func() {
		if err := a.srv.Serve(a.listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()
	logger.Log.Info("Server listening", "addr", a.srv.Addr)

	select {
	case err := <-serverErr:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
		defer cancel()
		if err := a.Shutdown(shutdownCtx); err != nil {
			logger.Log.Warn("Shutdown did not complete cleanly", "error", err)
		}
		return fmt.Errorf("server failed: %w", err)
	case <-ctx.Done():
		logger.Log.Info("Shutdown signal received, draining")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
		defer cancel()
		if err := a.Shutdown(shutdownCtx); err != nil {
			logger.Log.Warn("Shutdown did not complete cleanly", "error", err)
		}
		return nil
	case <-a.stopCh:
		<-a.shutdownDone
		return a.shutdownErr
	}
}

// setRunContext stores the internal run context under mu so a concurrent
// Shutdown (or closeResources) never races Run's write to runCancel.
func (a *App) setRunContext(ctx context.Context) context.Context {
	runCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.runCtx = runCtx
	a.runCancel = cancel
	a.mu.Unlock()
	return runCtx
}

// cancelRun invokes the stored run cancel, if Run set one, under the same lock.
func (a *App) cancelRun() {
	a.mu.Lock()
	cancel := a.runCancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// startBackground begins the ctx-bound goroutines; New could not, because
// the caller's lifecycle context only arrives with Run.
func (a *App) startBackground(ctx context.Context) {
	if a.bridgeServer != nil {
		a.bridgeServer.Start(ctx)
		if extra := a.bridgeServer.TrustedPeers(); len(extra) > 0 {
			logger.Log.Warn("Bridge accepts non-loopback peers", "peers", extra,
				"note", "only set BRIDGE_TRUSTED_PEERS when a proxy or container hides the real peer")
		}
		if a.bridgeState != nil {
			if err := a.bridgeState.Publish(a.cfg.Server.Port); err != nil {
				logger.Log.Warn("Bridge: could not record the port", "error", err)
			}
		}
		logger.Log.Info("Bridge ready", "pairing_code", a.bridgeServer.Code(), "state", a.bridgeDir,
			"recipes", a.bridgeRecipeCount)
	}
	if a.controlSvc != nil {
		a.controlSvc.Start(ctx)
		logger.Log.Info("Control lane ready", "max_sessions", a.cfg.Control.MaxSessions,
			"idle_minutes", a.cfg.Control.IdleMinutes, "handoff_seconds", a.cfg.Control.HandoffTimeout,
			"eval_allowed", a.cfg.Control.AllowEval)
	}
	if a.compatSrv != nil {
		// Synchronous flag: teardown must know the listener was handed to
		// Serve before the goroutine runs, or it would double-close it.
		a.compatServing.Store(true)
		go func() {
			if err := a.compatSrv.Serve(a.compatListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Log.Warn("Compat listener failed", "addr", a.compatSrv.Addr, "error", err)
			}
		}()
	}
	if a.workerServer != nil && a.monitorClient != nil {
		go worker.StartMonitorScheduler(ctx, a.monitorKV, a.monitorClient, a.scraperService, logger.Log)
	}
}

// Shutdown drains and closes the App. It is idempotent, and safe to call
// instead of cancelling Run's context.
func (a *App) Shutdown(ctx context.Context) error {
	if a == nil {
		return nil
	}
	a.shutdownOnce.Do(func() {
		close(a.stopCh)
		a.cancelRun()
		a.mu.Lock()
		a.state = stateStopped
		a.mu.Unlock()
		a.shutdownErr = a.teardown(ctx)
		close(a.shutdownDone)
	})
	return a.shutdownErr
}

// teardown follows today's drain order: worker shutdown overlaps the HTTP
// drain, then deferred closes run in reverse registration order.
func (a *App) teardown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var workerDone chan struct{}
	if a.workerServer != nil {
		workerDone = make(chan struct{})
		go func() {
			defer close(workerDone)
			a.workerServer.Shutdown()
		}()
	}
	if a.srv != nil {
		if err := a.srv.Shutdown(ctx); err != nil {
			logger.Log.Warn("HTTP shutdown did not complete cleanly", "error", err)
		} else {
			logger.Log.Info("HTTP server stopped")
		}
	}
	if a.listener != nil && !a.serving.Load() {
		if err := a.listener.Close(); err != nil {
			logger.Log.Warn("Listener close failed", "error", err)
		}
	}
	if a.compatSrv != nil {
		if err := a.compatSrv.Shutdown(ctx); err != nil {
			logger.Log.Warn("Compat listener shutdown did not complete cleanly", "error", err)
		} else {
			logger.Log.Info("Compat listener stopped")
		}
	}
	// Shutdown-before-Run never served the compat listener, so the server
	// shutdown above cannot close it; free the raw listener ourselves.
	if a.compatListener != nil && !a.compatServing.Load() {
		if err := a.compatListener.Close(); err != nil {
			logger.Log.Warn("Compat listener close failed", "error", err)
		}
	}
	if workerDone != nil {
		graceCtx, graceCancel := context.WithTimeout(context.Background(), workerDrainGrace)
		defer graceCancel()
		select {
		case <-workerDone:
			logger.Log.Info("Embedded worker stopped")
		case <-graceCtx.Done():
			logger.Log.Info("Embedded worker still draining; exiting anyway, in-flight tasks will be retried",
				"grace", workerDrainGrace)
		}
	}
	if a.monitorClient != nil {
		a.monitorClient.Close()
	}
	if a.crawlHandler != nil {
		a.crawlHandler.Close()
	}
	if a.telemetryStore != nil {
		if err := a.telemetryStore.Close(); err != nil {
			logger.Log.Warn("Telemetry store close failed", "error", err)
		}
	}
	if a.remoteScraper != nil {
		a.remoteScraper.Close()
	}
	if a.chromedpScraper != nil {
		a.chromedpScraper.Close()
	}
	stopEngineChild(a.engineChild)
	a.engineChild = nil
	if a.redisClient != nil {
		if err := a.redisClient.Close(); err != nil {
			logger.Log.Warn("Redis close failed", "error", err)
		}
	}
	logger.Log.Info("Shutdown complete")
	return nil
}

// closeResources frees a partially built App after a New error. A worker
// that started (later steps failed) is shut down; one that failed to start
// is not, matching today's defers on that path.
func (a *App) closeResources() {
	a.cancelRun()
	if a.workerStarted && a.workerServer != nil {
		a.workerServer.Shutdown()
	}
	if a.listener != nil {
		if err := a.listener.Close(); err != nil {
			logger.Log.Warn("Listener close failed", "error", err)
		}
	}
	if a.compatListener != nil {
		if err := a.compatListener.Close(); err != nil {
			logger.Log.Warn("Compat listener close failed", "error", err)
		}
	}
	if a.compatSrv != nil {
		if err := a.compatSrv.Close(); err != nil {
			logger.Log.Warn("Compat listener close failed", "error", err)
		}
	}
	if a.monitorClient != nil {
		a.monitorClient.Close()
	}
	if a.crawlHandler != nil {
		a.crawlHandler.Close()
	}
	if a.telemetryStore != nil {
		if err := a.telemetryStore.Close(); err != nil {
			logger.Log.Warn("Telemetry store close failed", "error", err)
		}
	}
	if a.remoteScraper != nil {
		a.remoteScraper.Close()
	}
	if a.chromedpScraper != nil {
		a.chromedpScraper.Close()
	}
	stopEngineChild(a.engineChild)
	a.engineChild = nil
	if a.redisClient != nil {
		if err := a.redisClient.Close(); err != nil {
			logger.Log.Warn("Redis close failed", "error", err)
		}
	}
}
