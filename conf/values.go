// Package conf parses and renders the parts of Unbound's configuration that the service handles.
package conf

import (
	"errors"
	"net/netip"
	"strings"
)

var (
	ErrInvalidName    = errors.New("not a domain name")
	ErrInvalidAddress = errors.New("not an IP address")
)

const (
	maxNameLength    = 253
	maxLabelLength   = 63
	maxAddressLength = 45
)

// Name is a domain name in canonical form. Only ParseName makes a non-empty one.
type Name struct{ name string }

// ParseName accepts labels of letters, digits, hyphens and underscores, with an optional trailing
// dot. The root zone isn't accepted.
func ParseName(s string) (Name, error) {
	s = strings.TrimSuffix(s, ".")
	if len(s) > maxNameLength {
		return Name{}, ErrInvalidName
	}

	for label := range strings.SplitSeq(s, ".") {
		if !validLabel(label) {
			return Name{}, ErrInvalidName
		}
	}

	return Name{name: strings.ToLower(s)}, nil
}

func validLabel(label string) bool {
	if label == "" || len(label) > maxLabelLength ||
		label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}

	for i := range len(label) {
		c := label[i]
		if ('a' > c || c > 'z') && ('A' > c || c > 'Z') && ('0' > c || c > '9') && c != '-' && c != '_' {
			return false
		}
	}

	return true
}

func (n Name) String() string { return n.name }

// Address is an IP address without a zone identifier. Only ParseAddress makes a valid one.
type Address struct{ addr netip.Addr }

func ParseAddress(s string) (Address, error) {
	if len(s) > maxAddressLength {
		return Address{}, ErrInvalidAddress
	}

	addr, err := netip.ParseAddr(s)
	// netip accepts any text after "%" as the zone, line breaks included.
	if err != nil || addr.Zone() != "" {
		return Address{}, ErrInvalidAddress
	}

	return Address{addr: addr}, nil
}

func (a Address) String() string { return a.addr.String() }
