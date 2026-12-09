package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Michael-Obele/tomoshibi/internal/control"
	"github.com/gin-gonic/gin"
)

type fakeControl struct {
	tabID    int
	refused  bool
	released []bool
	network  bool
	console  bool

	handoffErr       error
	handoffCancelled bool
}

func (f *fakeControl) Handoff(_ context.Context, _ int, _, _ string, _ time.Duration) (bool, error) {
	if f.handoffErr != nil {
		return false, f.handoffErr
	}
	return f.handoffCancelled, nil
}

func (f *fakeControl) OpenTab(_ context.Context, url string) (int, string, error) {
	f.tabID++
	return f.tabID, url, nil
}

func (f *fakeControl) RunAction(_ context.Context, _ int, action string, _ json.RawMessage) (json.RawMessage, error) {
	if f.refused && action != "snapshot" {
		return nil, &controlRefused{reason: "ref @1a0 expired, take a new snapshot"}
	}
	if action == "snapshot" {
		return json.RawMessage(`{"url":"https://example.com/","title":"Example","outline":"- button \"Go\" ref=@1a0","refs":[{"ref":"@1a0","role":"button","name":"Go","tag":"button","visible":true}],"ref_count":1,"truncated":false}`), nil
	}
	return json.RawMessage(`{"url":"https://example.com/next","title":"Next"}`), nil
}

func (f *fakeControl) CloseTab(_ context.Context, _ int, release bool) error {
	f.released = append(f.released, release)
	return nil
}

func (f *fakeControl) AllowsOrigin(origin string) bool { return origin != "https://blocked.test" }
func (f *fakeControl) ExtensionConnected() bool        { return true }

func (f *fakeControl) StartNetworkCapture(_ context.Context, _ int) error {
	f.network = true
	return nil
}
func (f *fakeControl) StopNetworkCapture(_ context.Context, _ int) error {
	f.network = false
	return nil
}
func (f *fakeControl) NetworkCapture(_ int) (json.RawMessage, error) {
	return json.RawMessage(`{"responses":[{"url":"https://example.com/api","method":"GET","status":200,"body":"{\"ok\":true}"}],"truncated":false}`), nil
}

func (f *fakeControl) StartConsoleCapture(_ context.Context, _ int) error {
	f.console = true
	return nil
}
func (f *fakeControl) StopConsoleCapture(_ context.Context, _ int) error {
	f.console = false
	return nil
}
func (f *fakeControl) ConsoleCapture(_ int) (json.RawMessage, error) {
	return json.RawMessage(`{"entries":[{"level":"log","text":"hello","ts":1}],"truncated":false}`), nil
}

type controlRefused struct{ reason string }

func (c *controlRefused) Error() string       { return c.reason }
func (c *controlRefused) ActionRefused() bool { return true }

func newControlTestServer(t *testing.T, svc *control.Service) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := NewControlHandler(svc, control.Limits{MaxSessions: 8, IdleMinutes: 10})
	r := gin.New()
	r.GET("/v1/control", h.Status)
	r.POST("/v1/control/sessions", h.Open)
	r.GET("/v1/control/sessions", h.List)
	r.GET("/v1/control/sessions/:id", h.Get)
	r.POST("/v1/control/sessions/:id/act", h.Act)
	r.POST("/v1/control/sessions/:id/handoff", h.Handoff)
	r.GET("/v1/control/sessions/:id/snapshot", h.Snapshot)
	r.POST("/v1/control/sessions/:id/screenshot", h.Screenshot)
	r.POST("/v1/control/sessions/:id/network", h.Network)
	r.GET("/v1/control/sessions/:id/network", h.NetworkRead)
	r.POST("/v1/control/sessions/:id/console", h.Console)
	r.GET("/v1/control/sessions/:id/console", h.ConsoleRead)
	r.DELETE("/v1/control/sessions/:id", h.Close)
	return r
}

func TestControlStatusDisabled(t *testing.T) {
	r := newControlTestServer(t, nil)
	w, body := doJSON(t, r, http.MethodGet, "/v1/control", "")
	if w.Code != http.StatusOK || body["enabled"] != false {
		t.Fatalf("status = %d %v, want 200 enabled=false", w.Code, body)
	}
	if w, _ := doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{"url":"https://example.com"}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("open on a disabled lane = %d, want 503", w.Code)
	}
}

