package approve

import "strings"

// ── sed ────────────────────────────────────────────────────────────────────────

// sedOK allows sed with print-only flags and scripts without a command that writes or
// runs: no -i/-I/--in-place, no -f (a script the hook cannot read), and in the script
// no w/W/e command, no w/e flag on s. Options are an allowlist across GNU and BSD sed.
func sedOK(ws []word) bool {
	if anyDynamic(ws) {
		return false
	}
	var scripts []string
	haveE, opts := false, true
	operands := 0
	for i := 1; i < len(ws); i++ {
		s := ws[i].s
		next := func() (string, bool) {
			if i+1 >= len(ws) {
				return "", false
			}
			i++
			return ws[i].s, true
		}
		switch {
		case opts && s == "--":
			opts = false
		case opts && strings.HasPrefix(s, "--"):
			name, val, hasVal := strings.Cut(s[2:], "=")
			switch name {
			case "quiet", "silent", "regexp-extended", "posix", "debug", "null-data", "zero-terminated",
				"separate", "unbuffered", "sandbox":
			case "line-length":
				if !hasVal {
					if _, ok := next(); !ok {
						return false
					}
				}
			case "expression":
				if !hasVal {
					var ok bool
					if val, ok = next(); !ok {
						return false
					}
				}
				scripts, haveE = append(scripts, val), true
			default:
				return false
			}
		case opts && strings.HasPrefix(s, "-") && s != "-":
			for j := 1; j < len(s); j++ {
				c := s[j]
				if strings.IndexByte("nErusz", c) >= 0 {
					continue
				}
				if c == 'e' || c == 'l' {
					val := s[j+1:]
					if val == "" {
						var ok bool
						if val, ok = next(); !ok {
							return false
						}
					}
					if c == 'e' {
						scripts, haveE = append(scripts, val), true
					}
					break
				}
				return false // i, I, f and anything unknown
			}
		default:
			if !haveE && operands == 0 {
				scripts = append(scripts, s)
			}
			operands++
		}
	}
	if len(scripts) == 0 {
		return false
	}
	for _, sc := range scripts {
		// GNU sed ends a regex at the first unescaped delimiter; BSD sed skips over a
		// bracket expression first. Both readings must be safe.
		if !sedScriptOK(sc, false) || !sedScriptOK(sc, true) {
			return false
		}
	}
	return true
}

// sedScriptOK parses a sed script far enough to see every command letter and every s
// flag. brackets selects the BSD reading of a delimited regex.
func sedScriptOK(s string, brackets bool) bool {
	i := 0
	// delimited reads up to the unescaped delimiter d, returning the index after it.
	delimited := func(d byte, regex bool) bool {
		for i < len(s) {
			c := s[i]
			switch {
			case c == '\\':
				i += 2
				continue
			case c == d:
				i++
				return true
			case c == '\n' && regex:
				return false
			case c == '[' && regex && brackets:
				// BSD: a bracket expression may hold the delimiter.
				j := i + 1
				if j < len(s) && s[j] == '^' {
					j++
				}
				if j < len(s) && s[j] == ']' {
					j++
				}
				for j < len(s) && s[j] != ']' {
					if s[j] == '[' && j+1 < len(s) && strings.IndexByte(":.=", s[j+1]) >= 0 {
						end := strings.Index(s[j+2:], string(s[j+1])+"]")
						if end < 0 {
							return false
						}
						j += 2 + end + 2
						continue
					}
					j++
				}
				if j >= len(s) {
					return false
				}
				i = j + 1
				continue
			}
			i++
		}
		return false
	}
	toEOL := func() {
		for i < len(s) && s[i] != '\n' {
			if s[i] == '\\' {
				i++
			}
			i++
		}
	}
	skipSpace := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
	}
	digits := func() {
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	}
	addr := func() bool {
		switch {
		case i < len(s) && s[i] >= '0' && s[i] <= '9':
			digits()
			if i < len(s) && s[i] == '~' {
				i++
				digits()
			}
		case i < len(s) && s[i] == '$':
			i++
		case i < len(s) && s[i] == '/':
			i++
			if !delimited('/', true) {
				return false
			}
		case i+1 < len(s) && s[i] == '\\':
			d := s[i+1]
			i += 2
			if !delimited(d, true) {
				return false
			}
		default:
			return true
		}
		for i < len(s) && (s[i] == 'I' || s[i] == 'M') {
			i++
		}
		return true
	}
	for {
		for i < len(s) && strings.IndexByte(" \t\n;}", s[i]) >= 0 {
			i++
		}
		if i >= len(s) {
			return true
		}
		if s[i] == '#' {
			toEOL()
			continue
		}
		if !addr() {
			return false
		}
		skipSpace()
		if i < len(s) && s[i] == ',' {
			i++
			skipSpace()
			if i < len(s) && (s[i] == '+' || s[i] == '~') {
				i++
				digits()
			} else if !addr() {
				return false
			}
		}
		skipSpace()
		for i < len(s) && s[i] == '!' {
			i++
			skipSpace()
		}
		if i >= len(s) {
			return false
		}
		cmd := s[i]
		i++
		switch cmd {
		case '{':
		case 'p', 'P', 'n', 'N', 'd', 'D', 'g', 'G', 'h', 'H', 'x', '=', 'z', 'F', 'l', 'q', 'Q', 'L':
			skipSpace()
			digits()
		case ':', 'b', 't', 'T', 'v':
			for i < len(s) && s[i] != '\n' && s[i] != ';' {
				i++
			}
		case 'a', 'i', 'c', 'r', 'R':
			toEOL() // text, or a file to read
		case 's':
			if i >= len(s) || s[i] == '\\' || s[i] == '\n' {
				return false
			}
			d := s[i]
			i++
			if !delimited(d, true) || !delimited(d, false) {
				return false
			}
		flags:
			for i < len(s) {
				switch c := s[i]; {
				case strings.IndexByte("gpiImM", c) >= 0 || (c >= '0' && c <= '9'):
					i++
				case strings.IndexByte(" \t\n;}#", c) >= 0:
					break flags
				default:
					return false // w (write a file), e (run the pattern space), anything unknown
				}
			}
		case 'y':
			if i >= len(s) || s[i] == '\\' || s[i] == '\n' {
				return false
			}
			d := s[i]
			i++
			if !delimited(d, false) || !delimited(d, false) {
				return false
			}
		default:
			return false // w, W, e and anything unknown
		}
	}
}

