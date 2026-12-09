package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeAction struct {
	tabID  int
	action string
	params json.RawMessage
}

type fakeClose struct {
	tabID   int
	release bool
}

type fakeHandoff struct {
	tabID     int
	handoffID string
	message   string
	timeout   time.Duration
}

type fakeController struct {
	opened   []string
	actions  []fakeAction
	closed   []fakeClose
	handoffs []fakeHandoff

	openErr    error
	actionErr  error
	actionRaw  json.RawMessage
	handoffFn  func(ctx context.Context, tabID int, handoffID, message string, timeout time.Duration) (bool, error)
	statusSink func(tabID int, state, owner, message, handoffID string)
	allows     func(origin string) bool
	connected  bool
	nextTab    int
	network    bool
	console    bool
	sink       func(tabID int, method string, params json.RawMessage)
}

func (f *fakeController) OpenTab(_ context.Context, url string) (int, string, error) {
	if f.openErr != nil {
		return 0, "", f.openErr
	}
	f.nextTab++
	f.opened = append(f.opened, url)
	return f.nextTab, url, nil
}

func (f *fakeController) RunAction(_ context.Context, tabID int, action string, params json.RawMessage) (json.RawMessage, error) {
	f.actions = append(f.actions, fakeAction{tabID: tabID, action: action, params: params})
	if f.actionErr != nil {
		return nil, f.actionErr
	}
	if f.actionRaw != nil {
		return f.actionRaw, nil
	}
	switch action {
	case "snapshot":
		return json.RawMessage(`{"url":"https://example.com/page","title":"Example","outline":"- button \"Go\" ref=@1a0","refs":[{"ref":"@1a0","role":"button","name":"Go","tag":"button","visible":true}],"ref_count":1,"truncated":false}`), nil
	case "text":
		return json.RawMessage(`{"text":"hello"}`), nil
	default:
		return json.RawMessage(`{"url":"https://example.com/next","title":"Next"}`), nil
	}
}

func (f *fakeController) CloseTab(_ context.Context, tabID int, release bool) error {
	f.closed = append(f.closed, fakeClose{tabID: tabID, release: release})
	return nil
}

func (f *fakeController) AllowsOrigin(origin string) bool {
	if f.allows == nil {
		return true
	}
	return f.allows(origin)
}

func (f *fakeController) ExtensionConnected() bool { return f.connected }

func (f *fakeController) StartNetworkCapture(_ context.Context, _ int) error {
	f.network = true
	return nil
}
func (f *fakeController) StopNetworkCapture(_ context.Context, _ int) error {
	f.network = false
	return nil
}
func (f *fakeController) NetworkCapture(_ int) (json.RawMessage, error) {
	return json.RawMessage(`{"responses":[{"url":"https://example.com/api","method":"GET","status":200,"body":"ok"}]}`), nil
}

func (f *fakeController) StartConsoleCapture(_ context.Context, _ int) error {
	f.console = true
	return nil
}
func (f *fakeController) StopConsoleCapture(_ context.Context, _ int) error {
	f.console = false
	return nil
}
func (f *fakeController) ConsoleCapture(_ int) (json.RawMessage, error) {
	return json.RawMessage(`{"entries":[{"level":"log","text":"hello","ts":7}]}`), nil
}

func (f *fakeController) SubscribeControlEvents(sink func(tabID int, method string, params json.RawMessage)) {
	f.sink = sink
}

func (f *fakeController) Handoff(ctx context.Context, tabID int, handoffID, message string, timeout time.Duration) (bool, error) {
	f.handoffs = append(f.handoffs, fakeHandoff{tabID, handoffID, message, timeout})
	if f.handoffFn != nil {
		return f.handoffFn(ctx, tabID, handoffID, message, timeout)
	}
	return false, nil
}

func (f *fakeController) SubscribePageStatus(sink func(tabID int, state, owner, message, handoffID string)) {
	f.statusSink = sink
}

