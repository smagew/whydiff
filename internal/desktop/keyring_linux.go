//go:build linux

package desktop

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// secretService keeps the secret in the desktop's Secret Service (GNOME Keyring, KWallet)
// through libsecret's `secret-tool`. The secret goes in on stdin, never on a command line.
type secretService struct{ service, account string }

// NewKeyring returns the platform keyring under service/account.
func NewKeyring(service, account string) Keyring { return secretService{service, account} }

func (k secretService) Available() bool {
	_, err := exec.LookPath("secret-tool")
	return err == nil
}

func (k secretService) Get() (string, error) {
	out, err := exec.Command("secret-tool", "lookup", "service", k.service, "account", k.account).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) && len(out) == 0 {
		return "", nil // secret-tool exits 1 with no output when nothing is stored
	}
	if err != nil {
		return "", fmt.Errorf("secret service: %w", err)
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

func (k secretService) Set(secret string) error {
	if err := plainSecret(secret); err != nil {
		return err
	}
	cmd := exec.Command("secret-tool", "store", "--label", k.service, "service", k.service, "account", k.account)
	cmd.Stdin = strings.NewReader(secret)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("secret service: could not store the token: %s", strings.TrimSpace(string(out)))
	}
	return nil
}

func (k secretService) Delete() error {
	_ = exec.Command("secret-tool", "clear", "service", k.service, "account", k.account).Run()
	return nil
}
