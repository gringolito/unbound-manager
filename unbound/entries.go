package unbound

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/gringolito/unbound-manager/conf"
)

var (
	ErrNotFound = errors.New("no such entry")

	errRepeated = errors.New("declared twice")
)

// ExistsError is an entry that File already declares.
type ExistsError struct{ File string }

func (e *ExistsError) Error() string { return "already declared in " + e.File }

// UnreadableError is a part of the configuration that isn't valid, or that the service or Unbound
// may not be able to read.
type UnreadableError struct {
	File string
	Err  error
}

func (e *UnreadableError) Error() string { return fmt.Sprintf("read %s: %v", e.File, e.Err) }

func (e *UnreadableError) Unwrap() error { return e.Err }

type settingsFile struct {
	name     string
	settings conf.Settings
}

// yagni: reads every managed file on each request; cache them if reads get slow.
func (m *Manager) settingsFiles() ([]settingsFile, error) {
	managed, err := m.confirmedFiles()
	if err != nil {
		return nil, err
	}

	files := make([]settingsFile, len(managed))

	for i, file := range managed {
		settings, err := conf.Parse(file.data)
		if err != nil {
			return nil, &UnreadableError{File: filepath.Join(m.dir, file.name), Err: err}
		}

		files[i] = settingsFile{name: file.name, settings: settings}
	}

	// Unbound silently ignores one of two declarations, so the entries wouldn't show what it uses.
	// A file that declares an entry twice is unreadable whichever kind of entry was asked for.
	if err := errors.Join(stubZones.unique(m.dir, files), accessControlRules.unique(m.dir, files)); err != nil {
		return nil, err
	}

	return files, nil
}

// entries is a kind of setting that is a list of entries, each told apart by its key.
type entries[T any, K comparable] struct {
	// file is where new entries go. Entries added by hand can be in any managed file.
	file string
	list func(*conf.Settings) *[]T
	key  func(T) K
	// elsewhere fails when a file the service doesn't own declares the key.
	elsewhere func(*Manager, K) error
	// zone is the zone whose cached answers a change to the key outdates. Nil when there is none.
	zone func(K) conf.Name
}

func (e entries[T, K]) unique(dir string, files []settingsFile) error {
	seen := map[K]bool{}

	for i := range files {
		for _, entry := range *e.list(&files[i].settings) {
			key := e.key(entry)
			if seen[key] {
				return &UnreadableError{
					File: filepath.Join(dir, files[i].name), Err: fmt.Errorf("%w: %v", errRepeated, key),
				}
			}

			seen[key] = true
		}
	}

	return nil
}

// locate returns the file that holds the entry and the entry's place in it.
func (e entries[T, K]) locate(files []settingsFile, key K) (*settingsFile, int, bool) {
	for i := range files {
		j := slices.IndexFunc(*e.list(&files[i].settings), func(entry T) bool { return e.key(entry) == key })
		if j >= 0 {
			return &files[i], j, true
		}
	}

	return nil, 0, false
}

func (e entries[T, K]) edit(file string, settings conf.Settings, key K) edit {
	result := edit{file: file, content: settings.Render()}
	if e.zone != nil {
		result.zone = e.zone(key)
	}

	return result
}

func (e entries[T, K]) all(m *Manager) ([]T, error) {
	files, err := m.settingsFiles()
	if err != nil {
		return nil, err
	}

	var all []T
	for i := range files {
		all = append(all, *e.list(&files[i].settings)...)
	}

	return all, nil
}

func (e entries[T, K]) find(m *Manager, key K) (T, error) {
	var none T

	files, err := m.settingsFiles()
	if err != nil {
		return none, err
	}

	file, i, found := e.locate(files, key)
	if !found {
		return none, ErrNotFound
	}

	return (*e.list(&file.settings))[i], nil
}

func (e entries[T, K]) create(ctx context.Context, m *Manager, entry T) error {
	key := e.key(entry)

	return m.change(ctx, func() (edit, error) {
		files, err := m.settingsFiles()
		if err != nil {
			return edit{}, err
		}

		if file, _, found := e.locate(files, key); found {
			return edit{}, &ExistsError{File: filepath.Join(m.dir, file.name)}
		}

		if err := e.elsewhere(m, key); err != nil {
			return edit{}, err
		}

		var settings conf.Settings

		if i := slices.IndexFunc(files, func(f settingsFile) bool { return f.name == e.file }); i >= 0 {
			settings = files[i].settings
		}

		list := e.list(&settings)
		*list = append(*list, entry)

		return e.edit(e.file, settings, key), nil
	})
}

func (e entries[T, K]) update(ctx context.Context, m *Manager, entry T) error {
	key := e.key(entry)

	return m.change(ctx, func() (edit, error) {
		files, err := m.settingsFiles()
		if err != nil {
			return edit{}, err
		}

		file, i, found := e.locate(files, key)
		if !found {
			return edit{}, ErrNotFound
		}

		if err := e.elsewhere(m, key); err != nil {
			return edit{}, err
		}

		(*e.list(&file.settings))[i] = entry

		return e.edit(file.name, file.settings, key), nil
	})
}

func (e entries[T, K]) delete(ctx context.Context, m *Manager, key K) error {
	return m.change(ctx, func() (edit, error) {
		files, err := m.settingsFiles()
		if err != nil {
			return edit{}, err
		}

		file, i, found := e.locate(files, key)
		if !found {
			return edit{}, ErrNotFound
		}

		list := e.list(&file.settings)
		*list = slices.Delete(*list, i, i+1)

		return e.edit(file.name, file.settings, key), nil
	})
}
