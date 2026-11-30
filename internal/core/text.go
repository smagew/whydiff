package core

import (
	"os"
	"sort"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// DecodeUTF8 is Buffer.toString('utf8'): the WHATWG decoder, which replaces each maximal
// invalid subsequence with ONE U+FFFD. strings.ToValidUTF8 collapses a whole run into one and
// []rune(s) replaces byte by byte; both differ from Node on a truncated multi-byte character.
func DecodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	sb.Grow(len(b))
	need, seen := 0, 0
	var cp rune
	lower, upper := byte(0x80), byte(0xBF)
	for i := 0; i < len(b); i++ {
		c := b[i]
		if need == 0 {
			switch {
			case c <= 0x7F:
				sb.WriteByte(c)
			case c >= 0xC2 && c <= 0xDF:
				need, cp = 1, rune(c&0x1F)
			case c >= 0xE0 && c <= 0xEF:
				if c == 0xE0 {
					lower = 0xA0
				}
				if c == 0xED {
					upper = 0x9F
				}
				need, cp = 2, rune(c&0x0F)
			case c >= 0xF0 && c <= 0xF4:
				if c == 0xF0 {
					lower = 0x90
				}
				if c == 0xF4 {
					upper = 0x8F
				}
				need, cp = 3, rune(c&0x07)
			default:
				sb.WriteRune(utf8.RuneError)
			}
			continue
		}
		if c < lower || c > upper {
			need, seen, cp = 0, 0, 0
			lower, upper = 0x80, 0xBF
			sb.WriteRune(utf8.RuneError)
			i-- // the byte starts over
			continue
		}
		lower, upper = 0x80, 0xBF
		cp = cp<<6 | rune(c&0x3F)
		seen++
		if seen == need {
			sb.WriteRune(cp)
			need, seen, cp = 0, 0, 0
		}
	}
	if need != 0 {
		sb.WriteRune(utf8.RuneError)
	}
	return sb.String()
}

// LocaleCompare is a.localeCompare(b) as Node runs it: ICU collation for the process's
// default locale. That locale comes from the environment the way ICU reads it — LC_ALL, then
// LC_MESSAGES, then LANG (the first one SET wins, even if empty; LC_COLLATE plays no part);
// unset, "C" or "POSIX" mean en-US. So the order of a manifest depends on the user's locale
// in Node, and this keeps it so.
func LocaleCompare(a, b string) int {
	collOnce.Do(func() { coll = collate.New(LocaleTag(os.LookupEnv)) })
	return coll.CompareString(a, b)
}

var (
	collOnce sync.Once
	coll     *collate.Collator
)

// NewLocaleCompare is localeCompare under an explicit locale (tests check each locale against
// Node's order). A Collator is not safe for concurrent use; neither is the returned function.
func NewLocaleCompare(tag language.Tag) func(a, b string) int {
	c := collate.New(tag)
	return c.CompareString
}

// LocaleTag resolves ICU's default locale from environment variables.
func LocaleTag(lookup func(string) (string, bool)) language.Tag {
	v, set := "", false
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v, set = lookup(k); set {
			break
		}
	}
	if !set || v == "C" || v == "POSIX" {
		return language.AmericanEnglish
	}
	if i := strings.IndexAny(v, ".@"); i >= 0 {
		v = v[:i]
	}
	t, err := language.Parse(strings.ReplaceAll(v, "_", "-"))
	if err != nil {
		return language.Und
	}
	return t
}

// SortLocale is rows.sort((a, b) => key(a).localeCompare(key(b))) — stable, as V8's sort is.
func SortLocale[T any](s []T, key func(T) string) {
	sort.SliceStable(s, func(i, j int) bool { return LocaleCompare(key(s[i]), key(s[j])) < 0 })
}

// LessUTF16 is the comparison of Array.prototype.sort() without a comparator: UTF-16 code
// units, which differs from Go's byte order once characters above U+FFFF meet U+E000–U+FFFF.
func LessUTF16(a, b string) bool {
	ua, ub := utf16.Encode([]rune(a)), utf16.Encode([]rune(b))
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}

// SortUTF16 is s.sort() on strings.
func SortUTF16(s []string) { sort.SliceStable(s, func(i, j int) bool { return LessUTF16(s[i], s[j]) }) }

// ToUTF8Output is how Node writes a string to a stream or file: a lone surrogate becomes U+FFFD.
// Go strings in this package are already valid UTF-8 (lone surrogates became U+FFFD when they
// were made), so this only guards against stray invalid bytes.
func ToUTF8Output(s string) string { return strings.ToValidUTF8(s, string(utf8.RuneError)) }
