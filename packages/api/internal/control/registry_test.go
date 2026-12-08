package control

import (
	"errors"
	"testing"
	"time"
)

func testSession(id string, tab int, at time.Time) Session {
	return Session{
		ID: id, TabID: tab, URL: "https://example.com/", Origin: "https://example.com",
		State: StateIdle, IO: IOScripting, CreatedAt: at, LastUsedAt: at,
	}
}

func TestRegistryOneSessionPerTab(t *testing.T) {
	r := NewRegistry(8, time.Minute)
	now := time.Now()
	if err := r.Add(testSession("ctl_a", 7, now)); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if err := r.Add(testSession("ctl_b", 7, now)); err == nil {
		t.Fatal("a second session on the same tab was accepted")
	}
	if err := r.Add(testSession("ctl_b", 8, now)); err != nil {
		t.Fatalf("Add second tab: %v", err)
	}
	if got := r.Len(); got != 2 {
		t.Fatalf("Len = %d, want 2", got)
	}
	// Removing the first frees its tab for reuse.
	if _, ok := r.Remove("ctl_a"); !ok {
		t.Fatal("Remove(ctl_a) = false")
	}
	if err := r.Add(testSession("ctl_c", 7, now)); err != nil {
		t.Fatalf("tab was not freed: %v", err)
	}
}

func TestRegistryMaxSessions(t *testing.T) {
	r := NewRegistry(2, time.Minute)
	now := time.Now()
	if err := r.Add(testSession("ctl_a", 1, now)); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(testSession("ctl_b", 2, now)); err != nil {
		t.Fatal(err)
	}
	if err := r.Add(testSession("ctl_c", 3, now)); !errors.Is(err, ErrLimit) {
		t.Fatalf("want ErrLimit, got %v", err)
	}
}

func TestRegistryExpiredSkipsWaiting(t *testing.T) {
	r := NewRegistry(8, time.Minute)
	now := time.Now()
	_ = r.Add(testSession("ctl_idle", 1, now.Add(-2*time.Minute)))
	_ = r.Add(testSession("ctl_waiting", 2, now.Add(-2*time.Minute)))
	r.SetState("ctl_waiting", StateWaiting)
	_ = r.Add(testSession("ctl_fresh", 3, now))

	expired := r.Expired()
	if len(expired) != 1 || expired[0].ID != "ctl_idle" {
		t.Fatalf("Expired = %+v, want only ctl_idle", expired)
	}

	// A touch is what a real action does; it must reset the window.
	r.Touch("ctl_idle")
	if got := len(r.Expired()); got != 0 {
		t.Fatalf("Expired after Touch = %d, want 0", got)
	}
}

func TestRegistryCopiesNotAliases(t *testing.T) {
	r := NewRegistry(8, time.Minute)
	now := time.Now()
	_ = r.Add(testSession("ctl_a", 1, now))
	got, _ := r.Get("ctl_a")
	got.URL = "https://mutated.test/"
	again, _ := r.Get("ctl_a")
	if again.URL != "https://example.com/" {
		t.Fatalf("Get returned a live pointer: %q", again.URL)
	}
}
