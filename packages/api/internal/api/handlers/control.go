package handlers

import (
	"errors"
	"net/http"
	"time"

	"github.com/Michael-Obele/tomoshibi/internal/control"
	"github.com/gin-gonic/gin"
)

// ControlHandler exposes the interactive control lane over HTTP. The session
// state lives in the control service; this file only maps wire shapes and
// errors to status codes.
type ControlHandler struct {
	svc    *control.Service
	limits control.Limits
}

// NewControlHandler builds the handler. A nil service (bridge disabled) is
// not an error: status reports enabled=false and everything else answers 503.
func NewControlHandler(svc *control.Service, limits control.Limits) *ControlHandler {
	return &ControlHandler{svc: svc, limits: limits}
}

// ControlOpenRequest is the body of POST /v1/control/sessions.
type ControlOpenRequest struct {
	URL      string `json:"url"`
	KeepOpen bool   `json:"keep_open"`
}

// ControlActRequest is the body of POST /v1/control/sessions/:id/act.
type ControlActRequest struct {
	Action   string `json:"action"`
	Ref      string `json:"ref"`
	Selector string `json:"selector"`
	Text     string `json:"text"`
	Key      string `json:"key"`
	Px       int    `json:"px"`
	Ms       int    `json:"ms"`

	// CDP-only powers (M2).
	FullPage          bool     `json:"full_page"`
	Accept            *bool    `json:"accept"`
	Files             []string `json:"files"`
	Width             int      `json:"width"`
	Height            int      `json:"height"`
	ColorScheme       string   `json:"color_scheme"`
	DeviceScaleFactor float64  `json:"device_scale_factor"`
}

// ControlCloseRequest is the optional body of DELETE.
type ControlCloseRequest struct {
	Release bool `json:"release"`
}

// ControlScreenshotRequest is the optional body of POST .../screenshot.
type ControlScreenshotRequest struct {
	FullPage bool `json:"full_page"`
}

// ControlCaptureRequest is the body of POST .../network and .../console.
type ControlCaptureRequest struct {
	Op string `json:"op"`
}

// ControlHandoffRequest is the body of POST .../handoff. timeout_ms is
// optional; the server's CONTROL_HANDOFF_TIMEOUT fills the gap.
type ControlHandoffRequest struct {
	Message   string `json:"message"`
	TimeoutMS int    `json:"timeout_ms"`
}

// Status godoc
// @Summary      Control lane status
// @Description  Reports whether the control lane is enabled, whether a browser is attached, the open sessions and the configured limits.
// @Tags         control
// @Produce      json
// @Success      200  {object}  control.Status
// @Router       /control [get]
func (h *ControlHandler) Status(c *gin.Context) {
	if h.svc == nil {
		c.JSON(http.StatusOK, control.Status{
			Enabled: false, Sessions: []control.Session{}, Limits: h.limits,
		})
		return
	}
	c.JSON(http.StatusOK, h.svc.Status())
}

// Open godoc
// @Summary      Open a control session
// @Description  Opens a background tab at url (must be on the bridge allowlist) and returns the session plus its first snapshot.
// @Tags         control
// @Accept       json
// @Produce      json
// @Param        body  body      ControlOpenRequest  true  "URL and optional keep_open"
// @Success      200   {object}  map[string]interface{}
// @Router       /control/sessions [post]
func (h *ControlHandler) Open(c *gin.Context) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	var req ControlOpenRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err.Error())
		return
	}
	sess, snap, err := h.svc.Open(c.Request.Context(), req.URL, req.KeepOpen)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"session": sess, "snapshot": snap})
}

// List godoc
// @Summary      List control sessions
// @Tags         control
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Router       /control/sessions [get]
func (h *ControlHandler) List(c *gin.Context) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	c.JSON(http.StatusOK, gin.H{"sessions": h.svc.List()})
}

// Get godoc
// @Summary      One control session
// @Tags         control
// @Produce      json
// @Param        id  path  string  true  "Session id"
// @Success      200  {object}  map[string]interface{}
// @Router       /control/sessions/{id} [get]
func (h *ControlHandler) Get(c *gin.Context) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	sess, err := h.svc.Get(c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"session": sess})
}

