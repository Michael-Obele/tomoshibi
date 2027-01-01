package handlers

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/Michael-Obele/tomoshibi/internal/scraper"
)

// ChallengeItem is one tab waiting on a human: a bot check (or a wall that
// could not be dismissed) in the user's browser. Batch calls collect every
// one of these instead of failing on the first, so the user gets the whole
// list at once and can clear them together.
type ChallengeItem struct {
	URL     string   `json:"url"`
	Origin  string   `json:"origin,omitempty"`
	Markers []string `json:"markers,omitempty"`
	TabID   int      `json:"tab_id,omitempty"`
	Engine  string   `json:"engine,omitempty"`
}

// waitPollInterval is how often waitForChallenges re-drives a challenged tab.
// A var so tests can shrink it; 3s is also the pacing floor between polls.
var waitPollInterval = 3 * time.Second

func humanTimeout(ms int) time.Duration {
	if ms <= 0 {
		return 120 * time.Second
	}
	d := time.Duration(ms) * time.Millisecond
	if d > 10*time.Minute {
		return 10 * time.Minute
	}
	return d
}

// waitForChallenges polls challenged items until each retry succeeds or the
// timeout passes, returning whatever is still unsolved. Retries re-run the
// original fetch: the tab stays pinned open, so once the human clears the
// check in it, the same call reads the page. It never solves anything itself.
func waitForChallenges(ctx context.Context, items []ChallengeItem, timeoutMS int, retry func(ctx context.Context, item ChallengeItem) bool) []ChallengeItem {
	if len(items) == 0 {
		return nil
	}
	deadline := time.Now().Add(humanTimeout(timeoutMS))
	remaining := items
	for len(remaining) > 0 {
		select {
		case <-ctx.Done():
			return remaining
		case <-time.After(waitPollInterval):
		}
		next := remaining[:0]
		for _, item := range remaining {
			if !retry(ctx, item) {
				next = append(next, item)
			}
		}
		remaining = next
		if time.Now().After(deadline) {
			return remaining
		}
	}
	return nil
}

// challengeFromBlocked turns a *scraper.BlockedError into a ChallengeItem.
func challengeFromBlocked(rawURL string, err error) (ChallengeItem, bool) {
	var blocked *scraper.BlockedError
	if !errors.As(err, &blocked) {
		return ChallengeItem{}, false
	}
	u := blocked.URL
	if u == "" {
		u = rawURL
	}
	markers := blocked.Markers
	if len(markers) == 0 && blocked.Vendor != "" {
		markers = []string{blocked.Vendor}
	}
	return ChallengeItem{URL: u, Origin: originOfURL(u), Markers: markers}, true
}

func originOfURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
