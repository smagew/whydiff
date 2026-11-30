package desktop

import "errors"

// plainSecret refuses a token the keyring helpers could not pass through intact: GitHub tokens
// are printable ASCII without quotes or backslashes, so anything else is a paste accident.
func plainSecret(s string) error {
	for _, r := range s {
		if r < 0x21 || r > 0x7e || r == '"' || r == '\\' {
			return errors.New("that does not look like a GitHub token (unexpected characters)")
		}
	}
	return nil
}
