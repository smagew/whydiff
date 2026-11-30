// Package jsstr reproduces the JavaScript string semantics the Node generator relied on, where
// Go's differ: what counts as whitespace for String.prototype.trim and regex \s, and lengths
// measured in UTF-16 code units.
package jsstr

import (
	"strings"
	"unicode/utf16"
)

// IsSpace is JS's WhiteSpace + LineTerminator set (ECMA-262), which trim() and \s use. It is
// wider than ASCII (no-break space, the U+2000 block, the line separators, the BOM) and differs
// from unicode.IsSpace (which has U+0085 and lacks U+FEFF).
func IsSpace(r rune) bool {
	switch r {
	case '\t', '\n', 0x0b, '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// Trim is String.prototype.trim.
func Trim(s string) string { return strings.TrimFunc(s, IsSpace) }

// TrimStart is String.prototype.trimStart.
func TrimStart(s string) string { return strings.TrimLeftFunc(s, IsSpace) }

// TrimEnd is String.prototype.trimEnd.
func TrimEnd(s string) string { return strings.TrimRightFunc(s, IsSpace) }

// SpaceClass is IsSpace as a regexp character class body, for regexes ported from JS where \s
// matters: use "[" + SpaceClass + "]" in place of \s.
const SpaceClass = `\t\n\x0b\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

// Len is s.length: UTF-16 code units.
func Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// Slice is s.slice(start, end) for 0 <= start <= end, in UTF-16 code units. A surrogate pair cut
// in half yields the lone surrogate, as JS does; Go strings cannot hold one, so it becomes U+FFFD.
func Slice(s string, start, end int) string {
	u := utf16.Encode([]rune(s))
	if end > len(u) {
		end = len(u)
	}
	if start > end {
		start = end
	}
	return string(utf16.Decode(u[start:end]))
}
