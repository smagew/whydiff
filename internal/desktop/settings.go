package desktop

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Keyring keeps one secret — the GitHub token — in the operating system's credential store
// (macOS Keychain, Windows DPAPI, the Secret Service on Linux). The token never sits in
// plaintext in a file the app writes, and the renderer never receives it.
type Keyring interface {
	// Available says whether the store can be used at all (a headless Linux may have none).
	Available() bool
	// Get returns the stored secret, or "" when there is none.
	Get() (string, error)
	// Set stores the secret, replacing any previous one.
	Set(secret string) error
	// Delete removes the secret; deleting what is not there is not an error.
	Delete() error
}

// TokenStatus is all the renderer may learn about the token: whether one is stored and
// whether the keychain works — never the value.
type TokenStatus struct {
	Stored    bool `json:"stored"`
	Available bool `json:"available"`
}

// The appearance preference. Dark out of the box: it is the appearance the map windows are
// designed in and the one the app is read in beside a terminal; following the OS is offered,
// not assumed.
var themes = []string{"system", "light", "dark"}

const defaultTheme = "dark"

// ReportLangs are the languages a report can be written in. "auto" leaves it to the skill
// (English for an app run); a code is handed to the runner as --lang.
var ReportLangs = []string{"auto", "en", "ru", "uk", "de", "es", "fr", "pt", "it", "pl", "tr", "zh", "ja"}

// Settings is the app's one settings file (theme, report language) plus the token in the
// keyring. Unknown keys in the file are kept, so a newer or older app sharing it loses nothing.
type Settings struct {
	mu   sync.Mutex
	file string
	ring Keyring
}

// OpenSettings opens the settings at file with ring as the token store (nil = none).
func OpenSettings(file string, ring Keyring) *Settings { return &Settings{file: file, ring: ring} }

func (s *Settings) read() map[string]any {
	m := map[string]any{}
	if b, err := os.ReadFile(s.file); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m
}

func (s *Settings) write(m map[string]any) error {
	if err := os.MkdirAll(filepath.Dir(s.file), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.file, append(b, '\n'), 0o644)
}

func (s *Settings) available() bool { return s.ring != nil && s.ring.Available() }

// GetToken decrypts the token for use in the main process only (GitHub API calls); "" when
// none is stored or the keychain cannot give it back.
func (s *Settings) GetToken() string {
	if !s.available() {
		return ""
	}
	t, err := s.ring.Get()
	if err != nil {
		return ""
	}
	return t
}

// TokenStatus reports whether a token is stored and whether the keychain is usable.
func (s *Settings) TokenStatus() TokenStatus {
	return TokenStatus{Stored: s.GetToken() != "", Available: s.available()}
}

// SetToken stores a token in the keychain; a blank one clears it. With no keychain it fails
// loudly rather than writing the token anywhere in plaintext.
func (s *Settings) SetToken(raw string) (TokenStatus, error) {
	token := strings.TrimSpace(raw)
	if token == "" {
		return s.ClearToken()
	}
	if err := plainSecret(token); err != nil {
		return s.TokenStatus(), err
	}
	if !s.available() {
		return s.TokenStatus(), errors.New("the OS keychain is unavailable, so the token cannot be stored securely — use the GITHUB_TOKEN environment variable instead")
	}
	if err := s.ring.Set(token); err != nil {
		return s.TokenStatus(), err
	}
	s.dropLegacyToken()
	return TokenStatus{Stored: true, Available: true}, nil
}

// ClearToken removes the token.
func (s *Settings) ClearToken() (TokenStatus, error) {
	if s.ring != nil {
		if err := s.ring.Delete(); err != nil && s.available() {
			return s.TokenStatus(), err
		}
	}
	s.dropLegacyToken()
	return TokenStatus{Stored: false, Available: s.available()}, nil
}

// dropLegacyToken removes the Electron app's githubToken: ciphertext made with Electron's own
// safeStorage key, which nothing outside Electron can decrypt. It only confuses once the token
// lives in the keyring.
func (s *Settings) dropLegacyToken() {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.read()
	if _, ok := m["githubToken"]; ok {
		delete(m, "githubToken")
		_ = s.write(m)
	}
}

func (s *Settings) getChoice(key string, allowed []string, def string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.read()[key].(string); ok && slices.Contains(allowed, v) {
		return v
	}
	return def
}

func (s *Settings) setChoice(key, raw string, allowed []string, def string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := raw
	if !slices.Contains(allowed, v) {
		v = def
	}
	m := s.read()
	m[key] = v
	return v, s.write(m)
}

// GetTheme is "system", "light" or "dark".
func (s *Settings) GetTheme() string { return s.getChoice("theme", themes, defaultTheme) }

// SetTheme stores the preference; an unknown value falls back to the default rather than
// sticking. It returns what was stored.
func (s *Settings) SetTheme(raw string) (string, error) {
	return s.setChoice("theme", raw, themes, defaultTheme)
}

// GetReportLang is "auto" or a language code from ReportLangs.
func (s *Settings) GetReportLang() string { return s.getChoice("reportLang", ReportLangs, "auto") }

// SetReportLang stores the report language; anything unknown falls back to "auto" rather than
// reaching the runner's command line.
func (s *Settings) SetReportLang(raw string) (string, error) {
	return s.setChoice("reportLang", raw, ReportLangs, "auto")
}
