package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeRing stands in for the OS keychain; unavailable proves the settings refuse to store a
// token anywhere else.
type fakeRing struct {
	avail  bool
	secret string
}

func (f *fakeRing) Available() bool      { return f.avail }
func (f *fakeRing) Get() (string, error) { return f.secret, nil }
func (f *fakeRing) Set(s string) error {
	if !f.avail {
		return errors.New("no")
	}
	f.secret = s
	return nil
}
func (f *fakeRing) Delete() error { f.secret = ""; return nil }

func TestSettingsToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	ring := &fakeRing{avail: true}
	s := OpenSettings(file, ring)
	if st := s.TokenStatus(); st.Stored || !st.Available {
		t.Fatalf("starts with no token, keychain available: %+v", st)
	}
	if s.GetToken() != "" {
		t.Fatal("no token → empty")
	}
	if _, err := s.SetToken("ghp_secret123"); err != nil {
		t.Fatal(err)
	}
	if !s.TokenStatus().Stored || s.GetToken() != "ghp_secret123" {
		t.Fatal("the token round-trips through the keyring")
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "ghp_secret123") {
		t.Fatal("the token must never be written to the settings file")
	}
	_, _ = s.SetToken("   ")
	if s.TokenStatus().Stored {
		t.Fatal("a blank token clears it")
	}
	_, _ = s.SetToken("ghp_again")
	_, _ = s.ClearToken()
	if s.TokenStatus().Stored || s.GetToken() != "" {
		t.Fatal("clearToken removes it")
	}
	if _, err := s.SetToken("ghp_bad token"); err == nil {
		t.Fatal("a token with a space is refused as a paste accident")
	}

	s2 := OpenSettings(filepath.Join(t.TempDir(), "settings.json"), &fakeRing{})
	if _, err := s2.SetToken("ghp_x"); err == nil {
		t.Fatal("setToken must refuse when the keychain is unavailable")
	}
	if st := s2.TokenStatus(); st.Available || st.Stored {
		t.Fatalf("status reflects an unavailable keychain: %+v", st)
	}
}

// The Electron app's githubToken was encrypted with Electron's own key and cannot be read
// outside Electron; it must not read as "stored", and saving a new token drops it.
func TestSettingsLegacyElectronToken(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	_ = os.WriteFile(file, []byte(`{"githubToken":"djEwABC=","theme":"light"}`), 0o644)
	s := OpenSettings(file, &fakeRing{avail: true})
	if s.TokenStatus().Stored {
		t.Fatal("an undecryptable legacy token does not count as stored")
	}
	_, _ = s.SetToken("ghp_new")
	b, _ := os.ReadFile(file)
	if strings.Contains(string(b), "githubToken") || !strings.Contains(string(b), `"light"`) {
		t.Fatalf("legacy token dropped, other settings kept: %s", b)
	}
}

func TestSettingsThemeAndLang(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	s := OpenSettings(file, &fakeRing{avail: true})
	if s.GetTheme() != "dark" {
		t.Fatal("appearance defaults to dark")
	}
	if v, _ := s.SetTheme("light"); v != "light" || s.GetTheme() != "light" {
		t.Fatal("the choice persists")
	}
	if OpenSettings(file, nil).GetTheme() != "light" {
		t.Fatal("and survives a reopen, with no keychain at all")
	}
	if v, _ := s.SetTheme("system"); v != "system" {
		t.Fatal("following the OS stays available")
	}
	if v, _ := s.SetTheme("nonsense"); v != "dark" {
		t.Fatal("an unknown value falls back to the default")
	}
	if s.GetReportLang() != "auto" {
		t.Fatal("the report language defaults to auto")
	}
	if v, _ := s.SetReportLang("de"); v != "de" || OpenSettings(file, nil).GetReportLang() != "de" {
		t.Fatal("a chosen report language persists")
	}
	if v, _ := s.SetReportLang("ru; rm -rf /"); v != "auto" {
		t.Fatal("an unknown value falls back to auto rather than reaching the runner")
	}
}

// The real macOS keychain, under a test-only service name. Opt-in: it writes to the user's
// login keychain (and deletes what it wrote).
func TestKeychainRoundTrip(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("WHYDIFF_KEYCHAIN_TEST") == "" {
		t.Skip("set WHYDIFF_KEYCHAIN_TEST=1 on macOS to exercise the real keychain")
	}
	k := NewKeyring("whydiff-desktop-test", "github-token")
	defer k.Delete()
	if !k.Available() {
		t.Fatal("keychain unavailable")
	}
	if err := k.Set("ghp_testValue123"); err != nil {
		t.Fatal(err)
	}
	if got, _ := k.Get(); got != "ghp_testValue123" {
		t.Fatalf("got %q", got)
	}
	if err := k.Set("ghp_replaced"); err != nil {
		t.Fatal(err)
	}
	if got, _ := k.Get(); got != "ghp_replaced" {
		t.Fatalf("replace: got %q", got)
	}
	if err := k.Delete(); err != nil {
		t.Fatal(err)
	}
	if got, _ := k.Get(); got != "" {
		t.Fatalf("after delete: %q", got)
	}
	if err := k.Delete(); err != nil {
		t.Fatal("deleting what is not there is not an error")
	}
}
