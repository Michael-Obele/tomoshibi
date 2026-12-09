package bridge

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

// TestControlRoundtrip drives the M0 lane against a scripted extension over a
// real WebSocket: open one tab, two raw CDP calls, close. The scripted peer
// plays the browser the way the extension does, so the frames are the test.
func TestControlRoundtrip(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	type outcome struct {
		res ControlResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := srv.Control(context.Background(), ControlRequest{
			URL: "http://localhost:7445/search",
			CDP: []ControlCommand{
				{Method: "Page.navigate", Params: json.RawMessage(`{"url":"http://localhost:7445/search"}`)},
				{Method: "Runtime.evaluate", Params: json.RawMessage(`{"expression":"document.title","returnByValue":true}`)},
			},
			Timeout: 5 * time.Second,
		})
		done <- outcome{res, err}
	}()

	open := readMsg(t, conn, 3*time.Second)
	if open.Type != MsgControlOpen || open.URL != "http://localhost:7445/search" {
		t.Fatalf("want control.open for the fixture, got %+v", open)
	}
	writeMsg(t, conn, Message{Type: MsgControlOpened, ID: open.ID, TabID: 7, WindowID: 1, URL: open.URL})

	nav := readMsg(t, conn, 3*time.Second)
	if nav.Type != MsgControlCDP || nav.Method != "Page.navigate" || nav.TabID != 7 {
		t.Fatalf("want control.cdp Page.navigate on tab 7, got %+v", nav)
	}
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: nav.ID, OK: &ok, Result: json.RawMessage(`{"frameId":"F1"}`)})

	eval := readMsg(t, conn, 3*time.Second)
	if eval.Type != MsgControlCDP || eval.Method != "Runtime.evaluate" {
		t.Fatalf("want control.cdp Runtime.evaluate, got %+v", eval)
	}
	writeMsg(t, conn, Message{
		Type: MsgControlResult, ID: eval.ID, OK: &ok,
		Result: json.RawMessage(`{"result":{"type":"string","value":"Fixture Search"}}`),
	})

	closed := readMsg(t, conn, 3*time.Second)
	if closed.Type != MsgControlClose || closed.TabID != 7 || closed.Release {
		t.Fatalf("want control.close for tab 7 without release, got %+v", closed)
	}
	writeMsg(t, conn, Message{Type: MsgControlClosed, ID: closed.ID, TabID: 7})

	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("Control: %v", out.err)
		}
		if out.res.TabID != 7 || out.res.WindowID != 1 || len(out.res.Results) != 2 {
			t.Fatalf("bad control result: %+v", out.res)
		}
		var got struct {
			Result struct{ Value string } `json:"result"`
		}
		if err := json.Unmarshal(out.res.Results[1], &got); err != nil {
			t.Fatalf("evaluate result is not JSON: %v", err)
		}
		if got.Result.Value != "Fixture Search" {
			t.Fatalf("evaluate returned %q, want Fixture Search", got.Result.Value)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Control did not return")
	}
}

// TestControlNeedsFeature: the lane is legal only when the extension
// advertised it. An old extension keeps fetch and gets a clear refusal here.
func TestControlNeedsFeature(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	_, _ = handshake(t, wsURL, st)
	if _, err := srv.Control(context.Background(), ControlRequest{URL: "https://x.test/"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("want ErrUnsupported, got %v", err)
	}
}

// TestUnnegotiatedControlReplyRefused: a peer that never advertised control
// cannot inject control replies, and is told why.
func TestUnnegotiatedControlReplyRefused(t *testing.T) {
	_, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st)
	writeMsg(t, conn, Message{Type: MsgControlOpened, ID: "made-up", TabID: 1})
	got := readMsg(t, conn, 3*time.Second)
	if got.Type != MsgError || got.Code != CodeUnsupported {
		t.Fatalf("want unsupported error, got %+v", got)
	}
}