// refused implements the structural RefusedError the bridge returns when the
// page refuses an action.
type refused struct{ reason string }

func (r *refused) Error() string       { return r.reason }
func (r *refused) ActionRefused() bool { return true }

func newTestService(ctrl Controller, opts ...Option) *Service {
	base := []Option{WithIDFunc(func() string { return "ctl_test" })}
	return NewService(ctrl, 8, 10, append(base, opts...)...)
}

func TestServiceOpenSnapshotsAndRecords(t *testing.T) {
	f := &fakeController{connected: true}
	s := newTestService(f)
	sess, snap, err := s.Open(context.Background(), "https://example.com/start", false)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if sess.ID != "ctl_test" || sess.TabID != 1 || sess.Origin != "https://example.com" || sess.IO != IOScripting {
		t.Fatalf("bad session: %+v", sess)
	}
	if snap.RefCount != 1 || len(snap.Refs) != 1 || snap.Refs[0].Ref != "@1a0" {
		t.Fatalf("bad snapshot: %+v", snap)
	}
	// The first snapshot is where the tab actually landed, not the requested URL.
	if sess.URL != "https://example.com/page" || sess.Title != "Example" {
		t.Fatalf("session not updated from snapshot: %+v", sess)
	}
	if st := s.Status(); !st.Enabled || !st.ExtensionConnected || len(st.Sessions) != 1 {
		t.Fatalf("bad status: %+v", st)
	}
}

func TestServiceOpenConsentGate(t *testing.T) {
	f := &fakeController{allows: func(origin string) bool { return origin == "https://allowed.test" }}
	s := newTestService(f)
	_, _, err := s.Open(context.Background(), "https://blocked.test/x", false)
	var consent *ConsentRequiredError
	if !errors.As(err, &consent) || consent.Origin != "https://blocked.test" {
		t.Fatalf("want ConsentRequiredError for the origin, got %v", err)
	}
	if len(f.opened) != 0 {
		t.Fatal("a tab was opened before consent")
	}
}

func TestServiceOpenRejectsBadURL(t *testing.T) {
	s := newTestService(&fakeController{})
	for _, raw := range []string{"", "not a url", "ftp://example.com/x", "file:///etc/passwd"} {
		_, _, err := s.Open(context.Background(), raw, false)
		var invalid *InvalidRequestError
		if !errors.As(err, &invalid) {
			t.Fatalf("Open(%q) = %v, want InvalidRequestError", raw, err)
		}
	}
}

func TestServiceOpenLimitClosesTab(t *testing.T) {
	f := &fakeController{}
	n := 0
	s := NewService(f, 1, 10, WithIDFunc(func() string { n++; return fmt.Sprintf("ctl_%d", n) }))
	if _, _, err := s.Open(context.Background(), "https://example.com/one", false); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Open(context.Background(), "https://example.com/two", false)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("want ErrLimit, got %v", err)
	}
	if len(f.closed) != 1 || f.closed[0].tabID != 2 {
		t.Fatalf("the refused tab was not closed: %+v", f.closed)
	}
}

