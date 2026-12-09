// Package control owns the session-based browser control lane: one session
// per tab, a narrow Controller seam to the bridge, and a closed action
// vocabulary. The bridge satisfies Controller without importing this package.
package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// State is what a session is doing right now. waiting means a handoff card is
// up and the tab belongs to the human until it resolves.
type State string

const (
	StateIdle    State = "idle"
	StateRunning State = "running"
	StateWaiting State = "waiting"
)

// IOLayer names the lane a session runs on. Only the scripting lane is wired
// in this milestone.
const (
	IOScripting = "scripting"
	IOTurbo     = "turbo"
)

// Session is one open tab owned by the control lane.
type Session struct {
	ID         string    `json:"id"`
	TabID      int       `json:"tab_id"`
	URL        string    `json:"url"`
	Title      string    `json:"title"`
	Origin     string    `json:"origin"`
	State      State     `json:"state"`
	IO         string    `json:"io"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	// PendingHandoff is the handoff id the tab is waiting on, empty otherwise.
	PendingHandoff string `json:"pending_handoff,omitempty"`

	// KeepOpen is per-session policy, not part of the wire object: it decides
	// whether the tab is released instead of closed when the session ends.
	KeepOpen bool `json:"-"`
}

// Ref is one actionable node a snapshot named, so an action can target it
// without the caller inventing a selector.
type Ref struct {
	Ref     string `json:"ref"`
	Role    string `json:"role"`
	Name    string `json:"name"`
	Tag     string `json:"tag"`
	Visible bool   `json:"visible"`
}

// Snapshot is the agent's eyes: a compact outline plus the refs it assigned.
type Snapshot struct {
	URL       string `json:"url"`
	Title     string `json:"title"`
	Outline   string `json:"outline"`
	Refs      []Ref  `json:"refs"`
	RefCount  int    `json:"ref_count"`
	Truncated bool   `json:"truncated"`
}

// Action is one interaction in the closed vocabulary. Nothing here is caller
// JavaScript: the extension ships each action as a fixed page function or a
// fixed CDP call.
type Action struct {
	Action   string `json:"action"`
	Ref      string `json:"ref,omitempty"`
	Selector string `json:"selector,omitempty"`
	Text     string `json:"text,omitempty"`
	Key      string `json:"key,omitempty"`
	Px       int    `json:"px,omitempty"`
	Ms       int    `json:"ms,omitempty"`
	// Origin is where the session's tab is, for the audit line. Filled by the
	// service; the extension never reads it.
	Origin string `json:"origin,omitempty"`

	// CDP-only powers (turbo lane).
	FullPage          bool     `json:"full_page,omitempty"`
	Accept            *bool    `json:"accept,omitempty"`
	Files             []string `json:"files,omitempty"`
	Width             int      `json:"width,omitempty"`
	Height            int      `json:"height,omitempty"`
	ColorScheme       string   `json:"color_scheme,omitempty"`
	DeviceScaleFactor float64  `json:"device_scale_factor,omitempty"`
}

// actionNames is the vocabulary this build accepts. A name that is not here is
// refused before anything reaches the browser.
var actionNames = map[string]bool{
	"snapshot":      true,
	"click":         true,
	"fill":          true,
	"type":          true,
	"press":         true,
	"scroll":        true,
	"wait":          true,
	"text":          true,
	"screenshot":    true,
	"network.start": true,
	"network.stop":  true,
	"console.start": true,
	"console.stop":  true,
	"dialog":        true,
	"upload":        true,
	"emulate":       true,
}

// Limits is the public shape of the session budget.
type Limits struct {
	MaxSessions    int `json:"max_sessions"`
	IdleMinutes    int `json:"idle_minutes"`
	HandoffSeconds int `json:"handoff_seconds"`
}

// Status is the GET /v1/control payload.
type Status struct {
	Enabled            bool      `json:"enabled"`
	ExtensionConnected bool      `json:"extension_connected"`
	Sessions           []Session `json:"sessions"`
	Limits             Limits    `json:"limits"`
}

// Errors a handler maps to a stable HTTP code.
var (
	ErrOffline  = errors.New("control: no browser extension is connected")
	ErrNotFound = errors.New("control: session not found")
	ErrLimit    = errors.New("control: too many control sessions")
	// The handoff errors are distinct outcomes, not failures to retry blindly:
	// busy is "someone is already waiting", timeout is "the human did not
	// answer", cancelled is "the session closed under the call".
	ErrHandoffBusy      = errors.New("control: a handoff is already pending on this session")
	ErrHandoffTimeout   = errors.New("control: the human did not answer before the handoff timeout")
	ErrHandoffCancelled = errors.New("control: the session closed while waiting for the human")
)

// HandoffResult is the 200 body of a resolved handoff. Cancelled means the
// human took the tab back instead of continuing.
type HandoffResult struct {
	Resolved  bool `json:"resolved"`
	Cancelled bool `json:"cancelled,omitempty"`
}

// ConsentRequiredError means the origin is not on the bridge allowlist yet.
// It is a gate, not a failure: the caller can show the origin to the human and
// retry once it is allowed.
type ConsentRequiredError struct{ Origin string }

func (e *ConsentRequiredError) Error() string {
	return fmt.Sprintf("control: origin %s is not allowed yet; run `tomoshibi bridge allow %s` and retry", e.Origin, e.Origin)
}

// ActionError is the page refusing an action (a stale ref, a credential
// field), as opposed to the browser being gone.
type ActionError struct {
	Action string
	Reason string
}

func (e *ActionError) Error() string {
	return fmt.Sprintf("control: %s refused: %s", e.Action, e.Reason)
}

// InvalidRequestError is a malformed request the handler should answer 400.
type InvalidRequestError struct{ Reason string }

func (e *InvalidRequestError) Error() string { return "control: " + e.Reason }

// RefusedError is implemented by controller errors that mean "the page refused
// this action". The structural interface keeps the bridge from importing this
// package just to share an error type.
type RefusedError interface {
	error
	ActionRefused() bool
}

// Controller is the narrow seam control needs from the browser lane. The
// bridge server satisfies it with stdlib-only signatures: open a tab, run one
// named action in it, close or release it.
type Controller interface {
	OpenTab(ctx context.Context, url string) (tabID int, tabURL string, err error)
	RunAction(ctx context.Context, tabID int, action string, params json.RawMessage) (json.RawMessage, error)
	CloseTab(ctx context.Context, tabID int, release bool) error
}

// SessionOpener is an optional capability: a controller that can label the tab
// it opens with the session id (the extension uses it for per-session groups).
// Plain OpenTab stays the fallback.
type SessionOpener interface {
	OpenTabFor(ctx context.Context, url, sessionID string) (tabID int, tabURL string, err error)
}

// Connector is an optional capability: whether a browser is attached at all.
type Connector interface {
	ExtensionConnected() bool
}

// OriginGate is an optional capability: the bridge's origin allowlist.
type OriginGate interface {
	AllowsOrigin(origin string) bool
}

// HandoffController is an optional capability: show the card in a tab and
// block until the human continues, takes the tab back or the wait ends.
type HandoffController interface {
	Handoff(ctx context.Context, tabID int, handoffID, message string, timeout time.Duration) (cancelled bool, err error)
}

// StatusReporter is an optional capability: the browser mirrors the in-page
// state (attached|running|waiting) and who owns the tab (session|user).
type StatusReporter interface {
	SubscribePageStatus(sink func(tabID int, state, owner, message, handoffID string))
}