// TestControlOffline mirrors TestFetchOffline: no browser, no hang.
func TestControlOffline(t *testing.T) {
	srv, _, _ := newTestServer(t)
	if _, err := srv.Control(context.Background(), ControlRequest{URL: "https://x.test/"}); !errors.Is(err, ErrOffline) {
		t.Fatalf("want ErrOffline, got %v", err)
	}
}

// TestControlHandoffRoundtrip: the server asks for a card, the extension says
// it is up, and the human's Continue resolves the blocked call.
func TestControlHandoffRoundtrip(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	type outcome struct {
		cancelled bool
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		cancelled, err := srv.Handoff(context.Background(), 31, "hof_1", "please log in", 5*time.Second)
		done <- outcome{cancelled, err}
	}()

	frame := readMsg(t, conn, 3*time.Second)
	if frame.Type != MsgControlHandoff || frame.TabID != 31 || frame.HandoffID != "hof_1" ||
		frame.Message != "please log in" || frame.TimeoutMS != 5000 {
		t.Fatalf("want control.handoff for tab 31, got %+v", frame)
	}
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: frame.ID, OK: &ok})
	writeMsg(t, conn, Message{Type: MsgHandoffComplete, HandoffID: "hof_1"})

	select {
	case out := <-done:
		if out.err != nil || out.cancelled {
			t.Fatalf("Handoff = %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Handoff did not return")
	}
}

// TestControlHandoffAnswerBeforeAck: the human can answer the instant the card
// is up, so handoff.complete may arrive before control.result. Registered
// first, the answer is buffered instead of lost.
func TestControlHandoffAnswerBeforeAck(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	done := make(chan error, 1)
	go func() {
		_, err := srv.Handoff(context.Background(), 32, "hof_2", "2fa", 5*time.Second)
		done <- err
	}()
	frame := readMsg(t, conn, 3*time.Second)
	writeMsg(t, conn, Message{Type: MsgHandoffComplete, HandoffID: "hof_2"})
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: frame.ID, OK: &ok})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Handoff: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Handoff did not return")
	}
}

// TestControlHandoffCancelled: taking the tab back is a resolved handoff with
// cancelled set, not an error.
func TestControlHandoffCancelled(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	type outcome struct {
		cancelled bool
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		cancelled, err := srv.Handoff(context.Background(), 33, "hof_3", "payment", 5*time.Second)
		done <- outcome{cancelled, err}
	}()
	frame := readMsg(t, conn, 3*time.Second)
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: frame.ID, OK: &ok})
	writeMsg(t, conn, Message{Type: MsgHandoffComplete, HandoffID: "hof_3", Cancelled: true})
	select {
	case out := <-done:
		if out.err != nil || !out.cancelled {
			t.Fatalf("Handoff = %+v", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Handoff did not return")
	}
}

// TestControlHandoffTimeout: no answer means the wait ends on its own.
func TestControlHandoffTimeout(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	done := make(chan error, 1)
	go func() {
		_, err := srv.Handoff(context.Background(), 34, "hof_4", "captcha", 150*time.Millisecond)
		done <- err
	}()
	frame := readMsg(t, conn, 3*time.Second)
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: frame.ID, OK: &ok})
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Handoff = %v, want DeadlineExceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Handoff did not return")
	}
}

