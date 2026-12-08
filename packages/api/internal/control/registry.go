package control

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

// Registry is the in-memory session table. One tab belongs to at most one
// session, and a session that nobody used for the idle window is reclaimable.
type Registry struct {
	mu       sync.Mutex
	sessions map[string]*Session
	byTab    map[int]string
	max      int
	idle     time.Duration
	now      func() time.Time
}

// NewRegistry builds a registry with the configured budget. Non-positive
// values fall back to the documented defaults.
func NewRegistry(max int, idle time.Duration) *Registry {
	if max <= 0 {
		max = 8
	}
	if idle <= 0 {
		idle = 10 * time.Minute
	}
	return &Registry{
		sessions: map[string]*Session{},
		byTab:    map[int]string{},
		max:      max,
		idle:     idle,
		now:      time.Now,
	}
}

// Add records one session. It refuses a full table and a tab that already has
// a session, so two ids can never drive the same tab.
func (r *Registry) Add(s Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.sessions[s.ID]; ok {
		return fmt.Errorf("control: session %s already exists", s.ID)
	}
	if len(r.sessions) >= r.max {
		return ErrLimit
	}
	if _, ok := r.byTab[s.TabID]; ok {
		return fmt.Errorf("control: tab %d already belongs to a session", s.TabID)
	}
	cpy := s
	r.sessions[s.ID] = &cpy
	r.byTab[s.TabID] = s.ID
	return nil
}

// Get returns a copy of one session.
func (r *Registry) Get(id string) (Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return Session{}, false
	}
	return *s, true
}

// List returns every session, oldest first, so the API answer is stable.
func (r *Registry) List() []Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Session, 0, len(r.sessions))
	for _, s := range r.sessions {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// Len reports how many sessions are open.
func (r *Registry) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions)
}

// Touch marks a session as used now.
func (r *Registry) Touch(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[id]; ok {
		s.LastUsedAt = r.now()
	}
}

// SetState records what a session is doing. Unknown ids are ignored: the
// session may have been closed while a call was in flight.
func (r *Registry) SetState(id string, state State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[id]; ok {
		s.State = state
	}
}

// Update records the page a session is on now.
func (r *Registry) Update(id, url, title string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[id]; ok {
		if url != "" {
			s.URL = url
		}
		s.Title = title
	}
}

// UpdateOrigin records where a session's tab is now. The control lane follows
// a navigation instead of refusing it; consent is per tab, and the allow-list
// only gates opening a session.
func (r *Registry) UpdateOrigin(id, origin string) {
	if origin == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[id]; ok {
		s.Origin = origin
	}
}

// ByTab returns the session that owns a tab, so an event addressed by tab can
// find its session.
func (r *Registry) ByTab(tabID int) (Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.byTab[tabID]
	if !ok {
		return Session{}, false
	}
	s, ok := r.sessions[id]
	if !ok {
		return Session{}, false
	}
	return *s, true
}

// BeginHandoff claims a session for the human and marks it waiting. The check
// and the claim share the lock, so two calls cannot both think they are first.
func (r *Registry) BeginHandoff(id, handoffID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return ErrNotFound
	}
	if s.PendingHandoff != "" {
		return ErrHandoffBusy
	}
	s.PendingHandoff = handoffID
	s.State = StateWaiting
	return nil
}

// EndHandoff clears the pending card and returns the session to idle.
func (r *Registry) EndHandoff(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[id]; ok {
		s.PendingHandoff = ""
		if s.State == StateWaiting {
			s.State = StateIdle
		}
	}
}

// SetPageStatus applies the extension's mirror only when nothing stronger owns
// the state: a pending handoff outranks it, and so does a running action.
func (r *Registry) SetPageStatus(id, state string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok || s.PendingHandoff != "" || s.State == StateRunning {
		return
	}
	switch state {
	case "waiting":
		s.State = StateWaiting
	case "running":
		s.State = StateRunning
	case "attached":
		s.State = StateIdle
	}
}

// Remove drops a session and frees its tab. It returns the removed session so
// the caller can still close the tab.
func (r *Registry) Remove(id string) (Session, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[id]
	if !ok {
		return Session{}, false
	}
	delete(r.sessions, id)
	delete(r.byTab, s.TabID)
	return *s, true
}

// Expired returns the sessions past the idle window. A waiting session is
// never expired: it is blocked on a human, not unused.
func (r *Registry) Expired() []Session {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var out []Session
	for _, s := range r.sessions {
		if s.State == StateWaiting {
			continue
		}
		if now.Sub(s.LastUsedAt) >= r.idle {
			out = append(out, *s)
		}
	}
	return out
}
