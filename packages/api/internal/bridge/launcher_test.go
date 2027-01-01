package bridge

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Michael-Obele/tomoshibi/pkg/logger"
)

func TestMain(m *testing.M) {
	logger.Init("error")
	os.Exit(m.Run())
}

func TestLauncherEnabled(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "browser")
	ext := filepath.Join(dir, "ext")
	l := &BrowserLauncher{Bin: bin, ExtDir: ext, ProfileDir: filepath.Join(dir, "profile")}

	if l.Enabled() {
		t.Fatal("enabled with missing binary and manifest")
	}
	var nilLauncher *BrowserLauncher
	if nilLauncher.Enabled() {
		t.Fatal("nil launcher reported enabled")
	}

	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if l.Enabled() {
		t.Fatal("enabled with missing manifest")
	}
	if err := os.MkdirAll(ext, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "manifest.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !l.Enabled() {
		t.Fatal("disabled with both binary and manifest present")
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func writeFakeBrowser(t *testing.T, dir, marker string) string {
	t.Helper()
	bin := filepath.Join(dir, "browser")
	script := fmt.Sprintf("#!/bin/sh\necho \"$$\" >> %s\nexec sleep 30\n", shellQuote(marker))
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ext := filepath.Join(dir, "ext")
	if err := os.MkdirAll(ext, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ext, "manifest.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	return bin
}

func markerLines(t *testing.T, marker string) []string {
	t.Helper()
	data, err := os.ReadFile(marker)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	return lines
}

func waitMarker(t *testing.T, marker string, want int) []string {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		lines := markerLines(t, marker)
		if len(lines) >= want {
			return lines
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("marker %s has %d lines, want %d", marker, len(markerLines(t, marker)), want)
	return nil
}

func killMarkerProcs(lines []string) {
	for _, line := range lines {
		pid, err := strconv.Atoi(strings.TrimSpace(line))
		if err == nil {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func TestLauncherEnsureSpawnsOnce(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	bin := writeFakeBrowser(t, dir, marker)
	l := &BrowserLauncher{Bin: bin, ExtDir: filepath.Join(dir, "ext"), ProfileDir: filepath.Join(dir, "profile")}

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- l.Ensure(context.Background())
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Ensure: %v", err)
		}
	}

	lines := waitMarker(t, marker, 1)
	t.Cleanup(func() { killMarkerProcs(lines) })
	if len(lines) != 1 {
		t.Fatalf("spawned %d processes, want 1", len(lines))
	}
	if err := l.Ensure(context.Background()); err != nil {
		t.Fatalf("Ensure after spawn: %v", err)
	}
	if got := len(markerLines(t, marker)); got != 1 {
		t.Fatalf("spawned %d processes after repeat Ensure, want 1", got)
	}
}

func TestLauncherEnsureDisabledNoSpawn(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	bin := writeFakeBrowser(t, dir, marker)
	ext := filepath.Join(dir, "ext")

	// Missing binary: no spawn, no error.
	missing := &BrowserLauncher{Bin: filepath.Join(dir, "nope"), ExtDir: ext, ProfileDir: filepath.Join(dir, "profile")}
	if err := missing.Ensure(context.Background()); err != nil {
		t.Fatalf("Ensure with missing binary: %v", err)
	}
	// Missing manifest: no spawn, no error.
	if err := os.Remove(filepath.Join(ext, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	noManifest := &BrowserLauncher{Bin: bin, ExtDir: ext, ProfileDir: filepath.Join(dir, "profile")}
	if err := noManifest.Ensure(context.Background()); err != nil {
		t.Fatalf("Ensure with missing manifest: %v", err)
	}
	if lines := markerLines(t, marker); len(lines) != 0 {
		killMarkerProcs(lines)
		t.Fatalf("disabled launcher spawned %d processes", len(lines))
	}
}
