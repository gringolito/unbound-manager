package conf

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Statement is one setting of a configuration, as Unbound reads it.
type Statement struct {
	File string
	// Clause is the clause the setting is in, such as "server" or "stub-zone". It is empty outside
	// a clause.
	Clause string
	// Block numbers the clause, so that the settings of one can be told from the next one's.
	Block int
	Key   string
	// Values are as written, without their quotes. The slice is only valid during the call.
	Values []string
}

// Files is how Walk reaches the files of a configuration. Either method can return a *FileError to
// name a file or directory other than the one Walk asked for.
type Files interface {
	// Include returns the files that an include of pattern reads, in order.
	Include(pattern string) ([]string, error)
	Read(path string) ([]byte, error)
}

// FileError is a file that Walk can't follow.
type FileError struct {
	File string
	Err  error
}

func (e *FileError) Error() string { return fmt.Sprintf("%s: %v", e.File, e.Err) }

func (e *FileError) Unwrap() error { return e.Err }

var errIncludeDepth = errors.New("included files form a cycle or nest too deeply")

const maxIncludeDepth = 100

const (
	serverClause   = "server"
	stubZoneClause = "stub-zone"
)

// Walk calls visit for each setting of the configuration at path and of every file it includes, in
// the order Unbound reads them. It follows Unbound's lexer: line breaks mean nothing, an include
// can stand anywhere, and include-toplevel ends the clause. visit runs before the includes that
// follow its statement, so Include can depend on earlier settings.
func Walk(path string, files Files, visit func(Statement)) error {
	w := walker{files: files, visit: visit}

	if err := w.file(path); err != nil {
		return err
	}

	if w.missing > 0 {
		return &FileError{File: w.statement.File, Err: fmt.Errorf("%s without its value: %w", w.statement.Key, errSyntax)}
	}

	return nil
}

type walker struct {
	files Files
	visit func(Statement)
	// open is the files being read, the innermost last.
	open      []string
	statement Statement
	// missing is how many values the current setting still needs.
	missing int
}

func (w *walker) file(path string) error {
	if len(w.open) == maxIncludeDepth || slices.Contains(w.open, path) {
		return &FileError{File: path, Err: errIncludeDepth}
	}

	data, err := w.files.Read(path)
	if err != nil {
		return &FileError{File: path, Err: err}
	}

	w.open = append(w.open, path)
	defer func() { w.open = w.open[:len(w.open)-1] }()

	rest := string(data)

	for {
		rest = skipBlank(rest)

		switch {
		case rest == "":
			return nil
		case rest[0] == '#':
			_, rest, _ = strings.Cut(rest, "\n")
			continue
		}

		var include string

		if w.missing > 0 {
			include, rest, err = w.value(path, rest)
		} else {
			include, rest, err = w.keyword(path, rest)
		}

		if err != nil {
			return &FileError{File: path, Err: err}
		}

		if include == "" {
			continue
		}

		if rest, err = w.include(include, rest); err != nil {
			if _, ok := errors.AsType[*FileError](err); ok {
				return err
			}

			return &FileError{File: path, Err: err}
		}
	}
}

func (w *walker) keyword(path, s string) (include, rest string, err error) {
	end, ok := scan(s, ":\"' \t\r\n")
	if !ok || end == len(s) || s[end] != ':' {
		return "", "", fmt.Errorf("expected a setting: %w", errSyntax)
	}

	key, rest := s[:end], s[end+1:]

	switch key {
	case "include", includeKey:
		return key, rest, nil
	case serverClause, stubZoneClause, "forward-zone", "auth-zone", "view", "rpz", "python", "dynlib",
		"remote-control", "cachedb", "ipset", "dnscrypt", "dnstap":
		w.statement.Clause = key
		w.statement.Block++

		return "", rest, nil
	}

	w.statement.File = path
	w.statement.Key = key
	w.statement.Values = w.statement.Values[:0]

	switch key {
	case "access-control", "interface-action", "local-zone", "wait-limit-netblock",
		"wait-limit-cookie-netblock", "local-zone-tag", "access-control-tag", "access-control-view",
		"interface-tag", "interface-view", "ratelimit-for-domain", "ratelimit-below-domain",
		"response-ip-tag", "response-ip", "response-ip-data", "tcp-connection-limit",
		"edns-client-string":
		w.missing = 2
	case "access-control-tag-action", "access-control-tag-data", "interface-tag-action",
		"interface-tag-data", "local-zone-override":
		w.missing = 3
	default:
		w.missing = 1
	}

	return "", rest, nil
}

func (w *walker) value(path, s string) (include, rest string, err error) {
	var value string

	if s[0] == '"' || s[0] == '\'' {
		value, rest, err = quoted(s)
	} else {
		value, rest, err = unquoted(s)
		if value == "include:" || value == includeKey+":" {
			return strings.TrimSuffix(value, ":"), rest, nil
		}
	}

	if err != nil {
		return "", "", err
	}

	w.statement.Values = append(w.statement.Values, value)
	w.missing--

	if w.missing == 0 {
		w.statement.File = path
		w.visit(w.statement)
	}

	return "", rest, nil
}

func (w *walker) include(directive, s string) (rest string, err error) {
	var pattern string

	// Comments aren't recognized between an include and its file name.
	s = skipBlank(s)

	if strings.HasPrefix(s, `"`) {
		pattern, rest, err = quoted(s)
	} else {
		pattern, rest, err = unquoted(s)
	}

	if err != nil {
		return "", err
	}

	if pattern == "" {
		return "", fmt.Errorf("%s without a file name: %w", directive, errSyntax)
	}

	paths, err := w.files.Include(pattern)
	if err != nil {
		return "", err
	}

	toplevel := directive == includeKey
	if toplevel {
		w.statement.Clause = ""
	}

	for _, path := range paths {
		if err := w.file(path); err != nil {
			return "", err
		}

		if toplevel {
			w.statement.Clause = ""
		}
	}

	return rest, nil
}

// unquoted reads the word at the start of s, which keeps its backslashes.
func unquoted(s string) (value, rest string, err error) {
	end, ok := scan(s, "\"' \t\r\n")
	if !ok {
		return "", "", fmt.Errorf("stray backslash: %w", errSyntax)
	}

	return s[:end], s[end:], nil
}

func skipBlank(s string) string { return strings.TrimLeft(s, " \t\r\n") }

// scan returns the length of the word at the start of s, which ends before the first byte in stop.
// A backslash keeps the byte after it in the word, and it must have one on the same line.
func scan(s, stop string) (int, bool) {
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			if i+1 == len(s) || s[i+1] == '\n' {
				return 0, false
			}

			i++
		case strings.IndexByte(stop, s[i]) >= 0:
			return i, true
		}
	}

	return len(s), true
}

// quoted reads the quoted string at the start of s, which keeps its backslashes.
func quoted(s string) (value, rest string, err error) {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case s[0]:
			return s[1:i], s[i+1:], nil
		case '\\':
			if i+1 < len(s) && s[i+1] != '\n' {
				i++
			}
		case '\n', '\r':
			return "", "", fmt.Errorf("line break in a quoted string: %w", errSyntax)
		}
	}

	return "", "", fmt.Errorf("unterminated quoted string: %w", errSyntax)
}
