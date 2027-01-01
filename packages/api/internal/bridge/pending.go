package bridge

import (
	"net/url"
	"sort"
	"sync"
	"time"
)

// PendingChallenge is one tab the browser left open for a human: the site
// served a bot check (or a wall nothing could dismiss) and the answer is in
// the user's browser, not in a response body. Entries are recorded by Fetch
// and cleared by the next successful fetch of the same URL, so a batch run
// can list every tab that needs solving in one place.
type PendingChallenge struct {
	URL     string   `json:"url"`
	Origin  string   `json:"origin"`
	Markers []string `json:"markers,omitempty"`
	TabID   int      `json:"tab_id,omitempty"`
	Since   string   `json:"since"`
}

// pendingRegistry is the set of currently-unsolved challenge tabs.
type pendingRegistry struct {
	mu   sync.Mutex
	byID map[string]PendingChallenge
}

func newPendingRegistry() *pendingRegistry {
	return &pendingRegistry{byID: map[string]PendingChallenge{}}
}

func pendingKey(rawURL string) string {
	return originOfURL(rawURL) + "\n" + rawURL
}

func originOfURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// record adds (or refreshes) one unsolved challenge from a fetch result.
func (r *pendingRegistry) record(rawURL string, res FetchResult) {
	if r == nil {
		return
	}
	entry := PendingChallenge{
		URL:     rawURL,
		Origin:  originOfURL(rawURL),
		Markers: append([]string(nil), res.Markers...),
		TabID:   res.TabID,
		Since:   time.Now().UTC().Format(time.RFC3339),
	}
	r.mu.Lock()
	r.byID[pendingKey(rawURL)] = entry
	r.mu.Unlock()
}

// clear drops one challenge after a successful fetch of the same URL.
func (r *pendingRegistry) clear(rawURL string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.byID, pendingKey(rawURL))
	r.mu.Unlock()
}

// snapshot returns every pending challenge, oldest first.
func (r *pendingRegistry) snapshot() []PendingChallenge {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	out := make([]PendingChallenge, 0, len(r.byID))
	for _, e := range r.byID {
		out = append(out, e)
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Since < out[j].Since })
	return out
}