// Act godoc
// @Summary      Run one action in a control session
// @Description  Closed vocabulary: snapshot, click, fill, type, press, scroll, wait, text, screenshot, network/console capture, dialog, upload, emulate. eval runs only when CONTROL_ALLOW_EVAL is on. fill/type refuse credential fields.
// @Tags         control
// @Accept       json
// @Produce      json
// @Param        id    path  string             true  "Session id"
// @Param        body  body  ControlActRequest  true  "Action and arguments"
// @Success      200   {object}  map[string]interface{}
// @Router       /control/sessions/{id}/act [post]
func (h *ControlHandler) Act(c *gin.Context) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	var req ControlActRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err.Error())
		return
	}
	raw, err := h.svc.Act(c.Request.Context(), c.Param("id"), control.Action{
		Action: req.Action, Ref: req.Ref, Selector: req.Selector,
		Text: req.Text, Key: req.Key, Px: req.Px, Ms: req.Ms,
		FullPage: req.FullPage, Accept: req.Accept, Files: req.Files,
		Width: req.Width, Height: req.Height, ColorScheme: req.ColorScheme,
		DeviceScaleFactor: req.DeviceScaleFactor,
	})
	if err != nil {
		h.failAction(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "action": req.Action, "result": raw})
}

// Handoff godoc
// @Summary      Ask the human in the tab and wait
// @Description  Shows a card in the session's tab and blocks until the human presses Continue, takes the tab back, the timeout expires (408) or the session closes (409).
// @Tags         control
// @Accept       json
// @Produce      json
// @Param        id    path  string                 true  "Session id"
// @Param        body  body  ControlHandoffRequest  true  "Message and optional timeout_ms"
// @Success      200   {object}  control.HandoffResult
// @Router       /control/sessions/{id}/handoff [post]
func (h *ControlHandler) Handoff(c *gin.Context) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	var req ControlHandoffRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err.Error())
		return
	}
	timeout := time.Duration(req.TimeoutMS) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(h.limits.HandoffSeconds) * time.Second
	}
	res, err := h.svc.Handoff(c.Request.Context(), c.Param("id"), req.Message, timeout)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

// Screenshot godoc
// @Summary      Screenshot a control session
// @Description  Captures the tab as a PNG (base64). full_page uses the page metrics and captureBeyondViewport; an oversized result is refused with a readable error.
// @Tags         control
// @Accept       json
// @Produce      json
// @Param        id    path  string                   true  "Session id"
// @Param        body  body  ControlScreenshotRequest  false "full_page"
// @Success      200   {object}  map[string]interface{}
// @Router       /control/sessions/{id}/screenshot [post]
func (h *ControlHandler) Screenshot(c *gin.Context) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	var req ControlScreenshotRequest
	// The body is optional: an empty POST means "viewport".
	_ = c.ShouldBindJSON(&req)
	raw, err := h.svc.Act(c.Request.Context(), c.Param("id"), control.Action{Action: "screenshot", FullPage: req.FullPage})
	if err != nil {
		h.failAction(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

// Network godoc
// @Summary      Start or stop network capture
// @Tags         control
// @Accept       json
// @Produce      json
// @Param        id    path  string                 true  "Session id"
// @Param        body  body  ControlCaptureRequest  true  "op: start|stop"
// @Success      200   {object}  map[string]interface{}
// @Router       /control/sessions/{id}/network [post]
func (h *ControlHandler) Network(c *gin.Context) {
	h.capture(c, "network")
}

// NetworkRead godoc
// @Summary      Read captured network responses
// @Tags         control
// @Produce      json
// @Param        id  path  string  true  "Session id"
// @Success      200  {object}  map[string]interface{}
// @Router       /control/sessions/{id}/network [get]
func (h *ControlHandler) NetworkRead(c *gin.Context) {
	h.captureRead(c, "network")
}

// Console godoc
// @Summary      Start or stop console capture
// @Tags         control
// @Accept       json
// @Produce      json
// @Param        id    path  string                 true  "Session id"
// @Param        body  body  ControlCaptureRequest  true  "op: start|stop"
// @Success      200   {object}  map[string]interface{}
// @Router       /control/sessions/{id}/console [post]
func (h *ControlHandler) Console(c *gin.Context) {
	h.capture(c, "console")
}

// ConsoleRead godoc
// @Summary      Read captured console entries
// @Tags         control
// @Produce      json
// @Param        id  path  string  true  "Session id"
// @Success      200  {object}  map[string]interface{}
// @Router       /control/sessions/{id}/console [get]
func (h *ControlHandler) ConsoleRead(c *gin.Context) {
	h.captureRead(c, "console")
}

// capture is the shared start/stop body: the two families differ only in which
// service method they reach.
func (h *ControlHandler) capture(c *gin.Context, family string) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	var req ControlCaptureRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		badRequest(c, err.Error())
		return
	}
	if req.Op != "start" && req.Op != "stop" {
		badRequest(c, `op must be "start" or "stop"`)
		return
	}
	start := req.Op == "start"
	var active bool
	var err error
	if family == "network" {
		active, err = h.svc.CaptureNetwork(c.Request.Context(), c.Param("id"), start)
	} else {
		active, err = h.svc.CaptureConsole(c.Request.Context(), c.Param("id"), start)
	}
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"active": active})
}