func TestControlSessionLifecycle(t *testing.T) {
	f := &fakeControl{}
	svc := control.NewService(f, 8, 10)
	r := newControlTestServer(t, svc)

	w, body := doJSON(t, r, http.MethodGet, "/v1/control", "")
	if w.Code != http.StatusOK || body["enabled"] != true || body["extension_connected"] != true {
		t.Fatalf("status = %d %v, want 200 enabled+connected", w.Code, body)
	}

	w, body = doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{"url":"https://example.com/"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("open = %d %v", w.Code, body)
	}
	sess, _ := body["session"].(map[string]any)
	id, _ := sess["id"].(string)
	if id == "" || sess["origin"] != "https://example.com" || sess["io"] != "scripting" {
		t.Fatalf("bad session: %v", sess)
	}
	snap, _ := body["snapshot"].(map[string]any)
	if snap["ref_count"] != float64(1) {
		t.Fatalf("bad snapshot: %v", snap)
	}

	if w, body := doJSON(t, r, http.MethodGet, "/v1/control/sessions", ""); w.Code != http.StatusOK ||
		len(body["sessions"].([]any)) != 1 {
		t.Fatalf("list = %d %v", w.Code, body)
	}
	if w, _ := doJSON(t, r, http.MethodGet, "/v1/control/sessions/"+id, ""); w.Code != http.StatusOK {
		t.Fatalf("get = %d", w.Code)
	}
	if w, body := doJSON(t, r, http.MethodGet, "/v1/control/sessions/"+id+"/snapshot", ""); w.Code != http.StatusOK || body["snapshot"] == nil {
		t.Fatalf("snapshot = %d %v", w.Code, body)
	}

	w, body = doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/act", `{"action":"click","ref":"@1a0"}`)
	if w.Code != http.StatusOK || body["ok"] != true || body["action"] != "click" {
		t.Fatalf("act = %d %v", w.Code, body)
	}

	if w, _ := doJSON(t, r, http.MethodDelete, "/v1/control/sessions/"+id, `{"release":true}`); w.Code != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", w.Code)
	}
	if len(f.released) != 1 || !f.released[0] {
		t.Fatalf("release was not forwarded: %+v", f.released)
	}

	w, body = doJSON(t, r, http.MethodGet, "/v1/control/sessions/"+id, "")
	if w.Code != http.StatusNotFound || body["code"] != "session-not-found" {
		t.Fatalf("after delete = %d %v, want 404 session-not-found", w.Code, body)
	}
}

func TestControlConsentRequired(t *testing.T) {
	svc := control.NewService(&fakeControl{}, 8, 10)
	r := newControlTestServer(t, svc)
	w, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{"url":"https://blocked.test/x"}`)
	if w.Code != http.StatusPreconditionRequired || body["code"] != "consent-required" || body["origin"] != "https://blocked.test" {
		t.Fatalf("open blocked = %d %v, want 428 consent-required", w.Code, body)
	}
}

func TestControlActionRefused(t *testing.T) {
	f := &fakeControl{refused: true}
	svc := control.NewService(f, 8, 10)
	r := newControlTestServer(t, svc)
	_, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{"url":"https://example.com/"}`)
	id := body["session"].(map[string]any)["id"].(string)

	w, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/act", `{"action":"click","ref":"@1a0"}`)
	if w.Code != http.StatusBadRequest || body["code"] != "action-refused" || body["ok"] != false {
		t.Fatalf("refused act = %d %v, want 400 action-refused", w.Code, body)
	}
}

func TestControlActInvalidAction(t *testing.T) {
	svc := control.NewService(&fakeControl{}, 8, 10)
	r := newControlTestServer(t, svc)
	_, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{"url":"https://example.com/"}`)
	id := body["session"].(map[string]any)["id"].(string)

	w, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/act", `{"action":"eval","text":"1+1"}`)
	if w.Code != http.StatusBadRequest || body["code"] != "action-refused" {
		t.Fatalf("eval = %d %v, want 400 action-refused", w.Code, body)
	}
	if msg, _ := body["error"].(string); !strings.Contains(msg, "CONTROL_ALLOW_EVAL") {
		t.Fatalf("the refusal does not name the flag: %q", msg)
	}
}

func TestControlEvalWhenAllowed(t *testing.T) {
	f := &fakeControl{}
	svc := control.NewService(f, 8, 10, control.WithEvalAllowed(true))
	r := newControlTestServer(t, svc)
	_, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{"url":"https://example.com/"}`)
	id := body["session"].(map[string]any)["id"].(string)

	w, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/act", `{"action":"eval","text":"1+1"}`)
	if w.Code != http.StatusOK || body["ok"] != true || body["action"] != "eval" {
		t.Fatalf("eval with the flag on = %d %v, want 200 ok", w.Code, body)
	}
}

