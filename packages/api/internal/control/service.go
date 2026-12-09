package control

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Service is the control plane above the registry and the browser seam.
type Service struct {
	ctrl  Controller
	reg   *Registry
	log   *slog.Logger
	newID func() string
	now   func() time.Time
	// handoffTimeout is the default wait for the human (CONTROL_HANDOFF_TIMEOUT).
	handoffTimeout time.Duration
	// allowEval is CONTROL_ALLOW_EVAL: eval is the one action that can bypass
	// every other guard, so it is off unless the operator says otherwise.
	allowEval bool
	// handoffs holds the cancel of each session's pending handoff, so a
	// DELETE can wake the blocked HTTP call instead of leaving it to time out.
	handoffMu sync.Mutex
	handoffs  map[string]context.CancelFunc
}

// Option configures a Service at construction time.
type Option func(*Service)

// WithLogger sets where idle-close and close failures are reported.
func WithLogger(log *slog.Logger) Option {
	return func(s *Service) {
		if log != nil {
			s.log = log
		}
	}
}

// WithIDFunc overrides session id generation (tests).
func WithIDFunc(gen func() string) Option {
	return func(s *Service) {
		if gen != nil {
			s.newID = gen
		}
	}
}

// WithClock overrides the clock (tests).
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithHandoffTimeout sets the default wait for a human, used when a request
// does not name its own timeout_ms.
func WithHandoffTimeout(d time.Duration) Option {
	return func(s *Service) {
		if d > 0 {
			s.handoffTimeout = d
		}
	}
}

// WithEvalAllowed enables the eval action (CONTROL_ALLOW_EVAL). The zero value
// is off: a caller has to opt in explicitly.
func WithEvalAllowed(allow bool) Option {
	return func(s *Service) { s.allowEval = allow }
}

