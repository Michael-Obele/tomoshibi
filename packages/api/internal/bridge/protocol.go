// Package bridge implements the browser bridge: a loopback WebSocket that lets
// a paired browser extension fetch and drive pages inside the user's own
// signed-in browser, and hand the result back to the scraper.
//
// Security posture: loopback-only listeners, an origin allow-list on the
// upgrade (a web page in the user's own browser is a loopback peer), and a
// mutual-auth handshake so that neither side releases a secret to an
// unverified peer:
//
//	extension                          server
//	hello ──────────────────────────────▶
//	     ◀──────────── challenge {nonce, proof=HMAC(server_key,nonce)}
//	   (verify proof with the server_key saved at pairing; a squatter on the
//	    port cannot produce it, so the token is never released)
//	auth {token, nonce} ────────────────▶
//	     ◀──────────── status {paired:true}
//
// Unpaired clients instead get pair.required {nonce} and answer with
// pair {code, nonce}; the reply carries the new server_key plus a proof keyed
// by the pairing code the user just typed, so a fake server cannot hand the
// extension a token it cannot verify.
package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Michael-Obele/tomoshibi/internal/domain"
)

// ProtocolVersion is the wire version. The extension pins it and refuses a
// mismatch; bump it on any breaking change to Message.
const ProtocolVersion = 1

// MaxMessageBytes caps one inbound frame. The numbers have to compose: the
// extension caps HTML at 8 MB and text at 2 MB, and a full-page PNG arrives as
// base64 (four bytes per three, plus JSON escaping). 24 MiB leaves that
// combination room, while still refusing a frame that would let one fetch
// exhaust a small host (multi-scrape runs 5 fetches concurrently). A frame over
// the limit closes the socket, so the extension also refuses to send an
// oversized screenshot and says so instead.
const MaxMessageBytes = 24 << 20

// Message types.
const (
	MsgHello        = "hello"
	MsgChallenge    = "challenge"
	MsgAuth         = "auth"
	MsgPairRequired = "pair.required"
	MsgPair         = "pair"
	MsgPairOK       = "pair.ok"
	MsgFetch        = "fetch"
	MsgFetchResult  = "fetch.result"
	MsgCancel       = "cancel"
	MsgStatus       = "status"
	MsgPing         = "ping"
	MsgPong         = "pong"
	MsgError        = "error"

	// Control lane (M0). Additive frames: an old peer never sees them.
	MsgControlOpen   = "control.open"
	MsgControlOpened = "control.opened"
	MsgControlCDP    = "control.cdp"
	MsgControlAct    = "control.act"
	MsgControlResult = "control.result"
	MsgControlClose  = "control.close"
	MsgControlClosed = "control.closed"
	// MsgControlEvent is an unsolicited CDP event for a control tab (M2). It is
	// not a reply: it carries tab_id, method and params, never an id.
	MsgControlEvent = "control.event"
	// Handoff frames (M3a): the card request, the human's answer, and the
	// extension's mirror of the in-page state. handoff.complete is keyed by
	// handoff_id, not by the control.handoff request id.
	MsgControlHandoff  = "control.handoff"
	MsgHandoffComplete = "handoff.complete"
	MsgPageStatus      = "page.status"
)

// FeatureControl is the control lane capability, advertised by the extension
// in hello and echoed back in status only when both sides have it.
const FeatureControl = "control"

// Error codes carried in Message.Code.
const (
	CodeProtocolMismatch = "protocol-mismatch"
	CodePairFailed       = "pair-failed"
	CodePairLocked       = "pair-locked"
	CodeRefused          = "refused"
	CodeUnsupported      = "unsupported"
)

// Fetcher errors surfaced to the scraper. They are deliberately user-facing:
// the message is what an agent author sees when the bridge is not ready.
var (
	ErrOffline  = errors.New("bridge: no browser connected (install the bridge extension and pair it)")
	ErrUnpaired = errors.New("bridge: the connected browser is not paired")
	ErrTimeout  = errors.New("bridge: the browser did not answer in time")
	// ErrDisconnected means the socket went away mid-fetch, which is not the
	// same as a slow page: the caller should retry rather than raise a timeout.
	ErrDisconnected = errors.New("bridge: the browser disconnected mid-fetch")
	// ErrUnsupported means the connected extension did not advertise the
	// control feature, so the lane is not legal on this connection.
	ErrUnsupported = errors.New("bridge: the connected browser does not support the control lane")
)

// ConsentRequiredError is the refusal returned when a bridge request names an
// origin the user has not allowed. It is a gate, not a failure: the caller can
// show the origin to the human and retry once it is allowed.
type ConsentRequiredError struct{ Origin string }

func (e *ConsentRequiredError) Error() string {
	return fmt.Sprintf(
		"bridge: origin %s is not allowed yet; run `tomoshibi bridge allow %s` and retry (or POST with the same body after allowing it)",
		e.Origin, e.Origin,
	)
}

