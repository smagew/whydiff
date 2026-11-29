package core

import (
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	"github.com/smagew/whydiff/internal/jsstr"
)

// NumberToString is JS Number.prototype.toString(): shortest round-trip digits, plain notation
// for 1e-7 < |x| < 1e21, exponent notation outside it, and "0" for -0.
func NumberToString(x float64) string {
	switch {
	case math.IsNaN(x):
		return "NaN"
	case math.IsInf(x, 1):
		return "Infinity"
	case math.IsInf(x, -1):
		return "-Infinity"
	case x == 0:
		return "0"
	}
	sign := ""
	if x < 0 {
		sign, x = "-", -x
	}
	e := strconv.FormatFloat(x, 'e', -1, 64) // d.ddddde±XX
	mant, expS, _ := strings.Cut(e, "e")
	digits := strings.Replace(mant, ".", "", 1)
	exp, _ := strconv.Atoi(expS)
	k, n := len(digits), exp+1
	switch {
	case k <= n && n <= 21:
		return sign + digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		return sign + digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		return sign + "0." + strings.Repeat("0", -n) + digits
	}
	es := "+"
	if n-1 < 0 {
		es = "-"
	}
	m := digits[:1]
	if k > 1 {
		m += "." + digits[1:]
	}
	return sign + m + "e" + es + strconv.Itoa(abs(n-1))
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// ToFixed is Number.prototype.toFixed(f): the decimal nearest the EXACT binary value, a tie
// going to the larger magnitude. strconv rounds ties to even, so 0.25.toFixed(1) would read
// "0.2" in Go and "0.3" in JS.
func ToFixed(x float64, f int) string {
	if math.IsNaN(x) {
		return "NaN"
	}
	if math.Abs(x) >= 1e21 || math.IsInf(x, 0) {
		return NumberToString(x)
	}
	sign := ""
	if x < 0 {
		sign, x = "-", -x
	}
	v := new(big.Float).SetPrec(2048).SetFloat64(x)
	v.Mul(v, new(big.Float).SetPrec(2048).SetFloat64(math.Pow10(f)))
	v.Add(v, big.NewFloat(0.5).SetPrec(2048))
	n, _ := v.Int(nil) // truncates toward zero == floor for a positive value
	m := n.String()
	if f > 0 {
		if len(m) <= f {
			m = strings.Repeat("0", f+1-len(m)) + m
		}
		m = m[:len(m)-f] + "." + m[len(m)-f:]
	}
	if sign == "-" && strings.Trim(m, "0.") == "" {
		// (-0.01).toFixed(1) is "-0.0" in JS: the sign comes from x < 0, not from the result.
		return "-" + m
	}
	return sign + m
}

// Round is Math.round: halves go toward +Infinity.
func Round(x float64) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) {
		return x
	}
	r := math.Floor(x)
	if x-r >= 0.5 {
		r++
	}
	if r == 0 && math.Signbit(x) {
		return math.Copysign(0, -1)
	}
	return r
}

// MinJS / MaxJS are Math.min / Math.max: NaN wins.
func MinJS(a, b float64) float64 {
	if math.IsNaN(a) || math.IsNaN(b) {
		return math.NaN()
	}
	return math.Min(a, b)
}

func MaxJS(a, b float64) float64 {
	if math.IsNaN(a) || math.IsNaN(b) {
		return math.NaN()
	}
	return math.Max(a, b)
}

var (
	decLiteral = regexp.MustCompile(`^[+-]?(Infinity|([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?)$`)
	hexLiteral = regexp.MustCompile(`^0[xX][0-9a-fA-F]+$|^0[oO][0-7]+$|^0[bB][01]+$`)
)

// ParseNumber is Number(s) for a string: trimmed, "" is 0, 0x/0o/0b integers, Infinity, and
// NaN for anything else (strconv would also take "inf", "1_000" or hex floats).
func ParseNumber(s string) float64 {
	s = jsstr.Trim(s)
	if s == "" {
		return 0
	}
	if hexLiteral.MatchString(s) {
		base := map[byte]int{'x': 16, 'X': 16, 'o': 8, 'O': 8, 'b': 2, 'B': 2}[s[1]]
		n, ok := new(big.Int).SetString(s[2:], base)
		if !ok {
			return math.NaN()
		}
		f, _ := new(big.Float).SetInt(n).Float64()
		return f
	}
	if !decLiteral.MatchString(s) {
		return math.NaN()
	}
	switch strings.TrimLeft(s, "+") {
	case "Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	f, _ := strconv.ParseFloat(s, 64)
	return f
}
