//go:build windows

package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

// dpapi encrypts the secret with the Windows Data Protection API (bound to this user's logon)
// and keeps only the ciphertext, in a file under the app's config directory — the same model
// as Electron's safeStorage on Windows.
type dpapi struct{ file string }

// NewKeyring returns the platform keyring under service/account.
func NewKeyring(service, account string) Keyring {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = os.TempDir()
	}
	return dpapi{file: filepath.Join(dir, service, account+".dpapi")}
}

var (
	crypt32                = syscall.NewLazyDLL("crypt32.dll")
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procCryptProtectData   = crypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = crypt32.NewProc("CryptUnprotectData")
	procLocalFree          = kernel32.NewProc("LocalFree")
)

type dataBlob struct {
	cbData uint32
	pbData *byte
}

func blobOf(b []byte) *dataBlob {
	if len(b) == 0 {
		return &dataBlob{}
	}
	return &dataBlob{cbData: uint32(len(b)), pbData: &b[0]}
}

func (d *dataBlob) bytes() []byte {
	out := make([]byte, d.cbData)
	copy(out, unsafe.Slice(d.pbData, d.cbData))
	return out
}

const cryptprotectUIForbidden = 0x1

func (k dpapi) Available() bool { return crypt32.Load() == nil }

func (k dpapi) Get() (string, error) {
	enc, err := os.ReadFile(k.file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var out dataBlob
	r, _, e := procCryptUnprotectData.Call(uintptr(unsafe.Pointer(blobOf(enc))), 0, 0, 0, 0, cryptprotectUIForbidden, uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return "", e
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	return string(out.bytes()), nil
}

func (k dpapi) Set(secret string) error {
	if err := plainSecret(secret); err != nil {
		return err
	}
	var out dataBlob
	r, _, e := procCryptProtectData.Call(uintptr(unsafe.Pointer(blobOf([]byte(secret)))), 0, 0, 0, 0, cryptprotectUIForbidden, uintptr(unsafe.Pointer(&out)))
	if r == 0 {
		return e
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	if err := os.MkdirAll(filepath.Dir(k.file), 0o700); err != nil {
		return err
	}
	return os.WriteFile(k.file, out.bytes(), 0o600)
}

func (k dpapi) Delete() error {
	err := os.Remove(k.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