// ── awk ────────────────────────────────────────────────────────────────────────

// awkOK allows awk with -F/-v only and a program that cannot run or write: no system(),
// no pipe (`print | cmd`, `cmd | getline`, |&), no output redirection in print/printf,
// no gawk @-directive or /inet special file, no -f/-i/-l/-E (code the hook cannot read).
// `getline < file` reads and stays allowed; > outside print is a comparison.
func awkOK(ws []word) bool {
	if anyDynamic(ws) {
		return false
	}
	i := 1
	for ; i < len(ws); i++ {
		s := ws[i].s
		if s == "--" {
			i++
			break
		}
		if !strings.HasPrefix(s, "-") || s == "-" {
			break
		}
		switch {
		case s == "-F" || s == "-v":
			i++
		case strings.HasPrefix(s, "-F") || strings.HasPrefix(s, "-v"):
		case strings.HasPrefix(s, "--field-separator=") || strings.HasPrefix(s, "--assign="):
		default:
			return false
		}
	}
	if i >= len(ws) {
		return false
	}
	return awkProgramOK(ws[i].s)
}

func awkProgramOK(p string) bool {
	if strings.Contains(p, "system") || strings.Contains(p, "@") || strings.Contains(p, "/inet") {
		return false // also inside strings: no reading of them is worth the risk
	}
	// Words after which a / starts a regex even though they look like an operand.
	keyword := set("print", "printf", "return", "getline", "in", "do", "else", "case", "if", "while", "for")
	operand := false // the last token ends an operand, so a / divides
	inPrint, printDepth, depth := false, 0, 0
	for i := 0; i < len(p); {
		c := p[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			i++
		case c == '\\' && i+1 < len(p) && p[i+1] == '\n':
			i += 2
		case c == '#':
			for i < len(p) && p[i] != '\n' {
				i++
			}
		case c == '"':
			i++
			for i < len(p) && p[i] != '"' {
				if p[i] == '\\' {
					i++
				}
				i++
			}
			if i >= len(p) {
				return false
			}
			i++
			operand = true
		case c == '/' && !operand:
			i++
			inBracket := false
			for i < len(p) && (inBracket || p[i] != '/') {
				switch p[i] {
				case '\\':
					i++
				case '[':
					inBracket = true
				case ']':
					inBracket = false
				case '\n':
					return false
				}
				i++
			}
			if i >= len(p) {
				return false
			}
			i++
			operand = true
		case c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'):
			j := i
			for j < len(p) && (p[j] == '_' || (p[j] >= 'a' && p[j] <= 'z') || (p[j] >= 'A' && p[j] <= 'Z') || (p[j] >= '0' && p[j] <= '9')) {
				j++
			}
			id := p[i:j]
			i = j
			if id == "print" || id == "printf" {
				inPrint, printDepth = true, depth
			}
			operand = !keyword[id]
		case c >= '0' && c <= '9' || c == '.':
			for i < len(p) && (p[i] >= '0' && p[i] <= '9' || p[i] == '.' || p[i] == 'e' || p[i] == 'E' || p[i] == 'x' ||
				p[i] >= 'a' && p[i] <= 'f' || p[i] >= 'A' && p[i] <= 'F') {
				i++
			}
			operand = true
		case c == '|':
			if i+1 < len(p) && p[i+1] == '|' {
				i += 2
				operand = false
				continue
			}
			return false // a pipe to or from a command, or |&
		case c == '>':
			if i+1 < len(p) && p[i+1] == '=' {
				i += 2
				operand = false
				continue
			}
			if inPrint && depth == printDepth {
				return false // print > file, print >> file
			}
			i++
			operand = false
		case c == '(' || c == '[':
			depth++
			i++
			operand = false
		case c == ')' || c == ']':
			depth--
			i++
			operand = true
		case c == '+' || c == '-':
			if i+1 < len(p) && p[i+1] == c {
				// ++/--: postfix ends an operand, prefix starts one; either way a / after
				// it is read as division, the reading that scans more code.
				i += 2
				operand = true
				continue
			}
			i++
			operand = false
		case c == '$':
			i++
			operand = false
		case c == ';' || c == '\n' || c == '{' || c == '}':
			inPrint = false
			i++
			operand = false
		default:
			i++
			operand = false
		}
	}
	return true
}
