package bridge

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"

	"github.com/Michael-Obele/tomoshibi/pkg/logger"
)

// BrowserLauncher starts a visible browser with the bridge extension loaded.
type BrowserLauncher struct {
	Bin, ProfileDir, ExtDir string

	mu   sync.Mutex
	cmd  *exec.Cmd
	done chan struct{}
}

// Enabled reports whether a browser binary and extension are configured.
func (l *BrowserLauncher) Enabled() bool {
	if l == nil {
		return false
	}
	bin, err := os.Stat(l.Bin)
	if err != nil || bin.IsDir() {
		return false
	}
	_, err = os.Stat(filepath.Join(l.ExtDir, "manifest.json"))
	return err == nil
}

func (l *BrowserLauncher) isRunning() bool {
	if l.cmd == nil || l.cmd.Process == nil {
		return false
	}
	select {
	case <-l.done:
		return false
	default:
		return true
	}
}

// Ensure starts the browser once, leaving it running for the human to use.
func (l *BrowserLauncher) Ensure(_ context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.Enabled() {
		return nil
	}
	if l.isRunning() {
		return nil
	}
	if err := os.MkdirAll(l.ProfileDir, 0o755); err != nil {
		return fmt.Errorf("create browser profile dir: %w", err)
	}

	// No headless flag and no context-bound kill: this is the user's browser,
	// not a request-scoped process to tear down on shutdown.
	cmd := exec.Command(l.Bin,
		"--user-data-dir="+l.ProfileDir,
		"--load-extension="+l.ExtDir,
		"--no-first-run",
		"--new-window",
		"about:blank",
	)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start browser: %w", err)
	}
	done := make(chan struct{})
	l.cmd = cmd
	l.done = done

	go func() {
		err := cmd.Wait()
		if err != nil && logger.Log != nil {
			logger.Log.Warn("Bridge browser exited", "error", err)
		}
		close(done)
		l.mu.Lock()
		if l.cmd == cmd {
			l.cmd = nil
			l.done = nil
		}
		l.mu.Unlock()
	}()
	return nil
}
