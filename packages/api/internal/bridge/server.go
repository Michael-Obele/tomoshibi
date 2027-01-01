package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	// bogdanfinn/websocket (already a dependency) speaks bogdanfinn/fhttp, not
	// net/http, so it cannot upgrade a net/http route. coder/websocket is
	// net/http-native and has zero transitive dependencies.
	"github.com/coder/websocket"
)

// Server is the bridge listener. It hosts at most one connected extension
// (the newest connection wins; a browser restart must not leave a zombie in
// charge), routes fetch requests to it, and audits every access.
type Server struct {
	state    *State
	log      *slog.Logger
	peers    *PeerPolicy
	launcher *BrowserLauncher
	// challenges is every tab left open for a human to clear a bot check in.
	challenges *pendingRegistry

	mu      sync.Mutex
	conn    *client
	pending map[string]chan Message
	// controlMu serialises the M0 one-shot Control round trips. Session methods
	// deliberately do not take it: one session per tab, correlated by id.
	controlMu sync.Mutex
	// caps holds per-tab capture buffers and capsMu guards the map; eventSink
	// is the control service's event callback (set once at startup).
	capsMu    sync.Mutex
	caps      map[int]*tabCapture
	eventSink func(tabID int, method string, params json.RawMessage)
	// pageStatusSink mirrors the card state to the control service, and
	// handoffs routes handoff.complete by handoff id: that frame is not a
	// reply to control.handoff, so it cannot use the id-keyed pending map.
	pageStatusSink func(tabID int, state, owner, message, handoffID string)
	handoffMu      sync.Mutex
	handoffs       map[string]chan HandoffReply
}

// HandoffReply is the human's answer to a pending handoff.
type HandoffReply struct {
	Cancelled bool
}

// Option configures the listener at construction time.
type Option func(*Server)

// WithTrustedPeers extends the bridge socket beyond loopback. Only needed when
// the API cannot see a loopback peer — a published Docker port rewrites the
// source address to the bridge gateway. Entries are IPs, CIDRs or hostnames.
func WithTrustedPeers(entries ...string) Option {
	return func(s *Server) { s.peers = NewPeerPolicy(entries, s.log) }
}

// WithBrowserLauncher enables auto-launching a local browser when no extension
// is connected.
func WithBrowserLauncher(l *BrowserLauncher) Option {
	return func(s *Server) { s.launcher = l }
}

// PendingChallenges lists every tab currently waiting on a human to clear a
// bot check, oldest first. A batch run reads this to tell the user the whole
// list at once instead of failing on the first tab.
func (s *Server) PendingChallenges() []PendingChallenge {
	if s == nil || s.challenges == nil {
		return nil
	}
	return s.challenges.snapshot()
}

// AllowsOrigin reports whether the bridge may drive an origin without a recipe.
// The transport asks this before it touches the browser: the allowlist is what
// replaced the recipe as the borrow lane's gate.
func (s *Server) AllowsOrigin(origin string) bool { return s.state.Allows(origin) }

// AllowedOrigins returns the recipe-free allowlist (for the CLI and status).
func (s *Server) AllowedOrigins() []string { return s.state.AllowedOrigins() }

// State exposes the pairing state, so the transport can audit with the same
// writer and a CLI can mutate the allowlist under the same lock.
func (s *Server) State() *State { return s.state }

type client struct {
	conn    *websocket.Conn
	remote  string
	writeMu sync.Mutex
	// paired and nonce are touched from the connection's read goroutine and
	// from Fetch, so both are guarded by Server.mu.
	paired   bool
	nonce    string
	tokenSHA string // which device this connection authenticated as
	browser  string
	version  string
	pairTry  int
	// features is what the extension advertised in hello (control, built-ins).
	features []string
	// closed is closed when the connection goes away, so a fetch waiting on a
	// dead browser fails immediately instead of burning its whole timeout.
	closed chan struct{}
}

