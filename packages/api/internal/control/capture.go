package control

import (
	"context"
	"encoding/json"
)

// NetworkResponse is one captured XHR/fetch response. The shape follows ADR
// 0001: flat records, raw body strings, and never headers or cookies.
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

// NetworkCapture is the GET /v1/control/sessions/:id/network payload.
type NetworkCapture struct {
	Responses []NetworkResponse `json:"responses"`
	Truncated bool              `json:"truncated,omitempty"`
	Dropped   int               `json:"dropped,omitempty"`
}

// ConsoleEntry is one console call or uncaught exception. TS is Unix
// milliseconds, as the page reported it.
type ConsoleEntry struct {
	Level string `json:"level"`
	Text  string `json:"text"`
	TS    int64  `json:"ts"`
}

// ConsoleCapture is the GET /v1/control/sessions/:id/console payload.
type ConsoleCapture struct {
	Entries   []ConsoleEntry `json:"entries"`
	Truncated bool           `json:"truncated,omitempty"`
}

// NetworkCapturer is the optional browser capability behind network capture.
// Reads return raw JSON so the bridge can satisfy it with its own types and
// never import this package (the same structural seam as RefusedError).
type NetworkCapturer interface {
	StartNetworkCapture(ctx context.Context, tabID int) error
	StopNetworkCapture(ctx context.Context, tabID int) error
	NetworkCapture(tabID int) (json.RawMessage, error)
}

// ConsoleCapturer is the optional browser capability behind console capture.
type ConsoleCapturer interface {
	StartConsoleCapture(ctx context.Context, tabID int) error
	StopConsoleCapture(ctx context.Context, tabID int) error
	ConsoleCapture(tabID int) (json.RawMessage, error)
}

// EventSubscriber is an optional capability: the browser lane can push CDP
// events (an open dialog today) to whoever owns session state. The callback
// uses stdlib types only, so the bridge stays independent of this package.
type EventSubscriber interface {
	SubscribeControlEvents(sink func(tabID int, method string, params json.RawMessage))
}
