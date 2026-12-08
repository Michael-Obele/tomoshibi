package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Capture limits: ADR 0001's numbers, deliberately the same as the scrape
// lane so one tab cannot cost more than one scrape. Console is this lane's own
// buffer.
const (
	captureMaxResponses  = 100
	captureMaxBodyBytes  = 512 << 10
	captureMaxTotalBytes = 8 << 20
	captureQueueDepth    = 32
	captureBodyTimeout   = 10 * time.Second
	captureDrainTimeout  = 2 * time.Second
	consoleMaxEntries    = 500
	consoleMaxEntryBytes = 8 << 10

	// Chromium keeps response bodies in the renderer. Its desktop default is
	// 200 MB total / 20 MB per resource; pin it near the Go caps so it does not
	// evict a body before the worker fetches it.
	captureChromeTotalBuffer    = 16 << 20
	captureChromeResourceBuffer = 1 << 20
)

// NetworkResponse is one captured response, flat like ADR 0001.
type NetworkResponse struct {
	URL          string `json:"url"`
	Method       string `json:"method"`
	Status       int    `json:"status"`
	ContentType  string `json:"content_type,omitempty"`
	ResourceType string `json:"resource_type,omitempty"`
	Body         string `json:"body,omitempty"`
	SizeBytes    int    `json:"size_bytes,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
}

// NetworkCapture is the read side of a network buffer.
type NetworkCapture struct {
	Responses []NetworkResponse `json:"responses"`
	Truncated bool              `json:"truncated,omitempty"`
	Dropped   int               `json:"dropped,omitempty"`
}

// ConsoleEntry is one console call or uncaught exception.
type ConsoleEntry struct {
	Level string `json:"level"`
	Text  string `json:"text"`
	TS    int64  `json:"ts"`
}

// ConsoleCapture is the read side of a console buffer.
type ConsoleCapture struct {
	Entries   []ConsoleEntry `json:"entries"`
	Truncated bool           `json:"truncated,omitempty"`
}

// pendingResponse is what the Network events said about one request before its
// body was fetched. A redirect reuses the request id, so later events overwrite
// earlier ones and the final hop is what gets recorded.
type pendingResponse struct {
	url          string
	method       string
	status       int
	contentType  string
	resourceType string
	size         int
	eligible     bool
	truncated    bool
}

type bodyJob struct {
	requestID string
	entry     pendingResponse
}

// tabCapture holds one tab's bounded buffers. The mutex covers both the event
// path (socket read loop) and the body worker, so a stop cannot close the queue
// under a sender.
type tabCapture struct {
	mu        sync.Mutex
	network   bool
	console   bool
	pending   map[string]pendingResponse
	responses []NetworkResponse
	seen      map[string]struct{}
	total     int
	dropped   int
	truncated bool

	entries          []ConsoleEntry
	consoleTruncated bool

	jobs       chan bodyJob
	workerDone chan struct{}
}

// captureFor returns a tab's buffers, creating them on first use. Buffers are
// per session and freed by releaseCapture.
func (s *Server) captureFor(tabID int) *tabCapture {
	s.capsMu.Lock()
	defer s.capsMu.Unlock()
	if s.caps == nil {
		s.caps = map[int]*tabCapture{}
	}
	tc := s.caps[tabID]
	if tc == nil {
		tc = &tabCapture{pending: map[string]pendingResponse{}, seen: map[string]struct{}{}}
		s.caps[tabID] = tc
	}
	return tc
}

func (s *Server) existingCapture(tabID int) *tabCapture {
	s.capsMu.Lock()
	defer s.capsMu.Unlock()
	return s.caps[tabID]
}

// SubscribeControlEvents registers the one sink control events are pushed to.
// A later call replaces the earlier sink; the control service owns exactly one.
func (s *Server) SubscribeControlEvents(sink func(tabID int, method string, params json.RawMessage)) {
	s.mu.Lock()
	s.eventSink = sink
	s.mu.Unlock()
}

// StartNetworkCapture turns on passive Network capture for a control tab. The
// subscription goes through control.cdp like any other CDP call, so the
// extension stays a thin relay and the buffers live here.
func (s *Server) StartNetworkCapture(ctx context.Context, tabID int) error {
	tc := s.captureFor(tabID)
	tc.mu.Lock()
	if tc.network {
		tc.mu.Unlock()
		return nil
	}
	tc.network = true
	tc.startWorkerLocked(s, tabID)
	tc.mu.Unlock()

	params := json.RawMessage(fmt.Sprintf(`{"maxTotalBufferSize":%d,"maxResourceBufferSize":%d}`,
		captureChromeTotalBuffer, captureChromeResourceBuffer))
	if _, err := s.cdpCommand(ctx, tabID, "Network.enable", params); err != nil {
		tc.mu.Lock()
		tc.network = false
		done := tc.stopWorkerLocked()
		tc.mu.Unlock()
		waitDone(done, captureDrainTimeout)
		return err
	}
	return nil
}

// StopNetworkCapture drains queued bodies (bounded), then unsubscribes. The
// buffer stays readable until the session closes.
func (s *Server) StopNetworkCapture(ctx context.Context, tabID int) error {
	tc := s.existingCapture(tabID)
	if tc == nil {
		return nil
	}
	tc.mu.Lock()
	if !tc.network {
		tc.mu.Unlock()
		return nil
	}
	tc.network = false
	done := tc.stopWorkerLocked()
	tc.mu.Unlock()

	waitDone(done, captureDrainTimeout)
	_, err := s.cdpCommand(ctx, tabID, "Network.disable", nil)
	return err
}

// NetworkCapture snapshots the buffer as JSON, which is exactly the GET body.
func (s *Server) NetworkCapture(tabID int) (json.RawMessage, error) {
	out := NetworkCapture{Responses: []NetworkResponse{}}
	if tc := s.existingCapture(tabID); tc != nil {
		tc.mu.Lock()
		out.Responses = append(out.Responses, tc.responses...)
		out.Truncated, out.Dropped = tc.truncated, tc.dropped
		tc.mu.Unlock()
	}
	return json.Marshal(out)
}

// StartConsoleCapture subscribes Runtime so console calls and uncaught
// exceptions are forwarded.
func (s *Server) StartConsoleCapture(ctx context.Context, tabID int) error {
	tc := s.captureFor(tabID)
	tc.mu.Lock()
	if tc.console {
		tc.mu.Unlock()
		return nil
	}
	tc.console = true
	tc.mu.Unlock()
	if _, err := s.cdpCommand(ctx, tabID, "Runtime.enable", nil); err != nil {
		tc.mu.Lock()
		tc.console = false
		tc.mu.Unlock()
		return err
	}
	return nil
}

// StopConsoleCapture unsubscribes Runtime. The buffer stays readable until the
// session closes.
func (s *Server) StopConsoleCapture(ctx context.Context, tabID int) error {
	tc := s.existingCapture(tabID)
	if tc == nil {
		return nil
	}
	tc.mu.Lock()
	if !tc.console {
		tc.mu.Unlock()
		return nil
	}
	tc.console = false
	tc.mu.Unlock()
	_, err := s.cdpCommand(ctx, tabID, "Runtime.disable", nil)
	return err
}

// ConsoleCapture snapshots the console buffer as JSON.
func (s *Server) ConsoleCapture(tabID int) (json.RawMessage, error) {
	out := ConsoleCapture{Entries: []ConsoleEntry{}}
	if tc := s.existingCapture(tabID); tc != nil {
		tc.mu.Lock()
		out.Entries = append(out.Entries, tc.entries...)
		out.Truncated = tc.consoleTruncated
		tc.mu.Unlock()
	}
	return json.Marshal(out)
}

// releaseCapture frees a tab's buffers when its session ends. It drains the
// body worker first, so no CDP call outlives the tab it was made for.
func (s *Server) releaseCapture(tabID int) {
	s.capsMu.Lock()
	tc := s.caps[tabID]
	delete(s.caps, tabID)
	s.capsMu.Unlock()
	if tc == nil {
		return
	}
	tc.mu.Lock()
	tc.network, tc.console = false, false
	done := tc.stopWorkerLocked()
	tc.mu.Unlock()
	waitDone(done, captureDrainTimeout)
}

// cdpCommand sends one raw CDP call over the control lane and unwraps the reply.
func (s *Server) cdpCommand(ctx context.Context, tabID int, method string, params json.RawMessage) (json.RawMessage, error) {
	c, err := s.controlSessionConn()
	if err != nil {
		return nil, err
	}
	reply, err := s.controlCall(ctx, c, Message{Type: MsgControlCDP, TabID: tabID, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	if reply.Type != MsgControlResult || reply.OK == nil || !*reply.OK {
		return nil, &ControlRefusedError{Action: method, Reason: controlError(reply)}
	}
	return reply.Result, nil
}

// handleControlEvent routes one CDP event from the extension. It runs on the
// socket read loop, so it only parses, records and enqueues: fetching a body
// here would deadlock the loop the reply has to travel through (ADR 0001).
func (s *Server) handleControlEvent(msg Message) {
	switch {
	case strings.HasPrefix(msg.Method, "Network."):
		if tc := s.existingCapture(msg.TabID); tc != nil && tc.capturingNetwork() {
			s.handleNetworkEvent(tc, msg.Method, msg.Params)
		}
	case strings.HasPrefix(msg.Method, "Runtime."):
		if tc := s.existingCapture(msg.TabID); tc != nil && tc.capturingConsole() {
			tc.handleConsoleEvent(msg.Method, msg.Params)
		}
	case msg.Method == "debugger.attached":
		// A re-attach loses Chrome's domain state; re-subscribe in the
		// background so the read loop stays free.
		go s.reenableCaptures(msg.TabID)
	}
	s.notifyEvent(msg)
}

func (s *Server) notifyEvent(msg Message) {
	s.mu.Lock()
	sink := s.eventSink
	s.mu.Unlock()
	if sink != nil {
		sink(msg.TabID, msg.Method, msg.Params)
	}
}

// reenableCaptures re-sends enable for every active capture after the
// extension attached again. CDP accepts a repeated enable.
func (s *Server) reenableCaptures(tabID int) {
	tc := s.existingCapture(tabID)
	if tc == nil {
		return
	}
	tc.mu.Lock()
	net, con := tc.network, tc.console
	tc.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if net {
		params := json.RawMessage(fmt.Sprintf(`{"maxTotalBufferSize":%d,"maxResourceBufferSize":%d}`,
			captureChromeTotalBuffer, captureChromeResourceBuffer))
		if _, err := s.cdpCommand(ctx, tabID, "Network.enable", params); err != nil {
			return
		}
	}
	if con {
		_, _ = s.cdpCommand(ctx, tabID, "Runtime.enable", nil)
	}
}

func (tc *tabCapture) capturingNetwork() bool {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.network
}

func (tc *tabCapture) capturingConsole() bool {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.console
}

func (tc *tabCapture) startWorkerLocked(s *Server, tabID int) {
	if tc.jobs != nil {
		return
	}
	tc.jobs = make(chan bodyJob, captureQueueDepth)
	tc.workerDone = make(chan struct{})
	go s.runBodyWorker(tabID, tc, tc.jobs, tc.workerDone)
}

// stopWorkerLocked closes the queue; the worker drains what is already in it
// and exits. It returns the done channel, nil when no worker was running.
func (tc *tabCapture) stopWorkerLocked() chan struct{} {
	if tc.jobs == nil {
		return nil
	}
	close(tc.jobs)
	tc.jobs = nil
	done := tc.workerDone
	tc.workerDone = nil
	return done
}

func waitDone(done chan struct{}, d time.Duration) {
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(d):
	}
}

// runBodyWorker is the one bounded goroutine per tab that fetches bodies.
// Never call it from the event path: that is ADR 0001's deadlock rule.
func (s *Server) runBodyWorker(tabID int, tc *tabCapture, jobs <-chan bodyJob, done chan<- struct{}) {
	defer close(done)
	for job := range jobs {
		ctx, cancel := context.WithTimeout(context.Background(), captureBodyTimeout)
		params, _ := json.Marshal(map[string]string{"requestId": job.requestID})
		raw, err := s.cdpCommand(ctx, tabID, "Network.getResponseBody", params)
		cancel()
		if err != nil {
			continue
		}
		var body struct {
			Body          string `json:"body"`
			Base64Encoded bool   `json:"base64Encoded"`
		}
		if json.Unmarshal(raw, &body) != nil {
			continue
		}
		text := body.Body
		if body.Base64Encoded {
			decoded, err := base64.StdEncoding.DecodeString(text)
			if err != nil {
				continue
			}
			text = string(decoded)
		}
		tc.recordBody(job.entry, text)
	}
}

// networkEvent is the union of the Network event params this lane reads.
type networkEvent struct {
	RequestID string `json:"requestId"`
	Type      string `json:"type"`
	Request   *struct {
		URL    string `json:"url"`
		Method string `json:"method"`
	} `json:"request"`
	Response *struct {
		URL               string  `json:"url"`
		Status            int     `json:"status"`
		MimeType          string  `json:"mimeType"`
		EncodedDataLength float64 `json:"encodedDataLength"`
	} `json:"response"`
	EncodedDataLength float64 `json:"encodedDataLength"`
}

func (s *Server) handleNetworkEvent(tc *tabCapture, method string, params json.RawMessage) {
	var ev networkEvent
	if json.Unmarshal(params, &ev) != nil || ev.RequestID == "" {
		return
	}
	switch method {
	case "Network.requestWillBeSent":
		if ev.Request == nil {
			return
		}
		tc.mu.Lock()
		entry := tc.pending[ev.RequestID]
		entry.url, entry.method = ev.Request.URL, ev.Request.Method
		if ev.Type != "" {
			entry.resourceType = ev.Type
		}
		tc.pending[ev.RequestID] = entry
		tc.mu.Unlock()

	case "Network.responseReceived":
		if ev.Response == nil {
			return
		}
		tc.mu.Lock()
		entry := tc.pending[ev.RequestID]
		entry.url = ev.Response.URL
		entry.status = ev.Response.Status
		entry.contentType = ev.Response.MimeType
		entry.size = int(ev.Response.EncodedDataLength)
		if ev.Type != "" {
			entry.resourceType = ev.Type
		}
		entry.eligible = captureEligible(ev.Type, ev.Response.MimeType, entry.status)
		tc.pending[ev.RequestID] = entry
		tc.mu.Unlock()

	case "Network.loadingFinished":
		tc.mu.Lock()
		entry, ok := tc.pending[ev.RequestID]
		delete(tc.pending, ev.RequestID)
		if !ok || !entry.eligible {
			tc.mu.Unlock()
			return
		}
		if entry.size == 0 {
			entry.size = int(ev.EncodedDataLength)
		}
		if len(tc.responses) >= captureMaxResponses {
			tc.dropped++
			tc.truncated = true
			tc.mu.Unlock()
			return
		}
		if entry.size > captureMaxBodyBytes || tc.total >= captureMaxTotalBytes {
			// Decide before fetching, like the scrape lane: an over-budget
			// body is never copied into the Go heap.
			entry.truncated = true
			tc.truncated = true
			tc.mu.Unlock()
			tc.recordBody(entry, "")
			return
		}
		// Enqueue under the same lock that stop uses to close the queue, so a
		// concurrent stop can never close it under this send. The channel is
		// buffered and the send is non-blocking, so holding the lock is cheap.
		if tc.jobs == nil {
			tc.mu.Unlock()
			return
		}
		select {
		case tc.jobs <- bodyJob{requestID: ev.RequestID, entry: entry}:
		default:
			tc.dropped++
			tc.truncated = true
		}
		tc.mu.Unlock()

	case "Network.loadingFailed":
		tc.mu.Lock()
		delete(tc.pending, ev.RequestID)
		tc.mu.Unlock()
	}
}

// recordBody appends one response under the caps: per body, total, count and
// byte-identical repeats. It is the only writer of responses and seen.
func (tc *tabCapture) recordBody(entry pendingResponse, body string) {
	if body != "" && !utf8.ValidString(body) {
		return // text-labelled binary is not useful as text
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()

	entry.url = redactCaptureURL(entry.url)
	if len(body) > captureMaxBodyBytes {
		body = clipUTF8(body, captureMaxBodyBytes)
		entry.truncated = true
	}
	if tc.total+len(body) > captureMaxTotalBytes {
		body = ""
		entry.truncated = true
	}
	if entry.truncated {
		tc.truncated = true
	}
	if body != "" {
		key := captureHash(entry.method, entry.url, entry.status, body)
		if _, ok := tc.seen[key]; ok {
			return
		}
		tc.seen[key] = struct{}{}
	}
	if len(tc.responses) >= captureMaxResponses {
		tc.dropped++
		tc.truncated = true
		return
	}
	size := len(body)
	if size == 0 {
		size = entry.size
	}
	tc.responses = append(tc.responses, NetworkResponse{
		URL: entry.url, Method: entry.method, Status: entry.status,
		ContentType: entry.contentType, ResourceType: entry.resourceType,
		Body: body, SizeBytes: size, Truncated: entry.truncated,
	})
	tc.total += len(body)
}

// consoleEvent is the union of the Runtime params this lane reads.
type consoleEvent struct {
	Type      string  `json:"type"`
	Timestamp float64 `json:"timestamp"`
	Args      []struct {
		Type        string          `json:"type"`
		Value       json.RawMessage `json:"value"`
		Description string          `json:"description"`
	} `json:"args"`
	ExceptionDetails *struct {
		Text      string  `json:"text"`
		Timestamp float64 `json:"timestamp"`
		Exception *struct {
			Description string `json:"description"`
		} `json:"exception"`
	} `json:"exceptionDetails"`
}

func (tc *tabCapture) handleConsoleEvent(method string, params json.RawMessage) {
	var ev consoleEvent
	if json.Unmarshal(params, &ev) != nil {
		return
	}
	switch method {
	case "Runtime.consoleAPICalled":
		parts := make([]string, 0, len(ev.Args))
		for _, arg := range ev.Args {
			parts = append(parts, consoleArg(arg.Type, arg.Value, arg.Description))
		}
		tc.addConsole(ev.Type, strings.Join(parts, " "), int64(ev.Timestamp*1000))
	case "Runtime.exceptionThrown":
		if ev.ExceptionDetails == nil {
			return
		}
		text := ev.ExceptionDetails.Text
		if ev.ExceptionDetails.Exception != nil && ev.ExceptionDetails.Exception.Description != "" {
			text += ": " + ev.ExceptionDetails.Exception.Description
		}
		tc.addConsole("error", text, int64(ev.ExceptionDetails.Timestamp*1000))
	}
}

// consoleArg renders one RemoteObject as text without ever touching the page.
func consoleArg(typ string, value json.RawMessage, description string) string {
	if len(value) > 0 && string(value) != "null" {
		if typ == "string" {
			var text string
			if json.Unmarshal(value, &text) == nil {
				return text
			}
		}
		return string(value)
	}
	if description != "" {
		return description
	}
	return typ
}

func (tc *tabCapture) addConsole(level, text string, ts int64) {
	text = clipUTF8(text, consoleMaxEntryBytes)
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if len(tc.entries) >= consoleMaxEntries {
		tc.consoleTruncated = true
		return
	}
	tc.entries = append(tc.entries, ConsoleEntry{Level: level, Text: text, TS: ts})
}

// captureEligible keeps capture to data-bearing XHR/fetch traffic, the same
// scope as the scrape lane (ADR 0001).
func captureEligible(resourceType, mime string, status int) bool {
	if resourceType != "XHR" && resourceType != "Fetch" {
		return false
	}
	switch status {
	case 204, 205, 304:
		return false
	}
	return captureMIME(mime)
}

func captureMIME(mime string) bool {
	m := strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	switch m {
	case "application/json",
		"application/x-ndjson",
		"application/xml",
		"text/xml",
		"text/plain",
		"text/csv",
		"application/x-www-form-urlencoded":
		return true
	}
	return strings.HasSuffix(m, "+json") || strings.HasSuffix(m, "+xml")
}

// sensitiveQueryParams are redacted from a captured URL: API URLs routinely
// carry credentials in the query string, and the body is already untrusted.
var sensitiveQueryParams = map[string]struct{}{
	"token": {}, "access_token": {}, "refresh_token": {}, "api_key": {},
	"apikey": {}, "key": {}, "secret": {}, "client_secret": {}, "signature": {},
	"sig": {}, "password": {}, "passwd": {}, "session": {}, "session_id": {},
	"sessionid": {}, "auth": {}, "authorization": {}, "jwt": {},
}

func redactCaptureURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	query := u.Query()
	changed := false
	for name := range query {
		if _, ok := sensitiveQueryParams[strings.ToLower(name)]; ok {
			query.Set(name, "[redacted]")
			changed = true
		}
	}
	if !changed {
		return raw
	}
	u.RawQuery = query.Encode()
	return u.String()
}

func captureHash(method, rawURL string, status int, body string) string {
	sum := sha256.Sum256([]byte(method + "\n" + rawURL + "\n" + strconv.Itoa(status) + "\n" + body))
	return hex.EncodeToString(sum[:])
}

// clipUTF8 cuts to at most max bytes without splitting a rune.
func clipUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
