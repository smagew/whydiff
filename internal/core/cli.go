package core

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Opt is the scripts' `opt(name)`: the argument after the first occurrence of name. found is
// false when name is absent or is the last argument (JS reads undefined there).
func Opt(args []string, name string) (val string, found bool) {
	for i, a := range args {
		if a == name {
			if i+1 < len(args) {
				return args[i+1], true
			}
			return "", false
		}
	}
	return "", false
}

// OptOr is `opt(name) || dflt`.
func OptOr(args []string, name, dflt string) string {
	if v, ok := Opt(args, name); ok && v != "" {
		return v
	}
	return dflt
}

// Resolve is path.resolve(p).
func Resolve(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return abs
}

// Basename is path.basename(p) (which gives "" for "/").
func Basename(p string) string {
	b := filepath.Base(p)
	if b == "/" || b == "." && p == "" {
		return ""
	}
	return b
}

// Log is console.log; Warn is console.error / console.warn.
func Log(a ...any)  { line(os.Stdout, a...) }
func Warn(a ...any) { line(os.Stderr, a...) }

func line(w io.Writer, a ...any) {
	s := fmt.Sprintln(a...)
	io.WriteString(w, ToUTF8Output(s))
}

// NodeFSError is the message Node gives a failed readFileSync, e.g.
// "ENOENT: no such file or directory, open 'x.json'" — the scripts print e.message.
func NodeFSError(err error, path string) string {
	var errno syscall.Errno
	if pe, ok := err.(*os.PathError); ok {
		if en, ok := pe.Err.(syscall.Errno); ok {
			errno = en
		}
	}
	switch errno {
	case syscall.ENOENT:
		return fmt.Sprintf("ENOENT: no such file or directory, open '%s'", path)
	case syscall.EACCES:
		return fmt.Sprintf("EACCES: permission denied, open '%s'", path)
	case syscall.EISDIR:
		return "EISDIR: illegal operation on a directory, read"
	}
	return err.Error()
}

// ReadJSONFile is JSON.parse(readFileSync(p, 'utf8')) with Node's error message on failure.
func ReadJSONFile(p string) (any, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("%s", NodeFSError(err, p))
	}
	return ParseJSON(b)
}
