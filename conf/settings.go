package conf

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
)

const header = "# Written by unbound-manager. A change through the API rewrites this file.\n"

// Settings is what one file of the managed directory holds.
type Settings struct {
	AccessControl []AccessControlRule
	StubZones     []StubZone
}

// Parse reads a managed file. Anything that Settings can't hold is an error, because rewriting the
// file would drop it.
func Parse(data []byte) (Settings, error) {
	var (
		settings Settings
		clause   string
	)

	number := 0

	for line := range strings.Lines(string(data)) {
		number++

		key, rest, err := splitKey(line)
		if err != nil {
			return Settings{}, fmt.Errorf("line %d: %w", number, err)
		}

		switch {
		case key == "":
		case key == serverClause || key == stubZoneClause:
			var value string

			if value, err = lastValue(rest); err == nil && value != "" {
				err = errSyntax
			}

			clause = key
			if key == stubZoneClause {
				settings.StubZones = append(settings.StubZones, StubZone{})
			}
		case clause == serverClause:
			err = settings.parseServer(key, rest)
		case clause == stubZoneClause:
			err = settings.StubZones[len(settings.StubZones)-1].parse(key, rest)
		default:
			err = errSyntax
		}

		if err != nil {
			return Settings{}, fmt.Errorf("line %d: %w", number, err)
		}
	}

	if slices.ContainsFunc(settings.StubZones, StubZone.incomplete) {
		return Settings{}, fmt.Errorf("stub zone without a name or an address: %w", errSyntax)
	}

	return settings, nil
}

// parseServer reads one setting of a server clause.
func (s *Settings) parseServer(key, rest string) error {
	if key != "access-control" {
		return errSyntax
	}

	rule, err := parseAccessControlRule(rest)
	if err != nil {
		return err
	}

	s.AccessControl = append(s.AccessControl, rule)

	return nil
}

// Render writes the file that Parse reads back as s.
func (s Settings) Render() []byte {
	b := bytes.NewBufferString(header)

	if len(s.AccessControl) > 0 {
		b.WriteString("server:\n")

		for _, rule := range s.AccessControl {
			fmt.Fprintf(b, "  access-control: %s %s\n", rule.Network, rule.Action)
		}
	}

	for _, zone := range s.StubZones {
		zone.render(b)
	}

	return b.Bytes()
}