// NewServer builds the bridge listener over a state dir.
func NewServer(state *State, logger *slog.Logger, opts ...Option) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		state:      state,
		log:        logger,
		pending:    map[string]chan Message{},
		challenges: newPendingRegistry(),
		caps:       map[int]*tabCapture{},
		handoffs:   map[string]chan HandoffReply{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// TrustedPeers reports the extra peers the socket accepts, for the startup log.
func (s *Server) TrustedPeers() []string { return s.peers.Entries() }

// Start rotates the pairing code on a ticker until ctx is done, so a stale
// code cannot sit in a screenshot of the terminal forever.
func (s *Server) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(s.state.CodeTTL() / 2)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.state.Code() // rotates when stale
			}
		}
	}()
}

// Code exposes the current pairing code for the API's startup log.
func (s *Server) Code() string { return s.state.Code() }

// ServeWS upgrades one loopback connection and serves it until it closes.
// Mounted outside the /v1 auth group: the extension is not an API-key client.
func (s *Server) ServeWS(w http.ResponseWriter, r *http.Request) {
	peer, peerOK := peerAddr(r)
	if !peerOK || !peerIsTrusted(r, peer, s.peers) {
		s.state.Audit(AuditEvent{Event: "refuse", Note: "non-local connection from " + r.RemoteAddr})
		http.Error(w, "bridge: local clients only", http.StatusForbidden)
		return
	}
	if !peer.IsLoopback() {
		// Worth a line every time: this is the one path where the peer check was
		// switched off by configuration rather than proven by the address.
		s.state.Audit(AuditEvent{Event: "trusted-peer", Note: "accepted " + peer.String()})
		s.log.Info("bridge: accepted a configured non-loopback peer", "peer", peer.String())
	}
	if !hostIsLoopback(r.Host) {
		s.state.Audit(AuditEvent{Event: "refuse", Note: "non-loopback Host header " + r.Host})
		http.Error(w, "bridge: loopback only", http.StatusForbidden)
		return
	}
	// A page running in the user's own browser is also a loopback peer, so the
	// peer address alone is not enough: any http(s) Origin is refused, which
	// kills the "malicious page talks to the bridge" path (and with it DNS
	// rebinding, since the Origin is what the page has to declare). A browser
	// sends its Origin for cross-origin WebSockets; the extension's own origin
	// is chrome-extension://<id> or moz-extension://<uuid>, and non-browser
	// clients (curl, the CLI) send no Origin at all.
	if origin := r.Header.Get("Origin"); origin != "" {
		if !extensionOrigin(origin) {
			s.state.Audit(AuditEvent{Event: "refuse", Note: "origin refused: " + origin})
			http.Error(w, "bridge: extension origins only", http.StatusForbidden)
			return
		}
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns: []string{"chrome-extension://*", "moz-extension://*"},
	})
	if err != nil {
		s.log.Warn("bridge: upgrade failed", "error", err)
		return
	}
	conn.SetReadLimit(MaxMessageBytes)

	c := &client{conn: conn, remote: r.RemoteAddr, closed: make(chan struct{})}
	s.adopt(c)
	defer func() {
		close(c.closed)
		s.drop(c)
	}()

	// Keepalive: an app-level ping every 20s also keeps an MV3 service worker
	// awake while the socket is open.
	pingCtx, stopPing := context.WithCancel(r.Context())
	defer stopPing()
	go s.keepalive(pingCtx, c)

	for {
		typ, raw, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			continue
		}
		var msg Message
		if err := json.Unmarshal(raw, &msg); err != nil {
			s.send(c, Message{Type: MsgError, Code: CodeRefused, Message: "malformed JSON frame"})
			continue
		}
		s.handle(c, msg)
	}
}

// Fetch implements the scraper's transport: it hands the request to the
// connected extension and waits for the browser's answer.
func (s *Server) Fetch(ctx context.Context, req FetchRequest) (FetchResult, error) {
	start := time.Now()
	s.ensurePeer(ctx)

	s.mu.Lock()
	c := s.conn
	paired := c != nil && c.paired
	tokenSHA := ""
	if c != nil {
		tokenSHA = c.tokenSHA
	}
	s.mu.Unlock()
	if c == nil {
		return FetchResult{}, ErrOffline
	}
	if !paired {
		return FetchResult{}, ErrUnpaired
	}
	// Revocation has to reach a connection that is already up: `bridge unpair`
	// (or deleting the state file) clears the device list, and this is where
	// that lands. A browser with no device is no longer a browser we may drive.
	if !s.state.HasDevice(tokenSHA) {
		s.log.Info("bridge: dropping a connection whose device was revoked")
		c.conn.CloseNow()
		return FetchResult{}, ErrUnpaired
	}

	id := randomHex(8)
	ch := make(chan Message, 1)
	s.mu.Lock()
	s.pending[id] = ch
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()

	timeout := 60 * time.Second
	if req.TimeoutMS > 0 {
		timeout = time.Duration(req.TimeoutMS) * time.Millisecond
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out := Message{
		Type: MsgFetch, ID: id, URL: req.URL, Actions: req.Actions,
		WaitSelector: req.WaitSelector, SettleMS: req.SettleMS,
		TimeoutMS: req.TimeoutMS, Screenshot: req.Screenshot, FullPage: req.FullPage,
		IO: req.IO, Recipe: req.Recipe, Lane: req.Lane,
	}
	if err := s.send(c, out); err != nil {
		return FetchResult{}, fmt.Errorf("bridge: send failed: %w", err)
	}

	select {
	case msg := <-ch:
		res := FetchResult{
			Status: msg.Status, FinalURL: msg.FinalURL, Title: msg.Title,
			Text: msg.Text, HTML: msg.HTML, HTMLTruncated: msg.HTMLTruncated,
			ScreenshotB64: msg.ScreenshotB64, Markers: msg.Markers,
			ActionsRun: msg.ActionsRun, IO: msg.IO, HTTPStatus: msg.HTTPStatus,
			Error: msg.Message, Ms: time.Since(start).Milliseconds(), TabID: msg.TabID,
		}
		// Track unsolved tabs so a batch can list them all for the human, and
		// forget one as soon as the same URL reads clean.
		if res.Status == "ok" {
			s.challenges.clear(req.URL)
		} else if res.Status == "awaiting-human" || len(res.Markers) > 0 {
			s.challenges.record(req.URL, res)
		}
		s.auditFetch(req, res, "")
		return res, nil

	case <-waitCtx.Done():
		// Tell the extension to abandon the tab work; it keeps the tab for the
		// human. The pending entry is removed by the deferred cleanup.
		s.send(c, Message{Type: MsgCancel, ID: id})
		s.auditFetch(req, FetchResult{IO: req.IO}, "timeout")
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return FetchResult{}, ErrTimeout
		}
		return FetchResult{}, waitCtx.Err()

	case <-c.closed:
		// The browser went away mid-fetch (a crash, a reload, or a frame the
		// socket dropped): say so now instead of waiting out the timeout.
		s.auditFetch(req, FetchResult{IO: req.IO}, "disconnected")
		return FetchResult{}, ErrDisconnected
	}
}

// ensurePeer launches the local browser when none is paired, then waits briefly
// for it to connect before Fetch takes its normal offline path.
func (s *Server) ensurePeer(ctx context.Context) {
	if s.ExtensionConnected() || s.launcher == nil || !s.launcher.Enabled() {
		return
	}
	if err := s.launcher.Ensure(ctx); err != nil {
		s.log.Warn("bridge: browser auto-launch failed", "error", err)
	}
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if s.ExtensionConnected() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-ticker.C:
		}
	}
}

