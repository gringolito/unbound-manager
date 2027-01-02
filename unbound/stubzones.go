package unbound

import (
	"context"

	"github.com/gringolito/unbound-manager/conf"
)

var stubZones = entries[conf.StubZone, conf.Name]{
	file:      "stub-zones.conf",
	list:      func(s *conf.Settings) *[]conf.StubZone { return &s.StubZones },
	key:       func(z conf.StubZone) conf.Name { return z.Name },
	elsewhere: (*Manager).stubZoneElsewhere,
	zone:      func(name conf.Name) conf.Name { return name },
}

func (m *Manager) StubZones() ([]conf.StubZone, error) { return stubZones.all(m) }

func (m *Manager) FindStubZone(name conf.Name) (conf.StubZone, error) { return stubZones.find(m, name) }

func (m *Manager) CreateStubZone(ctx context.Context, zone conf.StubZone) error {
	return stubZones.create(ctx, m, zone)
}

func (m *Manager) UpdateStubZone(ctx context.Context, zone conf.StubZone) error {
	return stubZones.update(ctx, m, zone)
}

func (m *Manager) DeleteStubZone(ctx context.Context, name conf.Name) error {
	return stubZones.delete(ctx, m, name)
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
