// Package conf parses and renders the parts of Unbound's configuration that the service handles.
package conf

import (
	"errors"
	"net/netip"
	"strconv"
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

// DeclaredName reads a name written in a configuration file, where "\x" and "\DDD" stand for a
// character. It reports false for a name that no Name can equal.
func DeclaredName(s string) (Name, bool) {
	if strings.Contains(s, `\`) {
		decoded, ok := unescape(s)
		if !ok {
			return Name{}, false
		}

		s = decoded
	}

	name, err := ParseName(s)

	return name, err == nil
}

func unescape(s string) (string, bool) {
	var b strings.Builder

	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}

		i++
		if i == len(s) {
			return "", false
		}

		c = s[i]

		if '0' <= c && c <= '9' {
			if i+3 > len(s) {
				return "", false
			}

			code, err := strconv.ParseUint(s[i:i+3], 10, 8)
			if err != nil {
				return "", false
			}

			c = byte(code)
			i += 2
		}

		// An escaped dot is part of a label, and a Name's labels hold none.
		if c == '.' {
			return "", false
		}

		b.WriteByte(c)
	}

	return b.String(), true
}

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
