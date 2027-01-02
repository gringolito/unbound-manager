package unbound

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/gringolito/unbound-manager/conf"
)

// stubZonesFile is where new stub zones go. Zones added by hand can be in any managed file.
const stubZonesFile = "stub-zones.conf"

var (
	ErrNotFound = errors.New("no such entry")

	errRepeated = errors.New("stub zone declared twice")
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

type zoneFile struct {
	name  string
	zones []conf.StubZone
}

// yagni: reads every managed file on each request; cache them if reads get slow.
func (m *Manager) stubZoneFiles() ([]zoneFile, error) {
	managed, err := m.confirmedFiles()
	if err != nil {
		return nil, err
	}

	files := make([]zoneFile, 0, len(managed))
	seen := map[conf.Name]bool{}

	for _, file := range managed {
		unreadable := func(err error) error {
			return &UnreadableError{File: filepath.Join(m.dir, file.name), Err: err}
		}

		zones, err := conf.ParseStubZones(file.data)
		if err != nil {
			return nil, unreadable(err)
		}

		// Unbound silently ignores the second declaration, so the zones wouldn't show what it uses.
		for _, zone := range zones {
			if seen[zone.Name] {
				return nil, unreadable(fmt.Errorf("%w: %s", errRepeated, zone.Name))
			}

			seen[zone.Name] = true
		}

		files = append(files, zoneFile{name: file.name, zones: zones})
	}

	return files, nil
}

func find(files []zoneFile, name conf.Name) (zoneFile, int, bool) {
	for _, file := range files {
		i := slices.IndexFunc(file.zones, func(z conf.StubZone) bool { return z.Name == name })
		if i >= 0 {
			return file, i, true
		}
	}

	return zoneFile{}, 0, false
}

func (m *Manager) StubZones() ([]conf.StubZone, error) {
	files, err := m.stubZoneFiles()
	if err != nil {
		return nil, err
	}

	var zones []conf.StubZone
	for _, file := range files {
		zones = append(zones, file.zones...)
	}

	return zones, nil
}

func (m *Manager) FindStubZone(name conf.Name) (conf.StubZone, error) {
	files, err := m.stubZoneFiles()
	if err != nil {
		return conf.StubZone{}, err
	}

	file, i, found := find(files, name)
	if !found {
		return conf.StubZone{}, ErrNotFound
	}

	return file.zones[i], nil
}

func (m *Manager) CreateStubZone(ctx context.Context, zone conf.StubZone) error {
	return m.change(ctx, func() (edit, error) {
		files, err := m.stubZoneFiles()
		if err != nil {
			return edit{}, err
		}

		if file, _, found := find(files, zone.Name); found {
			return edit{}, &ExistsError{File: filepath.Join(m.dir, file.name)}
		}

		if err := m.stubZoneElsewhere(zone.Name); err != nil {
			return edit{}, err
		}

		var zones []conf.StubZone

		if i := slices.IndexFunc(files, func(f zoneFile) bool { return f.name == stubZonesFile }); i >= 0 {
			zones = files[i].zones
		}

		return edit{file: stubZonesFile, content: conf.RenderStubZones(append(zones, zone)), zone: zone.Name}, nil
	})
}

// stubZoneElsewhere fails when a file the service doesn't own has a zone of this name. Besides a
// second stub zone, Unbound uses a forward or authoritative zone instead of the stub zone, and a
// response policy zone that answers queries itself.
func (m *Manager) stubZoneElsewhere(name conf.Name) error {
	const rpz = "rpz"

	// The clause numbers of the response policy zones seen to have the name, and to answer.
	named, answering := 0, 0

	return m.declaredElsewhere(func(s conf.Statement) bool {
		switch s.Clause {
		case "stub-zone", "forward-zone", "auth-zone":
		case rpz:
			if s.Key == "for-downstream" && s.Values[0] == "yes" {
				answering = s.Block
				return named == s.Block
			}
		default:
			return false
		}

		if s.Key != "name" {
			return false
		}

		if declared, ok := conf.DeclaredName(s.Values[0]); !ok || declared != name {
			return false
		}

		named = s.Block

		return s.Clause != rpz || answering == s.Block
	})
}

func (m *Manager) UpdateStubZone(ctx context.Context, zone conf.StubZone) error {
	return m.change(ctx, func() (edit, error) {
		files, err := m.stubZoneFiles()
		if err != nil {
			return edit{}, err
		}

		file, i, found := find(files, zone.Name)
		if !found {
			return edit{}, ErrNotFound
		}

		if err := m.stubZoneElsewhere(zone.Name); err != nil {
			return edit{}, err
		}

		file.zones[i] = zone

		return edit{file: file.name, content: conf.RenderStubZones(file.zones), zone: zone.Name}, nil
	})
}

func (m *Manager) DeleteStubZone(ctx context.Context, name conf.Name) error {
	return m.change(ctx, func() (edit, error) {
		files, err := m.stubZoneFiles()
		if err != nil {
			return edit{}, err
		}

		file, i, found := find(files, name)
		if !found {
			return edit{}, ErrNotFound
		}

		content := conf.RenderStubZones(slices.Delete(file.zones, i, i+1))

		return edit{file: file.name, content: content, zone: name}, nil
	})
}
