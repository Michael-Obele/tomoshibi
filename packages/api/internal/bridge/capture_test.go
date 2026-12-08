package bridge

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestNetworkCaptureLivesInTheServer drives the whole passive capture path:
// events arrive on the socket, the body is fetched by the worker through
// control.cdp (never from the event handler), and the read returns a flat
// response with a redacted URL.
func TestNetworkCaptureLivesInTheServer(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	started := make(chan error, 1)
	go func() { started <- srv.StartNetworkCapture(context.Background(), 9) }()
	enable := readMsg(t, conn, 3*time.Second)
	if enable.Type != MsgControlCDP || enable.Method != "Network.enable" || enable.TabID != 9 {
		t.Fatalf("want control.cdp Network.enable on tab 9, got %+v", enable)
	}
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: enable.ID, OK: &ok})
	if err := <-started; err != nil {
		t.Fatalf("StartNetworkCapture: %v", err)
	}

	writeMsg(t, conn, Message{Type: MsgControlEvent, TabID: 9, Method: "Network.requestWillBeSent",
		Params: json.RawMessage(`{"requestId":"R1","type":"XHR","request":{"url":"http://localhost:7445/api?token=secret","method":"GET"}}`)})
	writeMsg(t, conn, Message{Type: MsgControlEvent, TabID: 9, Method: "Network.responseReceived",
		Params: json.RawMessage(`{"requestId":"R1","type":"XHR","response":{"url":"http://localhost:7445/api?token=secret","status":200,"mimeType":"application/json","encodedDataLength":11}}`)})
	writeMsg(t, conn, Message{Type: MsgControlEvent, TabID: 9, Method: "Network.loadingFinished",
		Params: json.RawMessage(`{"requestId":"R1","encodedDataLength":11}`)})

	body := readMsg(t, conn, 3*time.Second)
	if body.Type != MsgControlCDP || body.Method != "Network.getResponseBody" || !strings.Contains(string(body.Params), `"R1"`) {
		t.Fatalf("want control.cdp Network.getResponseBody for R1, got %+v", body)
	}
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: body.ID, OK: &ok,
		Result: json.RawMessage(`{"body":"{\"ok\":true}","base64Encoded":false}`)})

	var raw json.RawMessage
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ = srv.NetworkCapture(9)
		var got NetworkCapture
		if json.Unmarshal(raw, &got) == nil && len(got.Responses) == 1 {
			r := got.Responses[0]
			u, err := url.Parse(r.URL)
			if err != nil || u.Query().Get("token") != "[redacted]" || strings.Contains(r.URL, "secret") {
				t.Fatalf("credential query parameter was not redacted: %q", r.URL)
			}
			if r.Status != 200 || r.Body != `{"ok":true}` || r.Method != "GET" {
				t.Fatalf("bad captured response: %+v", r)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	stopped := make(chan error, 1)
	go func() { stopped <- srv.StopNetworkCapture(context.Background(), 9) }()
	disable := readMsg(t, conn, 3*time.Second)
	if disable.Type != MsgControlCDP || disable.Method != "Network.disable" {
		t.Fatalf("want Network.disable, got %+v", disable)
	}
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: disable.ID, OK: &ok})
	if err := <-stopped; err != nil {
		t.Fatalf("StopNetworkCapture: %v", err)
	}
}

// TestNetworkCaptureSkipsNonData sends a document response: no body is fetched
// and nothing is recorded, so a page load cannot fill the buffer.
func TestNetworkCaptureSkipsNonData(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	started := make(chan error, 1)
	go func() { started <- srv.StartNetworkCapture(context.Background(), 9) }()
	enable := readMsg(t, conn, 3*time.Second)
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: enable.ID, OK: &ok})
	if err := <-started; err != nil {
		t.Fatal(err)
	}

	writeMsg(t, conn, Message{Type: MsgControlEvent, TabID: 9, Method: "Network.requestWillBeSent",
		Params: json.RawMessage(`{"requestId":"D1","type":"Document","request":{"url":"http://localhost:7445/","method":"GET"}}`)})
	writeMsg(t, conn, Message{Type: MsgControlEvent, TabID: 9, Method: "Network.responseReceived",
		Params: json.RawMessage(`{"requestId":"D1","type":"Document","response":{"url":"http://localhost:7445/","status":200,"mimeType":"text/html","encodedDataLength":100}}`)})
	writeMsg(t, conn, Message{Type: MsgControlEvent, TabID: 9, Method: "Network.loadingFinished",
		Params: json.RawMessage(`{"requestId":"D1","encodedDataLength":100}`)})

	if raw, _ := srv.NetworkCapture(9); !strings.Contains(string(raw), `"responses":[]`) {
		t.Fatalf("a document was captured: %s", raw)
	}
}

// TestConsoleCapture records console calls and uncaught exceptions with the
// TS the page reported.
func TestConsoleCapture(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	started := make(chan error, 1)
	go func() { started <- srv.StartConsoleCapture(context.Background(), 9) }()
	enable := readMsg(t, conn, 3*time.Second)
	if enable.Method != "Runtime.enable" {
		t.Fatalf("want Runtime.enable, got %+v", enable)
	}
	ok := true
	writeMsg(t, conn, Message{Type: MsgControlResult, ID: enable.ID, OK: &ok})
	if err := <-started; err != nil {
		t.Fatal(err)
	}

	writeMsg(t, conn, Message{Type: MsgControlEvent, TabID: 9, Method: "Runtime.consoleAPICalled",
		Params: json.RawMessage(`{"type":"log","timestamp":1234.5,"args":[{"type":"string","value":"hello"},{"type":"number","value":42}]}`)})
	writeMsg(t, conn, Message{Type: MsgControlEvent, TabID: 9, Method: "Runtime.exceptionThrown",
		Params: json.RawMessage(`{"exceptionDetails":{"text":"Uncaught","timestamp":2,"exception":{"description":"Error: boom"}}}`)})

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := srv.ConsoleCapture(9)
		var got ConsoleCapture
		if json.Unmarshal(raw, &got) == nil && len(got.Entries) == 2 {
			if got.Entries[0].Text != "hello 42" || got.Entries[0].TS != 1234500 || got.Entries[0].Level != "log" {
				t.Fatalf("bad console entry: %+v", got.Entries[0])
			}
			if got.Entries[1].Level != "error" || !strings.Contains(got.Entries[1].Text, "boom") {
				t.Fatalf("bad exception entry: %+v", got.Entries[1])
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("console entries never arrived")
}

// TestControlEventDeliversDialogToSink proves the event path the waiting state
// rides on: a Page dialog event reaches the subscriber, a Runtime event the
// session did not ask about does not need a capture to exist.
func TestControlEventDeliversDialogToSink(t *testing.T) {
	srv, st, wsURL := newTestServer(t)
	conn, _ := handshake(t, wsURL, st, FeatureControl)

	got := make(chan string, 1)
	srv.SubscribeControlEvents(func(_ int, method string, _ json.RawMessage) {
		select {
		case got <- method:
		default:
		}
	})
	writeMsg(t, conn, Message{Type: MsgControlEvent, TabID: 3, Method: "Page.javascriptDialogOpening", Params: json.RawMessage(`{"type":"confirm"}`)})
	select {
	case method := <-got:
		if method != "Page.javascriptDialogOpening" {
			t.Fatalf("sink got %q", method)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dialog event never reached the sink")
	}
}