// Control runs the M0 control lane: open one background tab, relay the CDP
// commands in order, close it. One call owns the tab's whole life because M0
// has no session registry that could keep it open between calls.
func (s *Server) Control(ctx context.Context, req ControlRequest) (res ControlResult, err error) {
	start := time.Now()
	defer func() {
		ev := AuditEvent{Event: "control", Origin: originOf(req.URL), Result: "ok", Ms: time.Since(start).Milliseconds()}
		if err != nil {
			ev.Result, ev.Note = "error", err.Error()
		}
		s.state.Audit(ev)
	}()

	s.controlMu.Lock()
	defer s.controlMu.Unlock()

	s.mu.Lock()
	c := s.conn
	paired := c != nil && c.paired
	tokenSHA := ""
	var features []string
	if c != nil {
		tokenSHA = c.tokenSHA
		features = append(features, c.features...)
	}
	s.mu.Unlock()
	if c == nil {
		return ControlResult{}, ErrOffline
	}
	if !paired {
		return ControlResult{}, ErrUnpaired
	}
	if !s.state.HasDevice(tokenSHA) {
		c.conn.CloseNow()
		return ControlResult{}, ErrUnpaired
	}
	if !hasFeature(features, FeatureControl) {
		return ControlResult{}, ErrUnsupported
	}

	timeout := 30 * time.Second
	if req.Timeout > 0 {
		timeout = req.Timeout
	}
	ctrlCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	opened, err := s.controlCall(ctrlCtx, c, Message{Type: MsgControlOpen, URL: req.URL, KeepOpen: req.KeepOpen})
	if err != nil {
		return ControlResult{}, err
	}
	if opened.Type != MsgControlOpened {
		return ControlResult{}, fmt.Errorf("bridge: control.open failed: %s", controlError(opened))
	}
	res = ControlResult{TabID: opened.TabID, WindowID: opened.WindowID, URL: opened.URL}

	// Close whatever happened next, on a fresh budget: a timed-out CDP call
	// must not also lose the tab.
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		closed, cerr := s.controlCall(closeCtx, c, Message{Type: MsgControlClose, TabID: res.TabID, Release: req.KeepOpen})
		if cerr != nil {
			if err == nil {
				err = cerr
			}
			return
		}
		if closed.Type != MsgControlClosed && err == nil {
			err = fmt.Errorf("bridge: control.close failed: %s", controlError(closed))
		}
	}()

	for _, cmd := range req.CDP {
		reply, cerr := s.controlCall(ctrlCtx, c, Message{Type: MsgControlCDP, TabID: res.TabID, Method: cmd.Method, Params: cmd.Params})
		if cerr != nil {
			return res, cerr
		}
		if reply.Type != MsgControlResult || reply.OK == nil || !*reply.OK {
			return res, fmt.Errorf("bridge: %s failed: %s", cmd.Method, controlError(reply))
		}
		res.Results = append(res.Results, reply.Result)
	}
	return res, nil
}

// controlCall sends one control frame and waits for the reply with the same
// id. Replies share the fetch pending map: correlation is by id, not type.
func (s *Server) controlCall(ctx context.Context, c *client, msg Message) (Message, error) {
	msg.ID = randomHex(8)
	ch := make(chan Message, 1)
	s.mu.Lock()
	s.pending[msg.ID] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, msg.ID)
		s.mu.Unlock()
	}()

	if err := s.send(c, msg); err != nil {
		return Message{}, fmt.Errorf("bridge: send failed: %w", err)
	}
	select {
	case reply := <-ch:
		return reply, nil
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Message{}, ErrTimeout
		}
		return Message{}, ctx.Err()
	case <-c.closed:
		return Message{}, ErrDisconnected
	}
}

// controlError picks the most specific reason a control reply carries.
func controlError(msg Message) string {
	switch {
	case msg.Error != "":
		return msg.Error
	case msg.Message != "":
		return msg.Message
	default:
		return msg.Code
	}
}

// ExtensionConnected reports whether a paired browser is attached, for the
// control status endpoint.
func (s *Server) ExtensionConnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn != nil && s.conn.paired
}

// controlSessionConn returns the connected extension when the control lane is
// usable. No controlMu: sessions own different tabs, and replies correlate by
// id, so they must not serialize behind each other.
func (s *Server) controlSessionConn() (*client, error) {
	s.mu.Lock()
	c := s.conn
	paired := c != nil && c.paired
	tokenSHA := ""
	var features []string
	if c != nil {
		tokenSHA = c.tokenSHA
		features = append(features, c.features...)
	}
	s.mu.Unlock()
	if c == nil {
		return nil, ErrOffline
	}
	if !paired {
		return nil, ErrUnpaired
	}
	if !s.state.HasDevice(tokenSHA) {
		c.conn.CloseNow()
		return nil, ErrUnpaired
	}
	if !hasFeature(features, FeatureControl) {
		return nil, ErrUnsupported
	}
	return c, nil
}