func TestServiceActVocabularyAndRefs(t *testing.T) {
	s := newTestService(&fakeController{})
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	var ae *ActionError
	if _, err := s.Act(context.Background(), "ctl_test", Action{Action: "eval"}); !errors.As(err, &ae) {
		t.Fatalf("unknown action = %v, want ActionError", err)
	}
	if _, err := s.Act(context.Background(), "ctl_test", Action{Action: "click"}); !errors.As(err, &ae) {
		t.Fatalf("click without a target = %v, want ActionError", err)
	}
	if _, err := s.Act(context.Background(), "ctl_missing", Action{Action: "text"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing session = %v, want ErrNotFound", err)
	}
}

func TestServiceActRefusalIsActionError(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	f.actionErr = &refused{reason: "ref @1a0 expired, take a new snapshot"}
	_, err := s.Act(context.Background(), "ctl_test", Action{Action: "click", Ref: "@1a0"})
	var ae *ActionError
	if !errors.As(err, &ae) || ae.Action != "click" {
		t.Fatalf("want ActionError, got %v", err)
	}
}

func TestServiceActTransportErrorPassesThrough(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	f.actionErr = ErrOffline
	if _, err := s.Act(context.Background(), "ctl_test", Action{Action: "text"}); !errors.Is(err, ErrOffline) {
		t.Fatalf("want ErrOffline, got %v", err)
	}
}

func TestServiceActUpdatesLocation(t *testing.T) {
	s := newTestService(&fakeController{})
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(context.Background(), "ctl_test", Action{Action: "click", Selector: "#next"}); err != nil {
		t.Fatal(err)
	}
	sess, _ := s.Get("ctl_test")
	if sess.URL != "https://example.com/next" || sess.Title != "Next" {
		t.Fatalf("session did not follow the action: %+v", sess)
	}
}

func TestServiceCloseAndRelease(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", true); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(context.Background(), "ctl_test", false); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// keep_open on the session wins even when DELETE did not ask to release.
	if len(f.closed) != 1 || !f.closed[0].release {
		t.Fatalf("keep_open was not honoured: %+v", f.closed)
	}
	if err := s.Close(context.Background(), "ctl_test", false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Close = %v, want ErrNotFound", err)
	}
}

func TestServiceCloseIdle(t *testing.T) {
	f := &fakeController{}
	now := time.Now()
	s := NewService(f, 8, 1,
		WithIDFunc(func() string { return "ctl_test" }),
		WithClock(func() time.Time { return now }))
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	s.CloseIdle(context.Background())
	if len(f.closed) != 0 {
		t.Fatal("a fresh session was closed")
	}
	now = now.Add(2 * time.Minute)
	s.CloseIdle(context.Background())
	if len(f.closed) != 1 {
		t.Fatalf("idle session not closed: %+v", f.closed)
	}
	if got := s.List(); len(got) != 0 {
		t.Fatalf("idle session still listed: %+v", got)
	}
}

func TestServiceOpenControllerFailureLeaksNoSession(t *testing.T) {
	s := newTestService(&fakeController{openErr: fmt.Errorf("bridge: no browser")})
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err == nil {
		t.Fatal("Open succeeded despite the controller error")
	}
	if got := s.List(); len(got) != 0 {
		t.Fatalf("session left behind: %+v", got)
	}
}

func TestServiceActCaptureActions(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	raw, err := s.Act(context.Background(), "ctl_test", Action{Action: "network.start"})
	if err != nil || !f.network || string(raw) != `{"active":true}` {
		t.Fatalf("network.start = %s %v (controller %v)", raw, err, f.network)
	}
	raw, err = s.Act(context.Background(), "ctl_test", Action{Action: "console.start"})
	if err != nil || !f.console || string(raw) != `{"active":true}` {
		t.Fatalf("console.start = %s %v (controller %v)", raw, err, f.console)
	}
}

func TestServiceCaptureNetworkAndConsoleReads(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	active, err := s.CaptureNetwork(context.Background(), "ctl_test", true)
	if err != nil || !active || !f.network {
		t.Fatalf("CaptureNetwork(start) = %v %v (%v)", active, err, f.network)
	}
	raw, err := s.Network("ctl_test")
	if err != nil || !strings.Contains(string(raw), `"status":200`) {
		t.Fatalf("Network = %s %v", raw, err)
	}
	active, err = s.CaptureNetwork(context.Background(), "ctl_test", false)
	if err != nil || active || f.network {
		t.Fatalf("CaptureNetwork(stop) = %v %v (%v)", active, err, f.network)
	}
	if _, err := s.CaptureConsole(context.Background(), "ctl_test", true); err != nil || !f.console {
		t.Fatalf("CaptureConsole(start) = %v (%v)", err, f.console)
	}
	raw, err = s.Console("ctl_test")
	if err != nil || !strings.Contains(string(raw), `"text":"hello"`) {
		t.Fatalf("Console = %s %v", raw, err)
	}
	if _, err := s.Network("ctl_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Network(missing) = %v, want ErrNotFound", err)
	}
}

