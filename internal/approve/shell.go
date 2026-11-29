package approve

import "strings"

// A word is one shell word after quote removal. quoted marks, byte for byte, which
// characters came from inside quotes or after a backslash (they are literal: no glob, no
// tilde, no brace expansion); dollar says the word holds a parameter expansion ($name,
// ${…}, $1, $?) that the shell substitutes, so its value is not what the hook sees.
type word struct {
	s      string
	quoted []bool
	dollar bool
}

// static reports whether the shell passes the word through as written: no expansion of
// any kind (parameter, glob, tilde, brace).
func (w word) static() bool {
	return !w.dollar && !w.hasGlob() && !w.tilde() && !w.hasBrace()
}

func (w word) hasGlob() bool {
	for i := 0; i < len(w.s); i++ {
		if !w.quoted[i] && (w.s[i] == '*' || w.s[i] == '?' || w.s[i] == '[') {
			return true
		}
	}
	return false
}

func (w word) tilde() bool { return len(w.s) > 0 && w.s[0] == '~' && !w.quoted[0] }

// hasBrace reports an unquoted {…} holding an unquoted , or .. — what bash brace-expands.
func (w word) hasBrace() bool {
	for i := 0; i < len(w.s); i++ {
		if w.s[i] != '{' || w.quoted[i] {
			continue
		}
		depth := 0
		for j := i; j < len(w.s); j++ {
			if w.quoted[j] {
				continue
			}
			switch w.s[j] {
			case '{':
				depth++
			case '}':
				depth--
			case ',':
				return true
			case '.':
				if j+1 < len(w.s) && w.s[j+1] == '.' && !w.quoted[j+1] {
					return true
				}
			}
			if depth == 0 {
				break
			}
		}
	}
	return false
}

// A redirect: op is one of > >> < <> (the only ones the lexer hands on; the rest defer).
type redir struct {
	op     string
	target word
}

// A segment is one simple command. sepBefore/sepAfter are the control operators around
// it ("" at either end of the command): && || ; | (an unquoted newline is a ;).
type segment struct {
	words     []word
	redirs    []redir
	sepBefore string
	sepAfter  string
}

