package conf

import (
	"bytes"
	"fmt"
)

type StubZone struct {
	Name      Name
	Addresses []Address
}

// parse reads one setting of a stub-zone clause.
func (z *StubZone) parse(key, rest string) error {
	value, err := lastValue(rest)
	if err != nil {
		return err
	}

	switch {
	case key == "name" && z.Name == Name{}:
		z.Name, err = ParseName(value)
	case key == "stub-addr":
		var address Address

		address, err = ParseAddress(value)
		z.Addresses = append(z.Addresses, address)
	default:
		err = errSyntax
	}

	return err
}

func (z StubZone) incomplete() bool { return z.Name == Name{} || len(z.Addresses) == 0 }

func (z StubZone) render(b *bytes.Buffer) {
	fmt.Fprintf(b, "stub-zone:\n  name: \"%s\"\n", z.Name)

	for _, address := range z.Addresses {
		fmt.Fprintf(b, "  stub-addr: %s\n", address)
	}
}
