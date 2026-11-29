//go:build darwin

package desktop

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// keychain keeps the secret as a generic password in the user's login keychain, through the
// system's own `security` tool (no cgo, no extra dependency). The secret is handed to it on
// stdin (`security -i`), never on a command line another process could read.
type keychain struct{ service, account string }

const securityTool = "/usr/bin/security"

// NewKeyring returns the platform keyring under service/account.
func NewKeyring(service, account string) Keyring { return keychain{service, account} }

func (k keychain) Available() bool {
	_, err := os.Stat(securityTool)
	return err == nil
}

// errSecItemNotFound is the exit status `security` gives when there is no such item.
const errSecItemNotFound = 44

func (k keychain) Get() (string, error) {
	out, err := exec.Command(securityTool, "find-generic-password", "-s", k.service, "-a", k.account, "-w").Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == errSecItemNotFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("keychain: %w", err)
	}
	return strings.TrimRight(string(out), "\r\n"), nil
}

func (k keychain) Set(secret string) error {
	if err := plainSecret(secret); err != nil {
		return err
	}
	cmd := exec.Command(securityTool, "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %q -a %q -l %q -w %q\n", k.service, k.account, k.service, secret))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("keychain: could not store the token: %s", strings.TrimSpace(stderr.String()+" "+err.Error()))
	}
	// `security -i` exits 0 even when a command inside it failed; read the item back.
	got, err := k.Get()
	if err != nil || got != secret {
		return fmt.Errorf("keychain: the token did not reach the keychain %s", strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (k keychain) Delete() error {
	err := exec.Command(securityTool, "delete-generic-password", "-s", k.service, "-a", k.account).Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == errSecItemNotFound {
		return nil
	}
	return err
}