func TestControlOpenRejectsMissingURL(t *testing.T) {
	svc := control.NewService(&fakeControl{}, 8, 10)
	r := newControlTestServer(t, svc)
	w, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{}`)
	if w.Code != http.StatusBadRequest || body["code"] != "invalid-request" {
		t.Fatalf("empty url = %d %v, want 400 invalid-request", w.Code, body)
	}
}

func TestControlHandoff(t *testing.T) {
	f := &fakeControl{}
	svc := control.NewService(f, 8, 10)
	r := newControlTestServer(t, svc)
	_, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{"url":"https://example.com/"}`)
	id := body["session"].(map[string]any)["id"].(string)

	w, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/handoff", `{"message":"please log in"}`)
	if w.Code != http.StatusOK || body["resolved"] != true || body["cancelled"] != nil {
		t.Fatalf("handoff = %d %v, want 200 resolved", w.Code, body)
	}

	f.handoffCancelled = true
	w, body = doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/handoff", `{"message":"payment"}`)
	if w.Code != http.StatusOK || body["resolved"] != true || body["cancelled"] != true {
		t.Fatalf("cancelled handoff = %d %v, want 200 cancelled", w.Code, body)
	}

	if w, _ := doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/handoff", `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("empty message = %d, want 400", w.Code)
	}
	if w, _ := doJSON(t, r, http.MethodPost, "/v1/control/sessions/ctl_missing/handoff", `{"message":"x"}`); w.Code != http.StatusNotFound {
		t.Fatalf("missing session = %d, want 404", w.Code)
	}
}

func TestControlHandoffErrors(t *testing.T) {
	f := &fakeControl{}
	svc := control.NewService(f, 8, 10)
	r := newControlTestServer(t, svc)
	_, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{"url":"https://example.com/"}`)
	id := body["session"].(map[string]any)["id"].(string)

	f.handoffErr = context.DeadlineExceeded
	w, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/handoff", `{"message":"x"}`)
	if w.Code != http.StatusRequestTimeout || body["code"] != "handoff-timeout" {
		t.Fatalf("timeout = %d %v, want 408 handoff-timeout", w.Code, body)
	}
	f.handoffErr = control.ErrHandoffCancelled
	w, body = doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/handoff", `{"message":"x"}`)
	if w.Code != http.StatusConflict || body["code"] != "handoff-cancelled" {
		t.Fatalf("cancelled = %d %v, want 409 handoff-cancelled", w.Code, body)
	}
	f.handoffErr = control.ErrHandoffBusy
	w, body = doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/handoff", `{"message":"x"}`)
	if w.Code != http.StatusConflict || body["code"] != "handoff-busy" {
		t.Fatalf("busy = %d %v, want 409 handoff-busy", w.Code, body)
	}
}

func TestControlCDPPowerEndpoints(t *testing.T) {
	f := &fakeControl{}
	svc := control.NewService(f, 8, 10)
	r := newControlTestServer(t, svc)
	_, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions", `{"url":"https://example.com/"}`)
	id := body["session"].(map[string]any)["id"].(string)

	w, body := doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/network", `{"op":"start"}`)
	if w.Code != http.StatusOK || body["active"] != true || !f.network {
		t.Fatalf("network start = %d %v (controller %v)", w.Code, body, f.network)
	}
	w, body = doJSON(t, r, http.MethodGet, "/v1/control/sessions/"+id+"/network", "")
	if w.Code != http.StatusOK || len(body["responses"].([]any)) != 1 {
		t.Fatalf("network read = %d %v", w.Code, body)
	}
	w, body = doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/network", `{"op":"stop"}`)
	if w.Code != http.StatusOK || body["active"] != false || f.network {
		t.Fatalf("network stop = %d %v (controller %v)", w.Code, body, f.network)
	}

	w, body = doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/console", `{"op":"start"}`)
	if w.Code != http.StatusOK || body["active"] != true || !f.console {
		t.Fatalf("console start = %d %v (controller %v)", w.Code, body, f.console)
	}
	w, body = doJSON(t, r, http.MethodGet, "/v1/control/sessions/"+id+"/console", "")
	if w.Code != http.StatusOK || len(body["entries"].([]any)) != 1 {
		t.Fatalf("console read = %d %v", w.Code, body)
	}

	if w, _ := doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/screenshot", `{"full_page":true}`); w.Code != http.StatusOK {
		t.Fatalf("screenshot = %d, want 200", w.Code)
	}
	if w, _ := doJSON(t, r, http.MethodPost, "/v1/control/sessions/"+id+"/network", `{"op":"nope"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad op = %d, want 400", w.Code)
	}
}