// lex splits a command into simple commands the way bash would, or reports defer when it
// holds anything the hook will not reason about: command substitution ($(…), backticks,
// also inside double quotes), process substitution (<(…) >(…)), here-documents, ANSI-C
// or locale quoting ($'…' $"…"), a background or fd-duplicating & (&, &>, >&, 2>&1, as
// the Node hook deferred them), >| , subshell parentheses, unbalanced quotes, a trailing
// backslash, or control characters other than tab and newline.
//
// Unlike the first parser, every unquoted > or < is an operator wherever it stands
// (`echo x>/f` is a redirect), a backslash escapes the next character (`\"` is not a
// quote), and an unquoted newline separates commands.
func lex(cmd string) (segs []segment, deferred bool) {
	var (
		cur     segment
		w       word
		inWord  bool
		lastSep string
	)
	endWord := func() {
		if inWord {
			cur.words = append(cur.words, w)
		}
		w, inWord = word{}, false
	}
	add := func(c byte, quoted bool) {
		w.s += string([]byte{c})
		w.quoted = append(w.quoted, quoted)
		inWord = true
	}
	endSeg := func(sep string) {
		endWord()
		if len(cur.words) > 0 || len(cur.redirs) > 0 {
			cur.sepBefore = lastSep
			cur.sepAfter = sep
			segs = append(segs, cur)
		} else if len(segs) > 0 && sep != "" {
			// An empty command between two operators: keep the weaker operator so the
			// cd tracking never assumes an && that bash would not see.
			if segs[len(segs)-1].sepAfter == "&&" {
				segs[len(segs)-1].sepAfter = sep
			}
		}
		cur = segment{}
		if sep != "" {
			lastSep = sep
		}
	}
	isName := func(c byte) bool {
		return c == '_' || c == '{' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.IndexByte("@*#?$!-", c) >= 0
	}
	// assigning reports a ${…} expansion that may assign (${x=v}, ${x:=v}) or abort
	// (${x?}): a variable set here would change what a later command does.
	assigning := func(i int) bool {
		if i+1 >= len(cmd) || cmd[i+1] != '{' {
			return false
		}
		end := strings.IndexByte(cmd[i:], '}')
		return end < 0 || strings.ContainsAny(cmd[i:i+end], "=?")
	}
	// readWord lexes one word starting at i (used for a redirect target); it stops at a
	// blank or an operator character and returns the index after it.
	var readQuoted func(i int, single bool) (int, bool)
	readQuoted = func(i int, single bool) (int, bool) {
		// i is just past the opening quote.
		for ; i < len(cmd); i++ {
			c := cmd[i]
			if single {
				if c == '\'' {
					return i + 1, true
				}
				add(c, true)
				continue
			}
			switch {
			case c == '"':
				return i + 1, true
			case c == '`':
				return i, false
			case c == '$' && i+1 < len(cmd) && cmd[i+1] == '(':
				return i, false
			case c == '$' && i+1 < len(cmd) && isName(cmd[i+1]):
				if assigning(i) {
					return i, false
				}
				w.dollar = true
				add(c, true)
			case c == '\\' && i+1 < len(cmd) && strings.IndexByte("$`\"\\\n", cmd[i+1]) >= 0:
				i++
				if cmd[i] != '\n' {
					add(cmd[i], true)
				}
			default:
				add(c, true)
			}
		}
		return i, false // unbalanced
	}
	// wordChar handles one character of an unquoted word; ok=false means defer.
	wordChar := func(i int) (next int, ok bool) {
		c := cmd[i]
		switch {
		case c == '\\':
			if i+1 >= len(cmd) {
				return i, false
			}
			if cmd[i+1] == '\n' { // line continuation
				return i + 2, true
			}
			add(cmd[i+1], true)
			return i + 2, true
		case c == '\'':
			inWord = true
			return readQuoted(i+1, true)
		case c == '"':
			inWord = true
			return readQuoted(i+1, false)
		case c == '`':
			return i, false
		case c == '$':
			if i+1 < len(cmd) {
				switch d := cmd[i+1]; {
				case d == '(' || d == '\'' || d == '"':
					return i, false
				case isName(d):
					if assigning(i) {
						return i, false
					}
					w.dollar = true
				}
			}
			add(c, false)
			return i + 1, true
		case c == '(' || c == ')':
			return i, false
		}
		add(c, false)
		return i + 1, true
	}
	isBlank := func(c byte) bool { return c == ' ' || c == '\t' }
	isOp := func(c byte) bool { return strings.IndexByte(";&|<>\n", c) >= 0 }

	for i := 0; i < len(cmd); i++ {
		if c := cmd[i]; (c < 0x20 && c != '\t' && c != '\n' && c != '\r') || c == 0x7f {
			return nil, true // NUL and the like, quoted or not
		}
	}
	for i := 0; i < len(cmd); {
		c := cmd[i]
		if c < 0x20 && c != '\t' && c != '\n' || c == 0x7f {
			return nil, true
		}
		var d byte
		if i+1 < len(cmd) {
			d = cmd[i+1]
		}
		switch {
		case isBlank(c):
			endWord()
			i++
		case c == '#' && !inWord:
			// A comment, to the end of the line: bash ignores it, quotes and all, so a
			// quote in it must not swallow the next line.
			for i < len(cmd) && cmd[i] != '\n' {
				i++
			}
		case c == '\n' || c == ';':
			endSeg(";")
			i++
		case c == '&' && d == '&':
			endSeg("&&")
			i += 2
		case c == '&':
			return nil, true // background, &>, as Node deferred them
		case c == '|' && d == '|':
			endSeg("||")
			i += 2
		case c == '|':
			if d == '&' {
				return nil, true
			}
			endSeg("|")
			i++
		case c == '>' || c == '<':
			// An all-digit word right before the operator is its fd number.
			if inWord {
				digits := true
				for k := 0; k < len(w.s); k++ {
					if w.quoted[k] || w.s[k] < '0' || w.s[k] > '9' {
						digits = false
					}
				}
				if digits {
					w, inWord = word{}, false
				} else {
					endWord()
				}
			}
			op := string(c)
			i++
			if i < len(cmd) {
				switch n := cmd[i]; {
				case c == '>' && n == '>':
					op = ">>"
					i++
				case c == '<' && n == '>':
					op = "<>"
					i++
				case n == '&' || n == '(' || n == '|' || (c == '<' && n == '<'):
					return nil, true // fd dup, process substitution, >|, here-doc
				}
			}
			for i < len(cmd) && isBlank(cmd[i]) {
				i++
			}
			if i >= len(cmd) || isOp(cmd[i]) {
				return nil, true // a redirect with no target
			}
			w, inWord = word{}, false
			for i < len(cmd) && !isBlank(cmd[i]) && !isOp(cmd[i]) {
				if cmd[i] < 0x20 || cmd[i] == 0x7f {
					return nil, true
				}
				var ok bool
				if i, ok = wordChar(i); !ok {
					return nil, true
				}
			}
			cur.redirs = append(cur.redirs, redir{op: op, target: w})
			w, inWord = word{}, false
		default:
			var ok bool
			if i, ok = wordChar(i); !ok {
				return nil, true
			}
		}
	}
	endSeg("")
	return segs, false
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