// TestPageStatusReachesSink: the extension's mirror is routed to the control
// service, and a peer without the lane cannot inject it.
func TestPageStatusReachesSink(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	type seen struct {
		tab                            int
		state, owner, message, handoff string
	}
	got := make(chan seen, 1)
	srv.SubscribePageStatus(func(tabID int, state, owner, message, handoffID string) {
		got <- seen{tabID, state, owner, message, handoffID}
	})
	conn, _ := handshake(t, wsURL, st, FeatureControl)
	writeMsg(t, conn, Message{
		Type: MsgPageStatus, TabID: 41, State: "waiting", Owner: "session",
		Message: "log in", HandoffID: "hof_5",
	})
	select {
	case s := <-got:
		if s.tab != 41 || s.state != "waiting" || s.owner != "session" || s.handoff != "hof_5" {
			t.Fatalf("page.status = %+v", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("page.status did not reach the sink")
	}
}

// TestControlSessionRoundtrip drives the Controller seam the control package
// uses: a tab stays open across calls, actions correlate by id, and close ends
// it. This is the M1 shape, not the M0 one-shot round trip.
func TestControlSessionRoundtrip(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	type openOut struct {
		tabID int
		url   string
		err   error
	}
	opened := make(chan openOut, 1)
	go func() {
		id, u, err := srv.OpenTab(context.Background(), "http://localhost:7445/search")
		opened <- openOut{id, u, err}
	}()
	frame := readMsg(t, conn, 3*time.Second)
	if frame.Type != MsgControlOpen || frame.URL != "http://localhost:7445/search" {
		t.Fatalf("want control.open, got %+v", frame)
	}
	writeMsg(t, conn, Message{Type: MsgControlOpened, ID: frame.ID, TabID: 11, WindowID: 2, URL: frame.URL})
	out := <-opened
	if out.err != nil || out.tabID != 11 || out.url != frame.URL {
		t.Fatalf("OpenTab = %+v", out)
	}

	acted := make(chan struct {
		raw json.RawMessage
		err error
	}, 1)
	go func() {
		raw, err := srv.RunAction(context.Background(), 11, "click", json.RawMessage(`{"ref":"@1a2"}`))
		acted <- struct {
			raw json.RawMessage
			err error
		}{raw, err}
	}()
	act := readMsg(t, conn, 3*time.Second)
	if act.Type != MsgControlAct || act.TabID != 11 || act.Action != "click" || act.Ref != "@1a2" {
		t.Fatalf("want control.act click @1a2, got %+v", act)
	}
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: act.ID, OK: &ok, Result: json.RawMessage(`{"url":"http://localhost:7445/search","title":"Fixture"}`)})
	if got := <-acted; got.err != nil || string(got.raw) == "" {
		t.Fatalf("RunAction = %+v", got)
	}

	closed := make(chan error, 1)
	go func() { closed <- srv.CloseTab(context.Background(), 11, false) }()
	closeFrame := readMsg(t, conn, 3*time.Second)
	if closeFrame.Type != MsgControlClose || closeFrame.TabID != 11 || closeFrame.Release {
		t.Fatalf("want control.close tab 11, got %+v", closeFrame)
	}
	writeMsg(t, conn, Message{Type: MsgControlClosed, ID: closeFrame.ID, TabID: 11})
	if err := <-closed; err != nil {
		t.Fatalf("CloseTab: %v", err)
	}
}

// TestControlOpenCarriesSessionID: the extension titles a per-session tab group
// with the id the agent sees, so it has to ride control.open.
func TestControlOpenCarriesSessionID(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	done := make(chan error, 1)
	go func() {
		_, _, err := srv.OpenTabFor(context.Background(), "http://localhost:7445/search", "ctl_abc123")
		done <- err
	}()
	frame := readMsg(t, conn, 3*time.Second)
	if frame.Type != MsgControlOpen || frame.SessionID != "ctl_abc123" {
		t.Fatalf("want control.open with session_id ctl_abc123, got %+v", frame)
	}
	writeMsg(t, conn, Message{Type: MsgControlOpened, ID: frame.ID, TabID: 12, WindowID: 2, URL: frame.URL})
	if err := <-done; err != nil {
		t.Fatalf("OpenTabFor: %v", err)
	}
}

// TestControlSessionRefusal: a page refusal is a typed error the API can map
// to 400, while a transport failure stays a bridge error.
func TestControlSessionRefusal(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	done := make(chan error, 1)
	go func() {
		_, err := srv.RunAction(context.Background(), 4, "fill", json.RawMessage(`{"ref":"@1a1","text":"x"}`))
		done <- err
	}()
	frame := readMsg(t, conn, 3*time.Second)
	if frame.Type != MsgControlAct || frame.Text != "x" {
		t.Fatalf("want control.act fill with text, got %+v", frame)
	}
	no := false
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: frame.ID, OK: &no, Error: "refusing to type into a credential field", Code: "refused"})
	err := <-done
	var refusedErr *ControlRefusedError
	if !errors.As(err, &refusedErr) || !refusedErr.ActionRefused() {
		t.Fatalf("want ControlRefusedError, got %v", err)
	}
}

