package bridge

import "testing"

func TestPendingRegistryRecordClear(t *testing.T) {
	r := newPendingRegistry()
	r.record("https://a.example.com/x", FetchResult{Status: "awaiting-human", Markers: []string{"turnstile"}, TabID: 7})
	r.record("https://b.example.com/y", FetchResult{Status: "blocked", Markers: []string{"datadome"}})

	snap := r.snapshot()
	if len(snap) != 2 {
		t.Fatalf("snapshot len = %d, want 2: %+v", len(snap), snap)
	}
	if snap[0].URL != "https://a.example.com/x" || snap[0].Origin != "https://a.example.com" || snap[0].TabID != 7 {
		t.Errorf("first entry = %+v", snap[0])
	}

	r.clear("https://a.example.com/x")
	snap = r.snapshot()
	if len(snap) != 1 || snap[0].URL != "https://b.example.com/y" {
		t.Fatalf("after clear = %+v", snap)
	}

	// Re-recording the same URL refreshes instead of duplicating.
	r.record("https://b.example.com/y", FetchResult{Markers: []string{"datadome", "extra"}})
	if got := r.snapshot(); len(got) != 1 || len(got[0].Markers) != 2 {
		t.Errorf("refresh = %+v", got)
	}
}

func TestPendingChallengesNilServer(t *testing.T) {
	var s *Server
	if got := s.PendingChallenges(); got != nil {
		t.Errorf("nil server pending = %v, want nil", got)
	}
	zero := &Server{}
	if got := zero.PendingChallenges(); got != nil {
		t.Errorf("zero server pending = %v, want nil", got)
	}
}
