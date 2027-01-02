package unbound

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/gringolito/unbound-manager/conf"
)

var errHomeInclude = errors.New(`an include starting with "~" depends on Unbound's home directory`)

// declaredElsewhere returns an ExistsError for the first statement that match accepts in Unbound's
// configuration, outside the managed files.
func (m *Manager) declaredElsewhere(match func(conf.Statement) bool) error {
	managed, err := m.root.Stat(".")
	if err != nil {
		return fmt.Errorf("unbound: %s: %w", m.dir, err)
	}

	// A relative include is read from the directory option, which defaults to the configuration's
	// own directory in Ubuntu's package and upstream.
	files := &configFiles{directory: filepath.Dir(m.config)}
	found := ""

	err = conf.Walk(m.config, files, func(s conf.Statement) {
		files.observe(s)

		if found == "" && match(s) && !isManaged(s.File, managed) {
			found = s.File
		}
	})

	if failure, ok := errors.AsType[*conf.FileError](err); ok {
		return &UnreadableError{File: failure.File, Err: failure.Err}
	}

	if err != nil {
		return fmt.Errorf("unbound: read the configuration: %w", err)
	}

	if found != "" {
		return &ExistsError{File: found}
	}

	return nil
}

// isManaged compares directories as files, which also covers a symlink or a bind mount.
func isManaged(path string, managed fs.FileInfo) bool {
	name := filepath.Base(path)
	if !strings.HasSuffix(name, ".conf") || strings.HasPrefix(name, ".") {
		return false
	}

	dir, err := os.Stat(filepath.Dir(path))

	return err == nil && os.SameFile(dir, managed)
}

// configFiles finds the files of a configuration as Unbound does.
type configFiles struct{ directory, chroot string }

// observe follows the options that change where later includes are read from.
func (f *configFiles) observe(s conf.Statement) {
	if s.Clause != "server" {
		return
	}

	switch s.Key {
	case "directory":
		if filepath.IsAbs(s.Values[0]) {
			f.directory = s.Values[0]
		} else {
			f.directory = filepath.Join(f.directory, s.Values[0])
		}
	case "chroot":
		f.chroot = strings.TrimSuffix(s.Values[0], "/")
	}
}

func (f *configFiles) Read(path string) ([]byte, error) { return os.ReadFile(path) } //nolint:gosec // Unbound's configuration

// Include leaves out files that don't exist, which unbound-checkconf reports.
func (f *configFiles) Include(pattern string) ([]string, error) {
	if strings.HasPrefix(pattern, "~") {
		return nil, errHomeInclude
	}

	if !filepath.IsAbs(pattern) {
		pattern = f.directory + "/" + pattern
	}

	patterns := []string{pattern}

	// Unbound reads a path outside its chroot as it is when it starts, and inside it on a reload.
	if f.chroot != "" && !strings.HasPrefix(pattern, f.chroot) {
		patterns = append(patterns, f.chroot+pattern)
	}

	var paths []string

	// Only these characters make Unbound expand a pattern.
	if !strings.ContainsAny(pattern, "*?[{~") {
		for _, p := range patterns {
			matches, err := existing(p)
			if err != nil {
				return nil, err
			}

			paths = append(paths, matches...)
		}

		return paths, nil
	}

	for _, p := range patterns {
		for _, alternative := range expandBraces(p) {
			matches, err := glob(alternative)
			if err != nil {
				return nil, err
			}

			paths = append(paths, matches...)
		}
	}

	return paths, nil
}

// expandBraces expands "{a,b}" as glob(3) does.
func expandBraces(pattern string) []string {
	open := strings.IndexByte(pattern, '{')
	if open < 0 {
		return []string{pattern}
	}

	depth, start := 0, open+1

	var alternatives []string

	for i := open; i < len(pattern); i++ {
		switch pattern[i] {
		case '{':
			depth++
		case ',':
			if depth == 1 {
				alternatives = append(alternatives, pattern[start:i])
				start = i + 1
			}
		case '}':
			depth--
			if depth > 0 {
				continue
			}

			var expanded []string

			for _, alternative := range append(alternatives, pattern[start:i]) {
				expanded = append(expanded, expandBraces(pattern[:open]+alternative+pattern[i+1:])...)
			}

			return expanded
		}
	}

	return []string{pattern}
}

// glob matches as glob(3) does. Unlike filepath.Glob it fails on a directory that it can't list,
// because the files in it would go unsearched.
func glob(pattern string) ([]string, error) {
	if !strings.ContainsAny(pattern, `*?[\`) {
		return existing(pattern)
	}

	slash := strings.LastIndexByte(pattern, '/')
	dir, base := pattern[:max(slash, 1)], pattern[slash+1:]
	// filepath.Match writes a negated class "[^a]".
	base = strings.ReplaceAll(base, "[!", "[^")

	dirs, err := glob(dir)
	if err != nil {
		return nil, err
	}

	var matches []string

	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if isAbsent(err) {
			continue
		}

		if err != nil {
			return nil, &conf.FileError{File: dir, Err: err}
		}

		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".") {
				continue
			}

			matched, err := filepath.Match(base, name)
			if err != nil {
				return nil, fmt.Errorf("include %s: %w", pattern, err)
			}

			if matched {
				matches = append(matches, filepath.Join(dir, name))
			}
		}
	}

	slices.Sort(matches)

	return matches, nil
}

func existing(path string) ([]string, error) {
	_, err := os.Stat(path)
	if isAbsent(err) {
		return nil, nil
	}

	if err != nil {
		return nil, &conf.FileError{File: path, Err: err}
	}

	return []string{path}, nil
}

func isAbsent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}