func TestServiceDialogEventMarksWaiting(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	if f.sink == nil {
		t.Fatal("the service did not subscribe to control events")
	}
	f.sink(1, "Page.javascriptDialogOpening", nil)
	if sess, _ := s.Get("ctl_test"); sess.State != StateWaiting {
		t.Fatalf("state after dialog opening = %q, want waiting", sess.State)
	}
	f.sink(1, "Page.javascriptDialogClosed", nil)
	if sess, _ := s.Get("ctl_test"); sess.State != StateIdle {
		t.Fatalf("state after dialog closed = %q, want idle", sess.State)
	}
}

func TestServiceUploadValidation(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	var ae *ActionError
	cases := []Action{
		{Action: "upload", Selector: "#file"},
		{Action: "upload", Selector: "#file", Files: []string{"relative.txt"}},
		{Action: "upload", Selector: "#file", Files: []string{"/does/not/exist.txt"}},
	}
	for _, a := range cases {
		if _, err := s.Act(context.Background(), "ctl_test", a); !errors.As(err, &ae) {
			t.Fatalf("Act(%+v) = %v, want ActionError", a, err)
		}
	}
	path := filepath.Join(t.TempDir(), "fixture.txt")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(context.Background(), "ctl_test", Action{Action: "upload", Selector: "#file", Files: []string{path}}); err != nil {
		t.Fatalf("upload with a readable file: %v", err)
	}
	if last := f.actions[len(f.actions)-1]; last.action != "upload" {
		t.Fatalf("upload was not forwarded: %+v", last)
	}
}

func TestServiceActForwardsEmulationAndDialog(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(context.Background(), "ctl_test", Action{
		Action: "emulate", Width: 800, Height: 600, ColorScheme: "dark", DeviceScaleFactor: 2,
	}); err != nil {
		t.Fatal(err)
	}
	var emu Action
	if err := json.Unmarshal(f.actions[len(f.actions)-1].params, &emu); err != nil {
		t.Fatal(err)
	}
	if emu.Width != 800 || emu.Height != 600 || emu.ColorScheme != "dark" || emu.DeviceScaleFactor != 2 {
		t.Fatalf("emulation params lost: %+v", emu)
	}
	no := false
	if _, err := s.Act(context.Background(), "ctl_test", Action{Action: "dialog", Accept: &no}); err != nil {
		t.Fatal(err)
	}
	var dlg Action
	if err := json.Unmarshal(f.actions[len(f.actions)-1].params, &dlg); err != nil {
		t.Fatal(err)
	}
	if dlg.Accept == nil || *dlg.Accept {
		t.Fatalf("explicit accept=false was lost: %+v", dlg)
	}
}

func TestServiceActRecordsOriginDrift(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	f.actionRaw = json.RawMessage(`{"url":"https://other.test/x","title":"Other","origin":"https://other.test"}`)
	if _, err := s.Act(context.Background(), "ctl_test", Action{Action: "click", Selector: "#x"}); err != nil {
		t.Fatal(err)
	}
	sess, _ := s.Get("ctl_test")
	if sess.Origin != "https://other.test" || sess.URL != "https://other.test/x" {
		t.Fatalf("origin drift was not recorded: %+v", sess)
	}
}