// TestControlSessionsDoNotSerialize: two sessions own two tabs, so an act on
// the second must reach the extension while the first is unanswered. A global
// control tab (or a global mutex) would hold it back.
func TestControlSessionsDoNotSerialize(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	openTab := func(tab int) {
		t.Helper()
		ch := make(chan error, 1)
		go func() {
			_, _, err := srv.OpenTab(context.Background(), fmt.Sprintf("http://localhost:7445/%d", tab))
			ch <- err
		}()
		frame := readMsg(t, conn, 3*time.Second)
		if frame.Type != MsgControlOpen {
			t.Fatalf("want control.open, got %+v", frame)
		}
		writeMsg(t, conn, Message{Type: MsgControlOpened, ID: frame.ID, TabID: tab, WindowID: 1, URL: frame.URL})
		if err := <-ch; err != nil {
			t.Fatalf("OpenTab: %v", err)
		}
	}
	openTab(21)
	openTab(22)

	act := func(tab int) chan error {
		ch := make(chan error, 1)
		go func() {
			_, err := srv.RunAction(context.Background(), tab, "text", nil)
			ch <- err
		}()
		return ch
	}
	first := act(21)
	frameA := readMsg(t, conn, 3*time.Second)
	second := act(22)
	// A is still unanswered: B must arrive anyway.
	frameB := readMsg(t, conn, 3*time.Second)
	if frameA.TabID != 21 || frameB.TabID != 22 {
		t.Fatalf("acts landed on the wrong tabs: %d then %d", frameA.TabID, frameB.TabID)
	}
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: frameB.ID, OK: &ok, Result: json.RawMessage(`{"text":"b"}`)})
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: frameA.ID, OK: &ok, Result: json.RawMessage(`{"text":"a"}`)})
	if err := <-first; err != nil {
		t.Fatalf("first act: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("second act: %v", err)
	}

	for _, tab := range []int{21, 22} {
		ch := make(chan error, 1)
		go func(tab int) { ch <- srv.CloseTab(context.Background(), tab, false) }(tab)
		frame := readMsg(t, conn, 3*time.Second)
		if frame.Type != MsgControlClose || frame.TabID != tab {
			t.Fatalf("want control.close for %d, got %+v", tab, frame)
		}
		writeMsg(t, conn, Message{Type: MsgControlClosed, ID: frame.ID, TabID: tab})
		if err := <-ch; err != nil {
			t.Fatalf("CloseTab: %v", err)
		}
	}
}

// TestControlEvalAudit: eval can bypass every other rule, so its audit line
// names the action and the origin, and never the expression or its value.
func TestControlEvalAudit(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	done := make(chan error, 1)
	go func() {
		_, err := srv.RunAction(context.Background(), 51, "eval",
			json.RawMessage(`{"text":"document.cookie","origin":"https://example.com"}`))
		done <- err
	}()
	frame := readMsg(t, conn, 3*time.Second)
	if frame.Type != MsgControlAct || frame.Action != "eval" || frame.Text != "document.cookie" {
		t.Fatalf("want control.act eval with the expression, got %+v", frame)
	}
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: frame.ID, OK: &ok,
		Result: json.RawMessage(`{"value":"\"session=abc\"","truncated":false}`)})
	if err := <-done; err != nil {
		t.Fatalf("RunAction: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(st.dir, "access.log.jsonl"))
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	var found *AuditEvent
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ev AuditEvent
		if json.Unmarshal([]byte(line), &ev) == nil && ev.Event == "control" && ev.Result == "eval" {
			found = &ev
		}
	}
	if found == nil || found.Origin != "https://example.com" {
		t.Fatalf("eval audit line = %+v, want the origin", found)
	}
	if strings.Contains(string(raw), "document.cookie") || strings.Contains(string(raw), "session=abc") {
		t.Fatal("the eval expression or its value leaked into the audit log")
	}
}
