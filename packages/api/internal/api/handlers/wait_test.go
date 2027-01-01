package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Michael-Obele/tomoshibi/internal/domain"
	"github.com/Michael-Obele/tomoshibi/internal/scraper"
	"github.com/gin-gonic/gin"
)

func TestWaitForChallengesClears(t *testing.T) {
	old := waitPollInterval
	waitPollInterval = time.Millisecond
	defer func() { waitPollInterval = old }()

	calls := 0
	remaining := waitForChallenges(context.Background(),
		[]ChallengeItem{{URL: "https://a.example.com"}},
		5000,
		func(_ context.Context, _ ChallengeItem) bool {
			calls++
			return calls >= 3
		})
	if len(remaining) != 0 {
		t.Fatalf("remaining = %+v, want none after %d calls", remaining, calls)
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3", calls)
	}
}

func TestWaitForChallengesTimeout(t *testing.T) {
	old := waitPollInterval
	waitPollInterval = 5 * time.Millisecond
	defer func() { waitPollInterval = old }()

	remaining := waitForChallenges(context.Background(),
		[]ChallengeItem{{URL: "https://a.example.com"}},
		30,
		func(_ context.Context, _ ChallengeItem) bool { return false })
	if len(remaining) != 1 {
		t.Fatalf("remaining = %+v, want the one unsolved item", remaining)
	}
}

// seqMock fails the bad URL with a block for its first two calls, then reads.
type seqMock struct {
	mu     sync.Mutex
	counts map[string]int
}

func (m *seqMock) Scrape(_ context.Context, url string, _ domain.ScrapeOptions) (*domain.ScrapeResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.counts == nil {
		m.counts = map[string]int{}
	}
	m.counts[url]++
	if url == "https://bad.example.com" && m.counts[url] <= 2 {
		return nil, &scraper.BlockedError{URL: url, Vendor: "bridge-handoff", Markers: []string{"turnstile"}}
	}
	return &domain.ScrapeResult{URL: url, Markdown: "# OK", HTML: "<h1>OK</h1>", Metadata: map[string]string{}}, nil
}

func multiBody(t *testing.T, req ScrapeRequest) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	svc := scraper.NewService(&seqMock{}, nil, nil)
	h := NewScrapeHandler(svc)
	body, _ := json.Marshal(req)
	r := httptest.NewRequest("POST", "/scrape", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = r
	h.Scrape(c)
	return w
}

func TestScrapeMultiChallengesCollected(t *testing.T) {
	old := waitPollInterval
	waitPollInterval = time.Millisecond
	defer func() { waitPollInterval = old }()

	w := multiBody(t, ScrapeRequest{
		URLs: []string{"https://good.example.com", "https://bad.example.com"},
		Mode: "static",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d body %s", w.Code, w.Body.String())
	}
	var resp struct {
		Results    []MultiScrapeItem `json:"results"`
		Challenges []ChallengeItem   `json:"challenges"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Challenges) != 1 || resp.Challenges[0].URL != "https://bad.example.com" {
		t.Fatalf("challenges = %+v", resp.Challenges)
	}
	if len(resp.Challenges[0].Markers) != 1 || resp.Challenges[0].Markers[0] != "turnstile" {
		t.Errorf("markers = %v", resp.Challenges[0].Markers)
	}
	if resp.Results[0].Markdown == "" || resp.Results[1].Error == "" {
		t.Errorf("results = %+v", resp.Results)
	}
}

func TestScrapeMultiWaitForHumanRetries(t *testing.T) {
	old := waitPollInterval
	waitPollInterval = time.Millisecond
	defer func() { waitPollInterval = old }()

	w := multiBody(t, ScrapeRequest{
		URLs:           []string{"https://good.example.com", "https://bad.example.com"},
		Mode:           "static",
		WaitForHuman:   true,
		HumanTimeoutMS: 5000,
	})
	if w.Code != http.StatusOK {
		t.Fatalf("code = %d body %s", w.Code, w.Body.String())
	}
	var resp struct {
		Results    []MultiScrapeItem `json:"results"`
		Challenges []ChallengeItem   `json:"challenges"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Challenges) != 0 {
		t.Fatalf("challenges = %+v, want none after retry success", resp.Challenges)
	}
	if resp.Results[1].Markdown != "# OK" {
		t.Errorf("retried result = %+v", resp.Results[1])
	}
}