// Action is one page interaction the extension performs, in order, inside the
// pinned tab before the page is read back.
type Action struct {
	Type     string `json:"type"` // wait_selector|wait_ms|scroll_to_bottom|scroll_by|click|type|press|navigate|evaluate|wait_for_function
	Selector string `json:"selector,omitempty"`
	Text     string `json:"text,omitempty"`
	Key      string `json:"key,omitempty"`
	URL      string `json:"url,omitempty"`
	Script   string `json:"script,omitempty"`
	Ms       int    `json:"ms,omitempty"`
	Px       int    `json:"px,omitempty"`
}

// ActionResult is the extension's report for one action.
type ActionResult struct {
	Type  string `json:"type"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// FetchRequest asks the browser to load a URL, run actions, and read it back.
type FetchRequest struct {
	URL          string   `json:"url"`
	Actions      []Action `json:"actions,omitempty"`
	WaitSelector string   `json:"wait_selector,omitempty"`
	SettleMS     int      `json:"settle_ms,omitempty"`
	TimeoutMS    int      `json:"timeout_ms,omitempty"`
	Screenshot   bool     `json:"screenshot,omitempty"`
	FullPage     bool     `json:"full_page,omitempty"`
	IO           string   `json:"io,omitempty"` // scripting (default) | turbo
	AutoWalls    bool     `json:"auto_walls,omitempty"`

	// Named built-ins (D33). A closed vocabulary: nothing here is caller JS, so
	// a signed-in tab never executes code an agent supplied.
	Settle        *domain.SettleOptions        `json:"settle,omitempty"`
	ScrollCollect *domain.ScrollCollectOptions `json:"scroll_collect,omitempty"`
	PageTree      string                       `json:"page_tree,omitempty"` // dom | ax | both
	PageTreeOpts  *domain.PageTreeOptions      `json:"page_tree_options,omitempty"`
	Motion        bool                         `json:"motion,omitempty"`

	// Recipe metadata travels for the audit log only; the extension does not
	// interpret it, and the API marks the page as untrusted in the response.
	Recipe string `json:"recipe,omitempty"`
	Lane   string `json:"lane,omitempty"`
}

// FetchResult is what the browser observed.
type FetchResult struct {
	// Status is ok, awaiting-human, blocked, or error.
	Status        string         `json:"status"`
	FinalURL      string         `json:"final_url,omitempty"`
	Title         string         `json:"title,omitempty"`
	Text          string         `json:"text,omitempty"`
	HTML          string         `json:"html,omitempty"`
	HTMLTruncated bool           `json:"html_truncated,omitempty"`
	ScreenshotB64 string         `json:"screenshot_b64,omitempty"`
	Markers       []string       `json:"markers,omitempty"`
	ActionsRun    []ActionResult `json:"actions_run,omitempty"`
	TabID         int            `json:"tab_id,omitempty"`
	IO            string         `json:"io,omitempty"`
	HTTPStatus    int            `json:"http_status,omitempty"`
	Error         string         `json:"error,omitempty"`
	Ms            int64          `json:"ms,omitempty"`

	// What the named built-ins produced. SettledMS is -1 when settle was not
	// requested; the rest are absent unless asked for.
	SettledMS int64                 `json:"settled_ms,omitempty"`
	Tree      *domain.PageNode      `json:"tree,omitempty"`
	Motion    *domain.MotionReport  `json:"motion,omitempty"`
	Collected *domain.ScrollHarvest `json:"collected,omitempty"`
}

// ControlRequest is one control-lane round trip: open a tab, run raw CDP
// commands in order, then close it. The caller is trusted Go code, so this is
// the same trust model as the turbo `evaluate` action, only without a browser
// session in between.
type ControlRequest struct {
	URL      string
	CDP      []ControlCommand
	KeepOpen bool          // leave the tab open on close (release)
	Timeout  time.Duration // zero means the default
}

// ControlCommand is one CDP method and its JSON params.
type ControlCommand struct {
	Method string
	Params json.RawMessage
}

// ControlResult is what the round trip observed before the tab closed.
type ControlResult struct {
	TabID    int
	WindowID int
	URL      string
	Results  []json.RawMessage // one CDP result per command, in order
}

// ControlRefusedError means the page (or the credential guard) refused an
// action, as opposed to the browser being gone. ActionRefused is structural so
// the control package can classify it without the bridge importing control.
type ControlRefusedError struct {
	Action string
	Reason string
}

func (e *ControlRefusedError) Error() string { return e.Reason }

func (e *ControlRefusedError) ActionRefused() bool { return true }

// Message is the single envelope for every frame in both directions. One
// struct with omitempty keeps the protocol debuggable with a plain JSON dump.
type Message struct {
	Type     string `json:"type"`
	ID       string `json:"id,omitempty"`
	Protocol int    `json:"protocol,omitempty"`

	// hello / pair / auth
	Browser string `json:"browser,omitempty"`
	Version string `json:"version,omitempty"`
	Token   string `json:"token,omitempty"`
	// Features is what a peer can do (hello) and what both sides agreed on
	// (status). Optional on the wire, so an old peer's frame is unchanged.
	Features []string `json:"features,omitempty"`
	// Code is the pairing code in a pair frame and the error code in an error
	// frame; Type disambiguates.
	Code string `json:"code,omitempty"`
	// Nonce and Proof carry the mutual-auth handshake (see the package doc).
	Nonce     string `json:"nonce,omitempty"`
	Proof     string `json:"proof,omitempty"`
	ServerKey string `json:"server_key,omitempty"`

	// status
	Paired   bool `json:"paired,omitempty"`
	Paused   bool `json:"paused,omitempty"`
	TabCount int  `json:"tab_count,omitempty"`
	// Allowed is the origin allowlist, sent with status so the popup can show
	// what the server is permitted to ask for.
	Allowed []string `json:"allowed,omitempty"`

	// fetch
	URL          string   `json:"url,omitempty"`
	Actions      []Action `json:"actions,omitempty"`
	WaitSelector string   `json:"wait_selector,omitempty"`
	SettleMS     int      `json:"settle_ms,omitempty"`
	TimeoutMS    int      `json:"timeout_ms,omitempty"`
	Screenshot   bool     `json:"screenshot,omitempty"`
	FullPage     bool     `json:"full_page,omitempty"`
	IO           string   `json:"io,omitempty"`
	Recipe       string   `json:"recipe,omitempty"`
	Lane         string   `json:"lane,omitempty"`
	AutoWalls    bool     `json:"auto_walls,omitempty"`

	// fetch.result
	Status        string         `json:"status,omitempty"`
	FinalURL      string         `json:"final_url,omitempty"`
	Title         string         `json:"title,omitempty"`
	Text          string         `json:"text,omitempty"`
	HTML          string         `json:"html,omitempty"`
	HTMLTruncated bool           `json:"html_truncated,omitempty"`
	ScreenshotB64 string         `json:"screenshot_b64,omitempty"`
	Markers       []string       `json:"markers,omitempty"`
	ActionsRun    []ActionResult `json:"actions_run,omitempty"`
	HTTPStatus    int            `json:"http_status,omitempty"`
	Ms            int64          `json:"ms,omitempty"`

	// control lane (M0): open -> opened, cdp -> result, close -> closed
	TabID    int `json:"tab_id,omitempty"`
	WindowID int `json:"window_id,omitempty"`
	// SessionID labels a control.open with the Go session id, so the extension
	// can name a per-session tab group. Optional: the M0 one-shot path opens
	// without a session.
	SessionID string          `json:"session_id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	KeepOpen  bool            `json:"keep_open,omitempty"`
	Release   bool            `json:"release,omitempty"`
	// control.act (M1): one named action and its arguments.
	Action   string `json:"action,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Selector string `json:"selector,omitempty"`
	Key      string `json:"key,omitempty"`
	Px       int    `json:"px,omitempty"`
	// control.act (M2): the CDP-only powers. Accept is a pointer so an
	// explicit false survives omitempty; an emulate with every field zero
	// resets, which is why none of them carry a non-zero default.
	Accept            *bool    `json:"accept,omitempty"`
	Files             []string `json:"files,omitempty"`
	Width             int      `json:"width,omitempty"`
	Height            int      `json:"height,omitempty"`
	ColorScheme       string   `json:"color_scheme,omitempty"`
	DeviceScaleFactor float64  `json:"device_scale_factor,omitempty"`
	// OK is a pointer so control.result can say false; a plain bool with
	// omitempty would drop the field exactly when it matters.
	OK     *bool           `json:"ok,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`

	// Handoff (M3a). HandoffID keys control.handoff and its later
	// handoff.complete; Cancelled means the human took the tab back. State and
	// Owner are the page.status mirror (attached|running|waiting, session|user).
	HandoffID string `json:"handoff_id,omitempty"`
	Cancelled bool   `json:"cancelled,omitempty"`
	State     string `json:"state,omitempty"`
	Owner     string `json:"owner,omitempty"`

	// Message is the human-readable detail on an error frame.
	Message string `json:"message,omitempty"`
}

// AuditEvent is one line in access.log.jsonl: what was read, as whom, when.
type AuditEvent struct {
	TS      string `json:"ts"`
	Event   string `json:"event"` // pair | fetch | control | refuse
	Device  string `json:"device,omitempty"`
	Recipe  string `json:"recipe,omitempty"`
	Lane    string `json:"lane,omitempty"`
	IO      string `json:"io,omitempty"`
	Origin  string `json:"origin,omitempty"`
	Actions int    `json:"actions,omitempty"`
	// Pages is how many pages the run read. The bridge fetches one at a time,
	// so it is 1 today; the field exists because the log is the record of what
	// was read, and a page budget has to be countable from it.
	Pages  int    `json:"pages,omitempty"`
	Result string `json:"result,omitempty"`
	Ms     int64  `json:"ms,omitempty"`
	Note   string `json:"note,omitempty"`
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }
