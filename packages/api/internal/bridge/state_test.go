package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func TestStateCodeAndPairPersistence(t *testing.T) {
	dir := t.TempDir()
	st, err := NewState(dir, nil)
	if err != nil {
		t.Fatalf("NewState: %v", err)
	}
	if !regexp.MustCompile(`^\d{6}$`).MatchString(st.Code()) {
		t.Fatalf("code %q is not six digits", st.Code())
	}

	code := st.Code()
	if _, _, err := st.Pair("999999", "test"); err == nil {
		t.Fatal("wrong code must not pair")
	}
	tok, serverKey, err := st.Pair(code, "test")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	if serverKey == "" || st.ServerKey() != serverKey {
		t.Fatal("pairing must yield a stable server key")
	}
	if !st.ValidToken(tok) {
		t.Fatal("fresh token must validate")
	}
	if st.ValidToken("nope") {
		t.Fatal("bogus token must not validate")
	}
	if st.Code() == code {
		t.Fatal("code must rotate after a successful pair")
	}

	// The token hash survives a restart; the plaintext exists only in the reply.
	st2, err := NewState(dir, nil)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !st2.ValidToken(tok) {
		t.Fatal("paired device must survive a state reload")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "bridge.json"))
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	if stringContains(string(raw), tok) {
		t.Fatal("plaintext token must never be written to disk")
	}
}

func stringContains(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}

func TestCodeTTLDefaultsToWeeksAndIsConfigurable(t *testing.T) {
	dir := t.TempDir()
	st, err := NewState(dir, nil)
	if err != nil {
		t.Fatalf("NewState: %v", err)
	}
	if got := st.CodeTTL(); got != DefaultCodeTTL {
		t.Fatalf("default TTL = %s, want %s", got, DefaultCodeTTL)
	}
	if DefaultCodeTTL < 24*time.Hour {
		t.Fatalf("a pairing code should outlive a workday, got %s", DefaultCodeTTL)
	}

	// An explicit option wins, and it is persisted so the CLI reports the same
	// lifetime the API is actually using.
	custom := 72 * time.Hour
	st2, err := NewState(dir, nil, WithCodeTTL(custom))
	if err != nil {
		t.Fatalf("NewState with TTL: %v", err)
	}
	if got := st2.CodeTTL(); got != custom {
		t.Fatalf("configured TTL = %s, want %s", got, custom)
	}
	reopened, err := NewState(dir, nil)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if got := reopened.CodeTTL(); got != custom {
		t.Fatalf("persisted TTL = %s, want %s", got, custom)
	}
	info, err := ReadInfo(dir)
	if err != nil {
		t.Fatalf("ReadInfo: %v", err)
	}
	if info.CodeTTL != custom {
		t.Fatalf("ReadInfo TTL = %s, want %s", info.CodeTTL, custom)
	}

	// A non-positive option is a typo, not an instruction to expire everything.
	st3, err := NewState(dir, nil, WithCodeTTL(0))
	if err != nil {
		t.Fatalf("NewState with zero TTL: %v", err)
	}
	if got := st3.CodeTTL(); got != custom {
		t.Fatalf("zero option changed TTL to %s, want the persisted %s", got, custom)
	}
}

func TestCodeSurvivesAnHour(t *testing.T) {
	dir := t.TempDir()
	st, err := NewState(dir, nil)
	if err != nil {
		t.Fatalf("NewState: %v", err)
	}
	code := st.Code()

	// Age the code by an hour, which used to be six TTLs of dead.
	path := filepath.Join(dir, "bridge.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var f map[string]any
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("state is not JSON: %v", err)
	}
	f["code_at"] = time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	aged, err := json.Marshal(f)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, aged, 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}

	restarted, err := NewState(dir, nil)
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if got := restarted.Code(); got != code {
		t.Fatalf("code rotated to %s; an hour-old code should still be valid (%s)", got, code)
	}
	if _, _, err := restarted.Pair(code, "test-browser"); err != nil {
		t.Fatalf("pairing with an hour-old code: %v", err)
	}
}
