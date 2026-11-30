//go:build !darwin && !linux && !windows

package desktop

import "errors"

// noKeyring is the keyring of a platform with no credential store we know: never available,
// so the settings refuse to store a token and point at GITHUB_TOKEN instead.
type noKeyring struct{}

// NewKeyring returns the platform keyring under service/account.
func NewKeyring(service, account string) Keyring { return noKeyring{} }

func (noKeyring) Available() bool      { return false }
func (noKeyring) Get() (string, error) { return "", nil }
func (noKeyring) Set(string) error     { return errors.New("no keychain on this platform") }
func (noKeyring) Delete() error        { return nil }
