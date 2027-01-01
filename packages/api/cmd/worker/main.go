package main

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"time"

	"github.com/Michael-Obele/tomoshibi/internal/config"
	"github.com/Michael-Obele/tomoshibi/internal/domain"
	"github.com/Michael-Obele/tomoshibi/internal/scraper"
	"github.com/Michael-Obele/tomoshibi/internal/solver"
	"github.com/Michael-Obele/tomoshibi/internal/worker"
	"github.com/Michael-Obele/tomoshibi/pkg/logger"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"
)

func main() {
	code, err := run()
	if err != nil {
		if logger.Log != nil {
			logger.Log.Error("Worker exited with error", "error", err)
		} else {
			fmt.Printf("Worker exited with error: %v\n", err)
		}
	}
	os.Exit(code)
}

// waitCDP polls the local CDP HTTP endpoint until the spawned engine is ready.
func waitCDP() error {
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://127.0.0.1:9222/json/version")
		if err == nil {
			status := resp.StatusCode
			if closeErr := resp.Body.Close(); closeErr != nil {
				logger.Log.Debug("CDP probe close", "error", closeErr)
			}
			if status == http.StatusOK {
				return nil
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("CDP endpoint not ready within 15s")
}

// run holds the worker lifecycle. It returns an exit code rather than
// calling os.Exit directly so deferred cleanup (browser, Redis) runs —
// otherwise Chrome subprocesses outlive the process on every restart.
func run() (int, error) {
	// 1. Load Configuration
	cfg, err := config.Load()
	if err != nil {
		return 1, fmt.Errorf("failed to load config: %w", err)
	}

	// 2. Initialize Logger
	logger.Init(cfg.App.LogLevel)
	logger.Log.Info("Starting Tomoshibi Worker")

	// Check if Redis is configured
	if cfg.Redis.URL == "" {
		logger.Log.Warn("Redis URL not configured, worker cannot start. Use synchronous scraping only.")
		return 0, nil
	}

	// 3. Initialize Scrapers
	// Create standard go-redis client for caching (asynq uses its own connection)
	redisOpt, err := redis.ParseURL(cfg.Redis.URL)
	if err != nil {
		return 1, fmt.Errorf("failed to parse Redis URI: %w", err)
	}
	redisClient := redis.NewClient(redisOpt)
	defer redisClient.Close()

	collyScraper := scraper.NewCollyScraper()

	selected := cfg.App.DynamicEngine
	useSynthetic := cfg.App.DynamicCDPURL != "" || selected == "obscura"
	noChromium := os.Getenv("DYNAMIC_NO_CHROMIUM") == "true" || os.Getenv("DYNAMIC_NO_CHROMIUM") == "1"

	var chromium *scraper.ChromedpScraper
	var dyn domain.Scraper
	if !useSynthetic || !noChromium {
		chromium = scraper.NewChromedpScraperWithConfig(cfg.App.ChromeRecycleAfter, cfg.App.ScreenshotMaxHeight)
		chromium.ConsentMode = cfg.App.ConsentMode
		defer chromium.Close()
		dyn = chromium
	}

	if useSynthetic {
		remoteURL := cfg.App.DynamicCDPURL
		engineName := selected
		if engineName == "" || engineName == "chromium" {
			engineName = "obscura"
		}
		bin := os.Getenv("DYNAMIC_BIN")
		if remoteURL == "" {
			remoteURL = "ws://127.0.0.1:9222/devtools/browser"
			if st, statErr := os.Stat(bin); bin != "" && statErr == nil && !st.IsDir() {
				args := []string{"serve", "--host", "127.0.0.1", "--port", "9222"}
				if engineName == "obscura" {
					args = append(args, "--stealth")
				}
				cmd := exec.Command(bin, args...)
				if startErr := cmd.Start(); startErr != nil {
					logger.Log.Error("Dynamic engine spawn failed", "bin", bin, "error", startErr)
				} else {
					defer func() {
						if killErr := cmd.Process.Kill(); killErr != nil {
							logger.Log.Warn("Dynamic engine child kill", "error", killErr)
						}
						if waitErr := cmd.Wait(); waitErr != nil {
							logger.Log.Debug("Dynamic engine child exit", "error", waitErr)
						}
					}()
					if cdpErr := waitCDP(); cdpErr != nil {
						logger.Log.Error("Dynamic engine CDP not ready", "bin", bin, "error", cdpErr)
					}
				}
			} else if noChromium {
				logger.Log.Error("DYNAMIC_NO_CHROMIUM set but neither DYNAMIC_CDP_URL nor a usable DYNAMIC_BIN is configured")
			}
		}
		remote := scraper.NewChromedpScraperWithEngine(cfg.App.ChromeRecycleAfter, cfg.App.ScreenshotMaxHeight, remoteURL, engineName)
		remote.ConsentMode = cfg.App.ConsentMode
		defer remote.Close()
		if chromium == nil {
			dyn = remote
		} else {
			// Fall back to local Chromium when the synthetic engine fails.
			dyn = scraper.NewFallbackScraper(remote, chromium)
		}
		logger.Log.Info("Dynamic engine selected", "engine", engineName, "cdp", remoteURL, "consent", cfg.App.ConsentMode)
	}

	var scraperOpts []scraper.Option
	if cfg.AntiBot.SolverURL != "" {
		scraperOpts = append(scraperOpts,
			scraper.WithSolver(solver.NewHTTP(cfg.AntiBot.SolverURL, cfg.AntiBot.SolverToken)))
		logger.Log.Info("Anti-bot solver addon enabled", "url", cfg.AntiBot.SolverURL)
	}
	scraperService := scraper.NewService(collyScraper, dyn, redisClient, scraperOpts...)

	// 4. Initialize Asynq Server
	srv := worker.NewServer(cfg, logger.Log)

	// 5. Register Handlers
	mux := asynq.NewServeMux()
	worker.RegisterHandlers(mux, scraperService, logger.Log)

	// 6. Run. asynq's Run installs its own SIGTERM/SIGINT handler and drains
	// in-flight tasks before returning, so the standalone worker needs no
	// signal wiring of its own — unlike cmd/api, which must coordinate the
	// drain with an HTTP server.
	logger.Log.Info("Worker is running...")
	if err := srv.Run(mux); err != nil {
		return 1, fmt.Errorf("could not run worker server: %w", err)
	}

	logger.Log.Info("Worker shutdown complete")
	return 0, nil
}
