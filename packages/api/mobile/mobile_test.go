package mobile

import (
	"encoding/json"
	"fmt"
	"io"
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

func decodeStatus(t *testing.T, s string) status {
	t.Helper()
	var st status
	if err := json.Unmarshal([]byte(s), &st); err != nil {
		t.Fatalf("status %q is not JSON: %v", s, err)
	}
	return st
}

func pollControl(t *testing.T, addr string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := client.Get("http://" + addr + "/v1/control")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /v1/control = %d (%s), want 200", resp.StatusCode, body)
			}
			var bodyJSON struct {
				Enabled bool `json:"enabled"`
			}
			if err := json.Unmarshal(body, &bodyJSON); err != nil {
				t.Fatalf("decode /v1/control %q: %v", body, err)
			}
			if bodyJSON.Enabled {
				t.Fatal("control lane enabled with the bridge off, want enabled:false")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("server at %s never answered /v1/control (last error: %v)", addr, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStartServesControlAndStops(t *testing.T) {
	defer Stop()
	dir := t.TempDir()
	st := decodeStatus(t, Start(fmt.Sprintf(`{"port":"0","dataDir":%q}`, dir)))
	if !st.Running {
		t.Fatalf("Start status %+v, want running (error %q)", st, st.Error)
	}
	if !strings.HasPrefix(st.Addr, "127.0.0.1:") || strings.HasSuffix(st.Addr, ":0") {
		t.Fatalf("addr %q, want a real ephemeral loopback addr", st.Addr)
	}
	if st.DataDir != dir {
		t.Fatalf("data_dir %q, want %q", st.DataDir, dir)
	}
	pollControl(t, st.Addr)

	st = decodeStatus(t, Stop())
	if st.Running {
		t.Fatalf("after Stop status %+v, want not running", st)
	}
	if again := decodeStatus(t, Stop()); again.Running {
		t.Fatalf("second Stop status %+v, want not running (safe no-op)", again)
	}
}

func TestStartRefusesLANWithoutKey(t *testing.T) {
	defer Stop()
	Stop()
	st := decodeStatus(t, Start(fmt.Sprintf(`{"port":"0","dataDir":%q,"bindLAN":true}`, t.TempDir())))
	if st.Running {
		t.Fatalf("LAN-without-key start %+v, want refused", st)
	}
	if !strings.Contains(st.Error, "BindLAN") {
		t.Fatalf("error %q does not name the BindLAN/API-key refusal", st.Error)
	}
	if st.Addr != "" {
		t.Fatalf("addr %q set on refusal, want no listener", st.Addr)
	}
}

func TestRestartReplacesRunningInstance(t *testing.T) {
	defer Stop()
	dir := t.TempDir()
	first := decodeStatus(t, Start(fmt.Sprintf(`{"port":"0","dataDir":%q}`, dir)))
	if !first.Running {
		t.Fatalf("first Start %+v, want running (error %q)", first, first.Error)
	}
	pollControl(t, first.Addr)

	second := decodeStatus(t, Start(fmt.Sprintf(`{"port":"0","dataDir":%q}`, dir)))
	if !second.Running {
		t.Fatalf("second Start %+v, want running (error %q)", second, second.Error)
	}
	pollControl(t, second.Addr)
	if first.Addr != second.Addr {
		client := &http.Client{Timeout: time.Second}
		if resp, err := client.Get("http://" + first.Addr + "/v1/control"); err == nil {
			_ = resp.Body.Close()
			t.Fatalf("first addr %s still serving after restart replaced it", first.Addr)
		}
	}
	statusNow := decodeStatus(t, Status())
	if !statusNow.Running || statusNow.Addr != second.Addr {
		t.Fatalf("Status after restart %+v, want running at %s", statusNow, second.Addr)
	}
}

// A rejected restart config (bad JSON, missing dataDir, LAN without key)
// must not kill the healthy running instance: validation precedes the stop.
func TestRejectedRestartKeepsRunningInstance(t *testing.T) {
	defer Stop()
	dir := t.TempDir()
	good := decodeStatus(t, Start(fmt.Sprintf(`{"port":"0","dataDir":%q}`, dir)))
	if !good.Running {
		t.Fatalf("Start %+v, want running (error %q)", good, good.Error)
	}
	pollControl(t, good.Addr)

	for name, payload := range map[string]string{
		"bad json":        `{"port":`,
		"no dataDir":      `{"port":"0"}`,
		"LAN without key": fmt.Sprintf(`{"port":"0","dataDir":%q,"bindLAN":true}`, dir),
	} {
		rejected := decodeStatus(t, Start(payload))
		if rejected.Error == "" {
			t.Fatalf("%s: rejected Start %+v has no error", name, rejected)
		}
		still := decodeStatus(t, Status())
		if !still.Running || still.Addr != good.Addr {
			t.Fatalf("%s: rejected restart disturbed the instance: Status %+v, want running at %s", name, still, good.Addr)
		}
	}
	pollControl(t, good.Addr)
}

// Concurrent Starts serialize: the loser is stopped by the winner's Start,
// so after Stop no instance is orphaned and still listening.
func TestConcurrentStartsLeaveNoOrphan(t *testing.T) {
	defer Stop()
	dir := t.TempDir()
	payload := fmt.Sprintf(`{"port":"0","dataDir":%q}`, dir)
	results := make(chan status, 2)
	for i := 0; i < 2; i++ {
		go func() { results <- decodeStatus(t, Start(payload)) }()
	}
	addrs := map[string]bool{}
	for i := 0; i < 2; i++ {
		st := <-results
		if !st.Running {
			t.Fatalf("concurrent Start %+v, want running (error %q)", st, st.Error)
		}
		addrs[st.Addr] = true
	}
	decodeStatus(t, Stop())
	client := &http.Client{Timeout: time.Second}
	for addr := range addrs {
		if resp, err := client.Get("http://" + addr + "/v1/control"); err == nil {
			_ = resp.Body.Close()
			t.Fatalf("addr %s still serving after Stop: orphaned instance", addr)
		}
	}
}