// waitForState polls the registry instead of sleeping a fixed time: the
// handoff goroutine has to reach its blocking call before the test looks.
func waitForState(t *testing.T, s *Service, id string, want State) Session {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		sess, _ := s.Get(id)
		if sess.State == want {
			return sess
		}
		if time.Now().After(deadline) {
			t.Fatalf("session %s never reached %s (last %+v)", id, want, sess)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type handoffOut struct {
	res HandoffResult
	err error
}

func TestServiceHandoffWaitsAndResolves(t *testing.T) {
	release := make(chan struct{})
	f := &fakeController{}
	f.handoffFn = func(ctx context.Context, _ int, _, _ string, _ time.Duration) (bool, error) {
		select {
		case <-release:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	now := time.Now()
	s := NewService(f, 8, 10,
		WithIDFunc(func() string { return "ctl_test" }),
		WithClock(func() time.Time { return now }))
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	done := make(chan handoffOut, 1)
	go func() {
		res, err := s.Handoff(context.Background(), "ctl_test", "please sign in", 5*time.Second)
		done <- handoffOut{res, err}
	}()

	sess := waitForState(t, s, "ctl_test", StateWaiting)
	if sess.PendingHandoff == "" {
		t.Fatal("waiting session has no pending handoff id")
	}
	// The idle reaper skips a waiting session even past the window.
	now = now.Add(time.Hour)
	s.CloseIdle(context.Background())
	if len(f.closed) != 0 {
		t.Fatalf("a waiting session was idle-closed: %+v", f.closed)
	}

	close(release)
	out := <-done
	if out.err != nil || !out.res.Resolved || out.res.Cancelled {
		t.Fatalf("Handoff = %+v", out)
	}
	sess, _ = s.Get("ctl_test")
	if sess.State != StateIdle || sess.PendingHandoff != "" {
		t.Fatalf("session did not return to idle: %+v", sess)
	}
	if len(f.handoffs) != 1 || f.handoffs[0].message != "please sign in" || f.handoffs[0].timeout != 5*time.Second {
		t.Fatalf("handoff was not forwarded: %+v", f.handoffs)
	}
}

func TestServiceHandoffBusy(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	f := &fakeController{}
	f.handoffFn = func(ctx context.Context, _ int, _, _ string, _ time.Duration) (bool, error) {
		close(started)
		select {
		case <-release:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	first := make(chan handoffOut, 1)
	go func() {
		res, err := s.Handoff(context.Background(), "ctl_test", "first", 5*time.Second)
		first <- handoffOut{res, err}
	}()
	<-started
	if _, err := s.Handoff(context.Background(), "ctl_test", "second", 5*time.Second); !errors.Is(err, ErrHandoffBusy) {
		t.Fatalf("second handoff = %v, want ErrHandoffBusy", err)
	}
	close(release)
	if out := <-first; out.err != nil {
		t.Fatalf("first handoff: %v", out.err)
	}
}

func TestServiceHandoffTimeout(t *testing.T) {
	f := &fakeController{}
	f.handoffFn = func(ctx context.Context, _ int, _, _ string, _ time.Duration) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	_, err := s.Handoff(context.Background(), "ctl_test", "captcha", 30*time.Millisecond)
	if !errors.Is(err, ErrHandoffTimeout) {
		t.Fatalf("Handoff = %v, want ErrHandoffTimeout", err)
	}
	sess, _ := s.Get("ctl_test")
	if sess.State != StateIdle || sess.PendingHandoff != "" {
		t.Fatalf("timeout left the session waiting: %+v", sess)
	}
}

func TestServiceHandoffCancelledByClose(t *testing.T) {
	started := make(chan struct{})
	f := &fakeController{}
	f.handoffFn = func(ctx context.Context, _ int, _, _ string, _ time.Duration) (bool, error) {
		close(started)
		<-ctx.Done()
		return false, ctx.Err()
	}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	done := make(chan handoffOut, 1)
	go func() {
		res, err := s.Handoff(context.Background(), "ctl_test", "payment", 5*time.Second)
		done <- handoffOut{res, err}
	}()
	<-started
	if err := s.Close(context.Background(), "ctl_test", false); err != nil {
		t.Fatalf("Close: %v", err)
	}
	out := <-done
	if !errors.Is(out.err, ErrHandoffCancelled) {
		t.Fatalf("Handoff after close = %v, want ErrHandoffCancelled", out.err)
	}
}

func TestServicePageStatusMirror(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	if f.statusSink == nil {
		t.Fatal("the service did not subscribe to page.status")
	}
	f.statusSink(1, "waiting", "session", "", "")
	if sess, _ := s.Get("ctl_test"); sess.State != StateWaiting {
		t.Fatalf("page.status waiting = %q", sess.State)
	}
	f.statusSink(1, "attached", "session", "", "")
	if sess, _ := s.Get("ctl_test"); sess.State != StateIdle {
		t.Fatalf("page.status attached = %q", sess.State)
	}
	// While a handoff is pending, the mirror cannot clear the waiting state.
	s.reg.BeginHandoff("ctl_test", "hof_x")
	f.statusSink(1, "attached", "session", "", "")
	if sess, _ := s.Get("ctl_test"); sess.State != StateWaiting {
		t.Fatalf("mirror overrode a pending handoff: %q", sess.State)
	}
	s.reg.EndHandoff("ctl_test")
}

func TestServiceEvalIsOptIn(t *testing.T) {
	f := &fakeController{}
	s := newTestService(f)
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	var ae *ActionError
	_, err := s.Act(context.Background(), "ctl_test", Action{Action: "eval", Text: "1+1"})
	if !errors.As(err, &ae) || !strings.Contains(ae.Reason, "CONTROL_ALLOW_EVAL") {
		t.Fatalf("eval while disabled = %v, want an ActionError naming CONTROL_ALLOW_EVAL", err)
	}
	for _, a := range f.actions {
		if a.action == "eval" {
			t.Fatalf("eval reached the browser while disabled: %+v", a)
		}
	}
}

func TestServiceEvalAllowedCarriesOrigin(t *testing.T) {
	f := &fakeController{actionRaw: json.RawMessage(`{"value":"2","truncated":false}`)}
	s := newTestService(f, WithEvalAllowed(true))
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	raw, err := s.Act(context.Background(), "ctl_test", Action{Action: "eval", Text: "1+1"})
	if err != nil || string(raw) != `{"value":"2","truncated":false}` {
		t.Fatalf("eval = %s %v", raw, err)
	}
	var sent Action
	if err := json.Unmarshal(f.actions[len(f.actions)-1].params, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Action != "eval" || sent.Text != "1+1" || sent.Origin != "https://example.com" {
		t.Fatalf("eval params lost: %+v", sent)
	}
}

func TestServiceEvalNeedsExpression(t *testing.T) {
	s := newTestService(&fakeController{}, WithEvalAllowed(true))
	if _, _, err := s.Open(context.Background(), "https://example.com/", false); err != nil {
		t.Fatal(err)
	}
	var ae *ActionError
	if _, err := s.Act(context.Background(), "ctl_test", Action{Action: "eval", Text: "  "}); !errors.As(err, &ae) {
		t.Fatalf("empty eval = %v, want ActionError", err)
	}
}

// namedController is a controller that can label the tab it opens, like the
// bridge does: the service must hand it the same id the agent later sees.
type namedController struct {
	*fakeController
	named []string
}

func (n *namedController) OpenTabFor(ctx context.Context, url, sessionID string) (int, string, error) {
	n.named = append(n.named, sessionID)
	return n.fakeController.OpenTab(ctx, url)
}

func TestServiceOpenLabelsTabWithSessionID(t *testing.T) {
	n := &namedController{fakeController: &fakeController{}}
	s := newTestService(n)
	sess, _, err := s.Open(context.Background(), "https://example.com/", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(n.named) != 1 || n.named[0] != sess.ID {
		t.Fatalf("OpenTabFor got %v, want the session id %q", n.named, sess.ID)
	}
}