// captureRead returns the buffer verbatim: the browser seam already shaped it
// as the documented JSON object.
func (h *ControlHandler) captureRead(c *gin.Context, family string) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	var raw []byte
	var err error
	if family == "network" {
		raw, err = h.svc.Network(c.Param("id"))
	} else {
		raw, err = h.svc.Console(c.Param("id"))
	}
	if err != nil {
		h.fail(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

// failAction maps a page refusal to 400 and everything else to the shared codes.
func (h *ControlHandler) failAction(c *gin.Context, err error) {
	var refused *control.ActionError
	if errors.As(err, &refused) {
		c.JSON(http.StatusBadRequest, gin.H{
			"ok": false, "action": refused.Action, "error": refused.Error(), "code": "action-refused",
		})
		return
	}
	h.fail(c, err)
}

// Snapshot godoc
// @Summary      Fresh snapshot of a control session
// @Tags         control
// @Produce      json
// @Param        id  path  string  true  "Session id"
// @Success      200  {object}  map[string]interface{}
// @Router       /control/sessions/{id}/snapshot [get]
func (h *ControlHandler) Snapshot(c *gin.Context) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	snap, err := h.svc.Snapshot(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"snapshot": snap})
}

// Close godoc
// @Summary      Close or release a control session
// @Tags         control
// @Param        id  path  string  true  "Session id"
// @Success      204
// @Router       /control/sessions/{id} [delete]
func (h *ControlHandler) Close(c *gin.Context) {
	if h.svc == nil {
		h.disabled(c)
		return
	}
	var req ControlCloseRequest
	// The body is optional: an empty DELETE means "close the tab".
	_ = c.ShouldBindJSON(&req)
	if err := h.svc.Close(c.Request.Context(), c.Param("id"), req.Release); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *ControlHandler) disabled(c *gin.Context) {
	c.JSON(http.StatusServiceUnavailable, gin.H{
		"error": "control lane is disabled on this API (the bridge is not configured)", "code": "bridge-offline",
	})
}

// fail maps the control package's sentinel errors to the stable codes a client
// branches on, so nobody has to parse prose.
func (h *ControlHandler) fail(c *gin.Context, err error) {
	var consent *control.ConsentRequiredError
	var invalid *control.InvalidRequestError
	switch {
	case errors.As(err, &consent):
		c.JSON(http.StatusPreconditionRequired, gin.H{
			"error": consent.Error(), "code": "consent-required", "origin": consent.Origin,
		})
	case errors.As(err, &invalid):
		badRequest(c, invalid.Error())
	case errors.Is(err, control.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error(), "code": "session-not-found"})
	case errors.Is(err, control.ErrLimit):
		c.JSON(http.StatusTooManyRequests, gin.H{"error": err.Error(), "code": "session-limit"})
	case errors.Is(err, control.ErrHandoffBusy):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "handoff-busy"})
	case errors.Is(err, control.ErrHandoffCancelled):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "handoff-cancelled"})
	case errors.Is(err, control.ErrHandoffTimeout):
		c.JSON(http.StatusRequestTimeout, gin.H{"error": err.Error(), "code": "handoff-timeout"})
	default:
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error(), "code": "bridge-offline"})
	}
}

func badRequest(c *gin.Context, reason string) {
	c.JSON(http.StatusBadRequest, gin.H{"error": reason, "code": "invalid-request"})
}
