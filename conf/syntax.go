package conf

import (
	"errors"
	"strings"
)

var errSyntax = errors.New("unsupported syntax")

// splitLine reads one "key: value" or "key:" line. Blank and comment lines have an empty key.
func splitLine(line string) (key, value string, err error) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] == '#' {
		return "", "", nil
	}

	key, rest, found := strings.Cut(line, ":")
	if !found || strings.ContainsAny(key, " \t\"'#") {
		return "", "", errSyntax
	}

	rest = strings.TrimSpace(rest)

	switch {
	case rest == "" || rest[0] == '#':
		return key, "", nil
	case rest[0] == '"' || rest[0] == '\'':
		end := strings.IndexByte(rest[1:], rest[0])
		if end < 0 {
			return "", "", errSyntax
		}

		value, rest = rest[1:end+1], rest[end+2:]
	default:
		end := strings.IndexAny(rest, " \t")
		if end < 0 {
			end = len(rest)
		}

		value, rest = rest[:end], rest[end:]
	}

	rest = strings.TrimSpace(rest)
	if rest != "" && rest[0] != '#' {
		return "", "", errSyntax
	}

	return key, value, nil
}
