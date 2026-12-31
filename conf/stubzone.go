package conf

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
)

type StubZone struct {
	Name      Name
	Addresses []Address
}

const header = "# Written by unbound-manager. A change through the API rewrites this file.\n"

// ParseStubZones reads a file that holds only stub zones with a name and server addresses. Anything
// else is an error, because rewriting the file would drop it.
func ParseStubZones(data []byte) ([]StubZone, error) {
	var zones []StubZone

	number := 0

	for line := range strings.Lines(string(data)) {
		number++

		key, value, err := splitLine(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", number, err)
		}

		switch {
		case key == "":
		case key == "stub-zone" && value == "":
			zones = append(zones, StubZone{})
		case key == "name" && len(zones) > 0 && zones[len(zones)-1].Name == Name{}:
			zones[len(zones)-1].Name, err = ParseName(value)
		case key == "stub-addr" && len(zones) > 0:
			var address Address

			address, err = ParseAddress(value)
			zones[len(zones)-1].Addresses = append(zones[len(zones)-1].Addresses, address)
		default:
			err = errSyntax
		}

		if err != nil {
			return nil, fmt.Errorf("line %d: %w", number, err)
		}
	}

	incomplete := slices.ContainsFunc(zones, func(z StubZone) bool {
		return z.Name == Name{} || len(z.Addresses) == 0
	})
	if incomplete {
		return nil, fmt.Errorf("stub zone without a name or an address: %w", errSyntax)
	}

	return zones, nil
}

func RenderStubZones(zones []StubZone) []byte {
	b := bytes.NewBufferString(header)

	for _, zone := range zones {
		fmt.Fprintf(b, "stub-zone:\n  name: \"%s\"\n", zone.Name)

		for _, address := range zone.Addresses {
			fmt.Fprintf(b, "  stub-addr: %s\n", address)
		}
	}

	return b.Bytes()
}