// NewService builds the control plane over a browser seam. maxSessions and
// idle come from CONTROL_MAX_SESSIONS / CONTROL_IDLE_MINUTES.
func NewService(ctrl Controller, maxSessions, idleMinutes int, opts ...Option) *Service {
	s := &Service{
		ctrl:           ctrl,
		reg:            NewRegistry(maxSessions, time.Duration(idleMinutes)*time.Minute),
		log:            slog.Default(),
		newID:          newSessionID,
		now:            time.Now,
		handoffTimeout: 5 * time.Minute,
		handoffs:       map[string]context.CancelFunc{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	// One clock for the service and the registry it owns, so a test that pins
	// time pins both idle expiry and the session timestamps.
	s.reg.now = s.now
	if sub, ok := ctrl.(EventSubscriber); ok {
		sub.SubscribeControlEvents(s.onControlEvent)
	}
	if rep, ok := ctrl.(StatusReporter); ok {
		rep.SubscribePageStatus(s.onPageStatus)
	}
	return s
}

// onControlEvent turns an open dialog into the waiting state: the tab is
// blocked until an agent answers it, and a waiting session never idles out.
func (s *Service) onControlEvent(tabID int, method string, _ json.RawMessage) {
	sess, ok := s.reg.ByTab(tabID)
	if !ok {
		return
	}
	switch method {
	case "Page.javascriptDialogOpening":
		s.reg.SetState(sess.ID, StateWaiting)
	case "Page.javascriptDialogClosed":
		s.reg.SetState(sess.ID, StateIdle)
	}
}

// onPageStatus applies the extension's in-page mirror. The registry ignores it
// while a handoff or a running action owns the state.
func (s *Service) onPageStatus(tabID int, state, _, _, _ string) {
	sess, ok := s.reg.ByTab(tabID)
	if !ok {
		return
	}
	s.reg.SetPageStatus(sess.ID, state)
}

// Handoff shows the card in a session's tab and blocks until the human
// continues, takes the tab back, the timeout expires or the session closes.
// One handoff per session: a second call is refused while the first is pending.
func (s *Service) Handoff(ctx context.Context, id, message string, timeout time.Duration) (HandoffResult, error) {
	if strings.TrimSpace(message) == "" {
		return HandoffResult{}, &InvalidRequestError{Reason: "message is required"}
	}
	if timeout <= 0 {
		timeout = s.handoffTimeout
	}
	sess, ok := s.reg.Get(id)
	if !ok {
		return HandoffResult{}, ErrNotFound
	}
	hc, ok := s.ctrl.(HandoffController)
	if !ok {
		return HandoffResult{}, errors.New("control: the connected browser cannot show a handoff")
	}
	handoffID := newHandoffID()
	if err := s.reg.BeginHandoff(id, handoffID); err != nil {
		return HandoffResult{}, err
	}
	defer s.reg.EndHandoff(id)

	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Register under the same lock Close uses, and re-check the session: a
	// close between BeginHandoff and here must not leave the call waiting on
	// a tab nobody owns.
	s.handoffMu.Lock()
	if _, ok := s.reg.Get(id); !ok {
		s.handoffMu.Unlock()
		return HandoffResult{}, ErrHandoffCancelled
	}
	s.handoffs[id] = cancel
	s.handoffMu.Unlock()
	defer func() {
		s.handoffMu.Lock()
		delete(s.handoffs, id)
		s.handoffMu.Unlock()
	}()

	cancelled, err := hc.Handoff(hctx, sess.TabID, handoffID, message, timeout)
	if err != nil {
		if _, ok := s.reg.Get(id); !ok {
			return HandoffResult{}, ErrHandoffCancelled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return HandoffResult{}, ErrHandoffTimeout
		}
		return HandoffResult{}, err
	}
	if _, ok := s.reg.Get(id); !ok {
		return HandoffResult{}, ErrHandoffCancelled
	}
	return HandoffResult{Resolved: true, Cancelled: cancelled}, nil
}

// Limits reports the configured budget.
func (s *Service) Limits() Limits {
	return Limits{
		MaxSessions:    s.reg.max,
		IdleMinutes:    int(s.reg.idle / time.Minute),
		HandoffSeconds: int(s.handoffTimeout / time.Second),
	}
}

// Status reports whether the lane is usable and what is open.
func (s *Service) Status() Status {
	st := Status{Enabled: true, Sessions: s.reg.List(), Limits: s.Limits()}
	if c, ok := s.ctrl.(Connector); ok {
		st.ExtensionConnected = c.ExtensionConnected()
	}
	if st.Sessions == nil {
		st.Sessions = []Session{}
	}
	return st
}

// Open creates a tab, registers a session and takes the first snapshot. It is
// one operation: a session whose tab could not be read is closed again.
func (s *Service) Open(ctx context.Context, rawURL string, keepOpen bool) (Session, Snapshot, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return Session{}, Snapshot{}, &InvalidRequestError{Reason: "url must be an absolute http(s) URL"}
	}
	origin := u.Scheme + "://" + u.Host
	if gate, ok := s.ctrl.(OriginGate); ok && !gate.AllowsOrigin(origin) {
		return Session{}, Snapshot{}, &ConsentRequiredError{Origin: origin}
	}

	// The id exists before the tab so a controller that can label it (the
	// extension's per-session group) gets the same id the agent later sees.
	id := s.newID()
	var tabID int
	var tabURL string
	if opener, ok := s.ctrl.(SessionOpener); ok {
		tabID, tabURL, err = opener.OpenTabFor(ctx, rawURL, id)
	} else {
		tabID, tabURL, err = s.ctrl.OpenTab(ctx, rawURL)
	}
	if err != nil {
		return Session{}, Snapshot{}, err
	}
	now := s.now()
	sess := Session{
		ID: id, TabID: tabID, URL: tabURL, Origin: origin,
		State: StateIdle, IO: IOScripting,
		CreatedAt: now, LastUsedAt: now, KeepOpen: keepOpen,
	}
	if err := s.reg.Add(sess); err != nil {
		// The registry refused (full table): do not leak the tab it opened.
		_ = s.ctrl.CloseTab(context.Background(), tabID, keepOpen)
		return Session{}, Snapshot{}, err
	}
	snap, err := s.Snapshot(ctx, sess.ID)
	if err != nil {
		_, _ = s.reg.Remove(sess.ID)
		_ = s.ctrl.CloseTab(context.Background(), tabID, keepOpen)
		return Session{}, Snapshot{}, err
	}
	cur, _ := s.reg.Get(sess.ID)
	return cur, snap, nil
}

// Get returns one session.
func (s *Service) Get(id string) (Session, error) {
	sess, ok := s.reg.Get(id)
	if !ok {
		return Session{}, ErrNotFound
	}
	return sess, nil
}

// List returns every open session.
func (s *Service) List() []Session {
	out := s.reg.List()
	if out == nil {
		return []Session{}
	}
	return out
}

// Snapshot takes a fresh outline with refs and records where the tab landed.
func (s *Service) Snapshot(ctx context.Context, id string) (Snapshot, error) {
	sess, ok := s.reg.Get(id)
	if !ok {
		return Snapshot{}, ErrNotFound
	}
	s.reg.SetState(id, StateRunning)
	defer s.reg.SetState(id, StateIdle)

	raw, err := s.ctrl.RunAction(ctx, sess.TabID, "snapshot", nil)
	if err != nil {
		return Snapshot{}, err
	}
	var snap Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return Snapshot{}, fmt.Errorf("control: snapshot reply: %w", err)
	}
	if snap.Refs == nil {
		snap.Refs = []Ref{}
	}
	s.reg.Update(id, snap.URL, snap.Title)
	s.reg.Touch(id)
	return snap, nil
}

// Act runs one named action and returns its raw result (the handler decides
// its shape: {text}, a Snapshot, or {url,title}).
func (s *Service) Act(ctx context.Context, id string, a Action) (json.RawMessage, error) {
	if a.Action == "eval" {
		// The one documented exception to the closed vocabulary, and only when
		// the operator turned it on: it can bypass every other guard.
		if !s.allowEval {
			return nil, &ActionError{Action: a.Action, Reason: "eval is disabled on this API; set CONTROL_ALLOW_EVAL=true to enable it"}
		}
		if strings.TrimSpace(a.Text) == "" {
			return nil, &ActionError{Action: a.Action, Reason: "needs a JavaScript expression in text"}
		}
	} else if !actionNames[a.Action] {
		return nil, &ActionError{Action: a.Action, Reason: "unknown action (snapshot, click, fill, type, press, scroll, wait, text, screenshot, network.start, network.stop, console.start, console.stop, dialog, upload, emulate)"}
	}
	switch a.Action {
	case "click", "fill", "type":
		if a.Ref == "" && a.Selector == "" {
			return nil, &ActionError{Action: a.Action, Reason: "needs a ref or selector"}
		}
	case "upload":
		if a.Ref == "" && a.Selector == "" {
			return nil, &ActionError{Action: a.Action, Reason: "needs a ref or selector"}
		}
		if err := checkUploadFiles(a.Files); err != nil {
			return nil, &ActionError{Action: a.Action, Reason: err.Error()}
		}
	}
	sess, ok := s.reg.Get(id)
	if !ok {
		return nil, ErrNotFound
	}
	// Capture on/off is server state, not page work: the bridge owns the
	// buffers and subscribes through CDP itself.
	switch a.Action {
	case "network.start", "network.stop":
		active, err := s.CaptureNetwork(ctx, id, a.Action == "network.start")
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"active": active})
	case "console.start", "console.stop":
		active, err := s.CaptureConsole(ctx, id, a.Action == "console.start")
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"active": active})
	}
	s.reg.SetState(id, StateRunning)
	defer s.reg.SetState(id, StateIdle)

	// The audit line needs the origin, and the extension never reads it.
	a.Origin = sess.Origin
	params, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	raw, err := s.ctrl.RunAction(ctx, sess.TabID, a.Action, params)
	if err != nil {
		var refused RefusedError
		if errors.As(err, &refused) && refused.ActionRefused() {
			return nil, &ActionError{Action: a.Action, Reason: err.Error()}
		}
		return nil, err
	}
	s.reg.Touch(id)
	// Every result may carry where the page is now; an origin that changed
	// mid-session is recorded here, not refused.
	var loc struct {
		URL    string `json:"url"`
		Title  string `json:"title"`
		Origin string `json:"origin"`
	}
	if json.Unmarshal(raw, &loc) == nil {
		if loc.URL != "" {
			s.reg.Update(id, loc.URL, loc.Title)
		}
		s.reg.UpdateOrigin(id, loc.Origin)
	}
	return raw, nil
}

// checkUploadFiles refuses paths the browser process could not open. The API
// runs on the same machine (loopback only), so its own view of the file is the
// honest pre-flight check.
func checkUploadFiles(files []string) error {
	if len(files) == 0 {
		return errors.New("needs at least one file path")
	}
	for _, f := range files {
		if !filepath.IsAbs(f) {
			return fmt.Errorf("file %q must be an absolute path", f)
		}
		if info, err := os.Stat(f); err != nil {
			return fmt.Errorf("file %q is not readable: %w", f, err)
		} else if info.IsDir() {
			return fmt.Errorf("file %q is a directory", f)
		}
	}
	return nil
}

// CaptureNetwork starts or stops network capture for a session. The buffers
// live in the browser seam and are freed when the session closes.
func (s *Service) CaptureNetwork(ctx context.Context, id string, start bool) (bool, error) {
	sess, ok := s.reg.Get(id)
	if !ok {
		return false, ErrNotFound
	}
	capturer, ok := s.ctrl.(NetworkCapturer)
	if !ok {
		return false, fmt.Errorf("control: the connected browser cannot capture network traffic")
	}
	if start {
		if err := capturer.StartNetworkCapture(ctx, sess.TabID); err != nil {
			return false, err
		}
	} else if err := capturer.StopNetworkCapture(ctx, sess.TabID); err != nil {
		return false, err
	}
	s.reg.Touch(id)
	return start, nil
}

// Network returns the buffered responses as the browser seam shaped them.
func (s *Service) Network(id string) (json.RawMessage, error) {
	sess, ok := s.reg.Get(id)
	if !ok {
		return nil, ErrNotFound
	}
	capturer, ok := s.ctrl.(NetworkCapturer)
	if !ok {
		return nil, fmt.Errorf("control: the connected browser cannot capture network traffic")
	}
	return capturer.NetworkCapture(sess.TabID)
}

// CaptureConsole starts or stops console capture for a session.
func (s *Service) CaptureConsole(ctx context.Context, id string, start bool) (bool, error) {
	sess, ok := s.reg.Get(id)
	if !ok {
		return false, ErrNotFound
	}
	capturer, ok := s.ctrl.(ConsoleCapturer)
	if !ok {
		return false, fmt.Errorf("control: the connected browser cannot capture console output")
	}
	if start {
		if err := capturer.StartConsoleCapture(ctx, sess.TabID); err != nil {
			return false, err
		}
	} else if err := capturer.StopConsoleCapture(ctx, sess.TabID); err != nil {
		return false, err
	}
	s.reg.Touch(id)
	return start, nil
}

// Console returns the buffered console entries as the browser seam shaped them.
func (s *Service) Console(id string) (json.RawMessage, error) {
	sess, ok := s.reg.Get(id)
	if !ok {
		return nil, ErrNotFound
	}
	capturer, ok := s.ctrl.(ConsoleCapturer)
	if !ok {
		return nil, fmt.Errorf("control: the connected browser cannot capture console output")
	}
	return capturer.ConsoleCapture(sess.TabID)
}

// Close ends a session and closes (or releases) its tab. A pending handoff is
// woken first, so the blocked HTTP call answers 409 instead of waiting out its
// timeout. The session is removed even when the tab close fails, so a dead
// browser cannot pin it.
func (s *Service) Close(ctx context.Context, id string, release bool) error {
	s.handoffMu.Lock()
	cancel := s.handoffs[id]
	sess, ok := s.reg.Remove(id)
	if cancel != nil {
		cancel()
	}
	s.handoffMu.Unlock()
	if !ok {
		return ErrNotFound
	}
	if err := s.ctrl.CloseTab(ctx, sess.TabID, release || sess.KeepOpen); err != nil {
		return err
	}
	return nil
}

// CloseIdle ends every session past the idle window. Waiting sessions are
// skipped by the registry: they are blocked on a human, not abandoned.
func (s *Service) CloseIdle(ctx context.Context) {
	for _, sess := range s.reg.Expired() {
		if _, ok := s.reg.Remove(sess.ID); !ok {
			continue
		}
		if err := s.ctrl.CloseTab(ctx, sess.TabID, sess.KeepOpen); err != nil {
			s.log.Warn("control: idle close failed", "session", sess.ID, "tab", sess.TabID, "error", err)
		}
	}
}

// Start runs the idle reaper until ctx is done.
func (s *Service) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.CloseIdle(ctx)
			}
		}
	}()
}

// newSessionID is ctl_ plus 16 hex chars: short enough to paste, random enough
// that guessing one is not a way into the lane.
func newSessionID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("ctl_%016x", time.Now().UnixNano())
	}
	return "ctl_" + hex.EncodeToString(b)
}

// newHandoffID is the id the card and the server use to recognise one handoff.
func newHandoffID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("hof_%016x", time.Now().UnixNano())
	}
	return "hof_" + hex.EncodeToString(b)
}