// OpenTab creates one background tab for a control session and leaves it open
// until CloseTab. It satisfies control.Controller.
func (s *Server) OpenTab(ctx context.Context, rawURL string) (int, string, error) {
	return s.OpenTabFor(ctx, rawURL, "")
}

// OpenTabFor is OpenTab with the session id on the frame. The extension uses it
// to title a per-session tab group; a controller without it still works.
func (s *Server) OpenTabFor(ctx context.Context, rawURL, sessionID string) (int, string, error) {
	c, err := s.controlSessionConn()
	if err != nil {
		return 0, "", err
	}
	ctrlCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	reply, err := s.controlCall(ctrlCtx, c, Message{Type: MsgControlOpen, URL: rawURL, SessionID: sessionID})
	if err != nil {
		return 0, "", err
	}
	if reply.Type != MsgControlOpened {
		return 0, "", fmt.Errorf("bridge: control.open failed: %s", controlError(reply))
	}
	s.state.Audit(AuditEvent{Event: "control", Origin: originOf(rawURL), Result: "open", Note: fmt.Sprintf("tab %d", reply.TabID)})
	return reply.TabID, reply.URL, nil
}

// RunAction runs one named action in an open control tab. A page refusal is a
// ControlRefusedError so the API can answer 400 instead of 503.
func (s *Server) RunAction(ctx context.Context, tabID int, action string, params json.RawMessage) (json.RawMessage, error) {
	c, err := s.controlSessionConn()
	if err != nil {
		return nil, err
	}
	var p struct {
		Ref               string   `json:"ref"`
		Selector          string   `json:"selector"`
		Text              string   `json:"text"`
		Key               string   `json:"key"`
		Px                int      `json:"px"`
		Ms                int      `json:"ms"`
		FullPage          bool     `json:"full_page"`
		Accept            *bool    `json:"accept"`
		Files             []string `json:"files"`
		Width             int      `json:"width"`
		Height            int      `json:"height"`
		ColorScheme       string   `json:"color_scheme"`
		DeviceScaleFactor float64  `json:"device_scale_factor"`
		Origin            string   `json:"origin"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("bridge: control action params: %w", err)
		}
	}
	// A wait names its own budget; the transport deadline must not undercut it.
	timeout := 30*time.Second + time.Duration(p.Ms)*time.Millisecond
	ctrlCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply, err := s.controlCall(ctrlCtx, c, Message{
		Type: MsgControlAct, TabID: tabID, Action: action,
		Ref: p.Ref, Selector: p.Selector, Text: p.Text, Key: p.Key, Px: p.Px, Ms: int64(p.Ms),
		FullPage: p.FullPage, Accept: p.Accept, Files: p.Files,
		Width: p.Width, Height: p.Height, ColorScheme: p.ColorScheme,
		DeviceScaleFactor: p.DeviceScaleFactor,
	})
	if err != nil {
		return nil, err
	}
	if reply.Type != MsgControlResult || reply.OK == nil || !*reply.OK {
		return nil, &ControlRefusedError{Action: action, Reason: controlError(reply)}
	}
	ev := AuditEvent{Event: "control", Result: action, Actions: 1, Note: fmt.Sprintf("tab %d", tabID)}
	// eval can bypass every other rule, so its line names where it ran. The
	// expression and its value are deliberately never logged.
	if action == "eval" {
		ev.Origin = p.Origin
	}
	s.state.Audit(ev)
	return reply.Result, nil
}

// CloseTab detaches and closes a control tab, or hands it back when release is
// set. It satisfies control.Controller.
func (s *Server) CloseTab(ctx context.Context, tabID int, release bool) error {
	// Free the session's capture buffers before the tab goes away, so no body
	// fetch is left talking to a closed tab.
	s.releaseCapture(tabID)
	c, err := s.controlSessionConn()
	if err != nil {
		return err
	}
	ctrlCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	reply, err := s.controlCall(ctrlCtx, c, Message{Type: MsgControlClose, TabID: tabID, Release: release})
	if err != nil {
		return err
	}
	if reply.Type != MsgControlClosed {
		return fmt.Errorf("bridge: control.close failed: %s", controlError(reply))
	}
	s.state.Audit(AuditEvent{Event: "control", Result: "close", Note: fmt.Sprintf("tab %d release=%t", tabID, release)})
	return nil
}

// Handoff shows the in-page card and blocks until the human continues, takes
// the tab back, the timeout expires or the socket drops. It satisfies
// control.HandoffController.
func (s *Server) Handoff(ctx context.Context, tabID int, handoffID, message string, timeout time.Duration) (cancelled bool, err error) {
	start := time.Now()
	outcome := "continued"
	defer func() {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			outcome = "timeout"
		case err != nil:
			outcome = "error"
		case cancelled:
			outcome = "cancelled"
		}
		s.state.Audit(AuditEvent{
			Event: "control", Result: "handoff",
			Note: fmt.Sprintf("tab %d %s in %s", tabID, outcome, time.Since(start).Round(time.Millisecond)),
		})
	}()

	c, err := s.controlSessionConn()
	if err != nil {
		return false, err
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Register before sending: the human can answer the instant the card is
	// up, and that answer must not race the control.result that says it was.
	ch := make(chan HandoffReply, 1)
	s.handoffMu.Lock()
	if _, busy := s.handoffs[handoffID]; busy {
		s.handoffMu.Unlock()
		return false, fmt.Errorf("bridge: handoff %s is already pending", handoffID)
	}
	s.handoffs[handoffID] = ch
	s.handoffMu.Unlock()
	defer func() {
		s.handoffMu.Lock()
		delete(s.handoffs, handoffID)
		s.handoffMu.Unlock()
	}()

	reply, err := s.controlCall(hctx, c, Message{
		Type: MsgControlHandoff, TabID: tabID, HandoffID: handoffID,
		Message: message, TimeoutMS: int(timeout / time.Millisecond),
	})
	if err != nil {
		// The card request itself timed out: the same wait, same answer.
		if errors.Is(err, ErrTimeout) {
			return false, context.DeadlineExceeded
		}
		return false, err
	}
	if reply.Type != MsgControlResult || reply.OK == nil || !*reply.OK {
		return false, &ControlRefusedError{Action: "handoff", Reason: controlError(reply)}
	}
	select {
	case r := <-ch:
		return r.Cancelled, nil
	case <-hctx.Done():
		return false, hctx.Err()
	case <-c.closed:
		return false, ErrDisconnected
	}
}

// SubscribePageStatus registers the sink for page.status frames. One control
// service owns it; a later call replaces the earlier sink.
func (s *Server) SubscribePageStatus(sink func(tabID int, state, owner, message, handoffID string)) {
	s.mu.Lock()
	s.pageStatusSink = sink
	s.mu.Unlock()
}

// serverFeatures is what this build can do over the control lane. The
// extension's list may be longer (its built-ins); status echoes only overlap.
var serverFeatures = []string{FeatureControl}

// negotiatedFeatures is the intersection: a feature is usable only when both
// halves named it.
func (s *Server) negotiatedFeatures(c *client) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, f := range serverFeatures {
		if hasFeature(c.features, f) {
			out = append(out, f)
		}
	}
	return out
}

func hasFeature(features []string, want string) bool {
	for _, f := range features {
		if f == want {
			return true
		}
	}
	return false
}

// auditFetch writes one audit line. One helper so the timeout and answer paths
// cannot drift (the timeout line used to lose the io layer).
func (s *Server) auditFetch(req FetchRequest, res FetchResult, result string) {
	if result == "" {
		result = res.Status
	}
	ev := AuditEvent{
		Event: "fetch", Recipe: req.Recipe, Lane: req.Lane, IO: res.IO,
		Origin: originOf(req.URL), Actions: len(req.Actions),
		Pages: 1, Result: result, Ms: res.Ms,
	}
	if res.Error != "" {
		ev.Note = res.Error
	}
	s.state.Audit(ev)
}

func (s *Server) adopt(c *client) {
	s.mu.Lock()
	old := s.conn
	s.conn = c
	s.mu.Unlock()
	if old != nil {
		s.log.Info("bridge: a newer connection replaced the previous one")
		old.conn.CloseNow()
	}
	s.log.Info("bridge: extension connected", "remote", c.remote)
}

func (s *Server) drop(c *client) {
	s.mu.Lock()
	if s.conn == c {
		s.conn = nil
	}
	s.mu.Unlock()
	c.conn.CloseNow()
	s.log.Info("bridge: extension disconnected")
}

func (s *Server) keepalive(ctx context.Context, c *client) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := s.send(c, Message{Type: MsgPing}); err != nil {
				return
			}
		}
	}
}

func (s *Server) send(c *client, msg Message) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	// A fixed 10s write budget; a wedged socket is closed by its read loop
	// failing, not by elaborate write retry logic.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return c.conn.Write(ctx, websocket.MessageText, raw)
}

func (s *Server) handle(c *client, msg Message) {
	switch msg.Type {
	case MsgHello:
		if msg.Protocol != ProtocolVersion {
			s.send(c, Message{Type: MsgError, Code: CodeProtocolMismatch,
				Message: fmt.Sprintf("protocol %d expected, got %d", ProtocolVersion, msg.Protocol)})
			c.conn.CloseNow()
			return
		}
		s.mu.Lock()
		c.browser, c.version = msg.Browser, msg.Version
		c.features = msg.Features
		c.nonce = randomHex(16)
		nonce := c.nonce
		s.mu.Unlock()
		// The challenge proves this is the Tomoshibi the extension paired
		// with; without it the extension must not release its token.
		s.send(c, Message{Type: MsgChallenge, Nonce: nonce, Proof: ServerProof(s.state.ServerKey(), nonce)})

	case MsgAuth:
		s.mu.Lock()
		want := c.nonce
		s.mu.Unlock()
		if want == "" || msg.Nonce != want {
			s.send(c, Message{Type: MsgError, Code: CodeRefused, Message: "stale handshake; reconnect"})
			c.conn.CloseNow()
			return
		}
		if s.state.ValidToken(msg.Token) {
			s.setPaired(c, true)
			s.mu.Lock()
			c.tokenSHA = DeviceTokenSHA(msg.Token)
			s.mu.Unlock()
			s.send(c, Message{Type: MsgStatus, Paired: true, Allowed: s.state.AllowedOrigins(),
				Features: s.negotiatedFeatures(c)})
			s.state.Audit(AuditEvent{Event: "hello", Note: "paired " + c.browser + " " + c.version})
			return
		}
		s.state.Audit(AuditEvent{Event: "refuse", Note: "stale token from " + c.browser})
		s.send(c, Message{Type: MsgPairRequired, Nonce: want})

	case MsgPair:
		s.mu.Lock()
		want := c.nonce
		c.pairTry++
		over := c.pairTry > 5
		s.mu.Unlock()
		if over {
			s.send(c, Message{Type: MsgError, Code: CodePairLocked, Message: "too many attempts on this connection"})
			c.conn.CloseNow()
			return
		}
		if want == "" || msg.Nonce != want {
			s.send(c, Message{Type: MsgError, Code: CodeRefused, Message: "stale handshake; reconnect"})
			c.conn.CloseNow()
			return
		}
		token, serverKey, err := s.state.Pair(msg.Code, c.browser)
		if err != nil {
			s.state.Audit(AuditEvent{Event: "refuse", Note: "pair failed"})
			s.send(c, Message{Type: MsgError, Code: CodePairFailed, Message: err.Error()})
			return
		}
		s.setPaired(c, true)
		s.mu.Lock()
		c.tokenSHA = DeviceTokenSHA(token)
		s.mu.Unlock()
		// The proof is keyed by the code the user just typed: a squatter on
		// the port cannot fake a successful pairing, and the extension refuses
		// to store anything it cannot verify.
		s.send(c, Message{
			Type: MsgPairOK, Token: token, ServerKey: serverKey, Nonce: want,
			Proof: PairProof(msg.Code, want, token, serverKey),
			// The popup draws the allowlist as soon as it is paired. A second
			// status frame would do it too, but every client would then have to
			// expect a frame it did not ask for.
			Allowed: s.state.AllowedOrigins(),
		})
		s.state.Audit(AuditEvent{Event: "pair", Note: c.browser + " " + c.version})
		s.log.Info("bridge: device paired", "browser", c.browser, "version", c.version)

	case MsgControlEvent:
		// Unsolicited, so there is no pending waiter: only a paired peer that
		// negotiated the lane may push events for a tab.
		s.mu.Lock()
		paired := c.paired
		advertised := hasFeature(c.features, FeatureControl)
		s.mu.Unlock()
		if paired && advertised {
			s.handleControlEvent(msg)
		}

	case MsgHandoffComplete:
		// Also unsolicited: it answers the card, not the control.handoff frame
		// that put it up, so it is routed by handoff_id.
		s.mu.Lock()
		paired := c.paired
		advertised := hasFeature(c.features, FeatureControl)
		s.mu.Unlock()
		if !paired || !advertised {
			return
		}
		s.handoffMu.Lock()
		ch := s.handoffs[msg.HandoffID]
		s.handoffMu.Unlock()
		if ch != nil {
			select {
			case ch <- HandoffReply{Cancelled: msg.Cancelled}:
			default: // late answer after timeout; drop
			}
		}

	case MsgPageStatus:
		s.mu.Lock()
		paired := c.paired
		advertised := hasFeature(c.features, FeatureControl)
		sink := s.pageStatusSink
		s.mu.Unlock()
		if paired && advertised && sink != nil {
			sink(msg.TabID, msg.State, msg.Owner, msg.Message, msg.HandoffID)
		}

	case MsgFetchResult, MsgControlOpened, MsgControlResult, MsgControlClosed:
		// Every correlated reply takes this one route; the waiter knows which
		// reply type it is waiting for.
		s.mu.Lock()
		paired := c.paired
		advertised := hasFeature(c.features, FeatureControl)
		ch := s.pending[msg.ID]
		s.mu.Unlock()
		if !paired {
			return
		}
		// A control frame is legal only after both sides advertised the lane.
		if msg.Type != MsgFetchResult && !advertised {
			if err := s.send(c, Message{Type: MsgError, Code: CodeUnsupported,
				Message: "control was not negotiated on this connection"}); err != nil {
				s.log.Warn("bridge: could not report an unnegotiated control frame", "error", err)
			}
			return
		}
		if ch != nil {
			select {
			case ch <- msg:
			default: // late duplicate after timeout; drop
			}
		}

	case MsgPong:
		// liveness only

	case MsgStatus:
		// informational; nothing to route

	case MsgCancel:
		// server never receives cancel in v1 (it sends it); ignore politely

	default:
		s.send(c, Message{Type: MsgError, Code: CodeRefused, Message: "unknown message type: " + msg.Type})
	}
}

// setPaired records authentication state under the lock Fetch reads it with.
func (s *Server) setPaired(c *client, v bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == c {
		c.paired = v
	}
}

// extensionOrigin reports whether an Origin header value can only come from a
// browser extension (chrome-extension://id, moz-extension://uuid).
func extensionOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "chrome-extension", "moz-extension", "safari-web-extension":
		return u.Host != ""
	default:
		return false
	}
}

// hostIsLoopback checks the Host header, so a proxied or rebinding request
// cannot claim to be local while looking like a public name.
func hostIsLoopback(host string) bool {
	if host == "" {
		return true // HTTP/1.0 style clients; the peer check already passed
	}
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// peerIsTrusted refuses anything that is not a local peer. The proxy-header
// check matters because a tunnelled deployment would otherwise forward a remote
// client onto 127.0.0.1 and look local. Loopback is trusted outright; every
// other address must be named in BRIDGE_TRUSTED_PEERS, which is how a
// containerised API gets its peer back (Docker rewrites a published port's
// source to the bridge gateway).
func peerIsTrusted(r *http.Request, peer netip.Addr, policy *PeerPolicy) bool {
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-Ip") != "" {
		return false
	}
	if peer.IsLoopback() {
		return true
	}
	return policy.Allows(peer)
}

// peerAddr is the connection's source address, unmapped so an IPv4 peer that
// arrived over an IPv6 socket still compares against IPv4 prefixes.
func peerAddr(r *http.Request) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	scheme := u.Scheme
	if scheme == "" {
		scheme = "https"
	}
	return scheme + "://" + u.Host
}
