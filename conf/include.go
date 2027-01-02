package conf

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

var ErrNoInclude = errors.New("the managed directory isn't included")

const includeKey = "include-toplevel"

// ReplaceInclude returns the main configuration with the include of dir replaced by one include for
// each of files. The line count stays the same, so line numbers in Unbound's messages still match.
func ReplaceInclude(main []byte, dir string, files []string) ([]byte, error) {
	pattern := filepath.Join(dir, "*.conf")

	includes := make([]string, len(files))
	for i, file := range files {
		includes[i] = fmt.Sprintf("%s: \"%s\"", includeKey, file)
	}

	lines := strings.SplitAfter(string(main), "\n")
	found := false

	for i, line := range lines {
		key, rest, err := splitKey(line)
		if err != nil || key != includeKey {
			continue
		}

		if value, err := lastValue(rest); err != nil || value != pattern {
			continue
		}

		lines[i] = "\n"
		if !found {
			lines[i] = strings.Join(includes, " ") + "\n"
			found = true
		}
	}

	if !found {
		return nil, fmt.Errorf("%w: add %s: \"%s\"", ErrNoInclude, includeKey, pattern)
	}

	return []byte(strings.Join(lines, "")), nil
}
