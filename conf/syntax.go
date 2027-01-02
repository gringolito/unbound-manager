package conf

import (
	"errors"
	"strings"
)

var errSyntax = errors.New("unsupported syntax")

// splitKey reads the key of a "key: values" line and returns what follows it. Blank and comment
// lines have an empty key.
func splitKey(line string) (key, rest string, err error) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return "", "", nil
	}

	key, rest, found := strings.Cut(line, ":")
	if !found || strings.ContainsAny(key, " \t\"'#") {
		return "", "", errSyntax
	}

	return key, strings.TrimSpace(rest), nil
}

// splitValue reads the next value of a line. It is empty when only a comment is left.
func splitValue(s string) (value, rest string, err error) {
	switch {
	case s == "" || s[0] == '#':
		return "", "", nil
	case s[0] == '"' || s[0] == '\'':
		end := strings.IndexByte(s[1:], s[0])
		if end < 0 {
			return "", "", errSyntax
		}

		value, rest = s[1:end+1], s[end+2:]
	default:
		end := strings.IndexAny(s, " \t")
		if end < 0 {
			end = len(s)
		}

		value, rest = s[:end], s[end:]
	}

	return value, strings.TrimSpace(rest), nil
}

// lastValue reads a value that ends its line.
func lastValue(s string) (string, error) {
	value, rest, err := splitValue(s)
	if err != nil {
		return "", err
	}

	if rest != "" && rest[0] != '#' {
		return "", errSyntax
	}

	return value, nil
}
