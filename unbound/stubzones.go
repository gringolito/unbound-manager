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

// UnreadableError is a managed file that can't be read as settings, or that Unbound may not be able
// to read.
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
	names, err := m.files()
	if err != nil {
		return nil, err
	}

	files := make([]zoneFile, 0, len(names))
	seen := map[conf.Name]bool{}

	for _, name := range names {
		unreadable := func(err error) error {
			return &UnreadableError{File: filepath.Join(m.dir, name), Err: err}
		}

		data, err := m.root.ReadFile(name)
		if err != nil {
			return nil, unreadable(err)
		}

		zones, err := conf.ParseStubZones(data)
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

		files = append(files, zoneFile{name: name, zones: zones})
	}

	return files, nil
}

// find returns the file that declares the zone and the zone's position in it.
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

// yagni: changes aren't serialized, so simultaneous ones can lose an update (issue #5).
func (m *Manager) CreateStubZone(ctx context.Context, zone conf.StubZone) error {
	files, err := m.stubZoneFiles()
	if err != nil {
		return err
	}

	if file, _, found := find(files, zone.Name); found {
		return &ExistsError{File: filepath.Join(m.dir, file.name)}
	}

	var zones []conf.StubZone

	if i := slices.IndexFunc(files, func(f zoneFile) bool { return f.name == stubZonesFile }); i >= 0 {
		zones = files[i].zones
	}

	return m.apply(ctx, stubZonesFile, conf.RenderStubZones(append(zones, zone)), zone.Name)
}

func (m *Manager) UpdateStubZone(ctx context.Context, zone conf.StubZone) error {
	files, err := m.stubZoneFiles()
	if err != nil {
		return err
	}

	file, i, found := find(files, zone.Name)
	if !found {
		return ErrNotFound
	}

	file.zones[i] = zone

	return m.apply(ctx, file.name, conf.RenderStubZones(file.zones), zone.Name)
}

func (m *Manager) DeleteStubZone(ctx context.Context, name conf.Name) error {
	files, err := m.stubZoneFiles()
	if err != nil {
		return err
	}

	file, i, found := find(files, name)
	if !found {
		return ErrNotFound
	}

	return m.apply(ctx, file.name, conf.RenderStubZones(slices.Delete(file.zones, i, i+1)), name)
}
