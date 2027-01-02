package conf

import (
	"errors"
	"net/netip"
	"slices"
	"strings"
)

var (
	ErrInvalidNetwork = errors.New("not an IP network")
	ErrInvalidAction  = errors.New("not an access control action")
)

const maxNetworkLength = maxAddressLength + len("/128")

// actions is what Unbound takes as the action of an access-control.
var actions = []string{
	"deny", "refuse", "deny_non_local", "refuse_non_local", "allow", "allow_setrd", "allow_snoop", "allow_cookie",
}

// Network is an IP network with no host bits set. Only ParseNetwork and DeclaredNetwork make a
// valid one.
type Network struct{ prefix netip.Prefix }

// ParseNetwork accepts "address/length", and an address alone as a single host. Host bits are
// cleared, as Unbound does.
func ParseNetwork(s string) (Network, error) {
	if len(s) > maxNetworkLength {
		return Network{}, ErrInvalidNetwork
	}

	if !strings.Contains(s, "/") {
		address, err := ParseAddress(s)
		if err != nil {
			return Network{}, ErrInvalidNetwork
		}

		return Network{prefix: netip.PrefixFrom(address.addr, address.addr.BitLen())}, nil
	}

	prefix, err := netip.ParsePrefix(s)
	if err != nil {
		return Network{}, ErrInvalidNetwork
	}

	return Network{prefix: prefix.Masked()}, nil
}

// DeclaredNetwork reads a netblock written in a configuration file, which Unbound takes more
// leniently than ParseNetwork does. It reports false for a netblock that no Network can equal.
func DeclaredNetwork(s string) (Network, bool) {
	address, length, slashed := strings.Cut(s, "/")
	// Unbound compares IPv6 addresses without their zone identifier.
	address, _, zoned := strings.Cut(address, "%")

	addr, err := netip.ParseAddr(address)
	if err != nil || zoned && !addr.Is6() {
		return Network{}, false
	}

	bits := addr.BitLen()

	if slashed {
		var ok bool
		if bits, ok = declaredLength(length, bits); !ok {
			return Network{}, false
		}
	}

	return Network{prefix: netip.PrefixFrom(addr, bits).Masked()}, true
}

// declaredLength reads a prefix length with C's atoi, as Unbound does: "+8" and "8x" are 8. Only
// "0" itself is zero.
func declaredLength(s string, limit int) (int, bool) {
	digits := strings.TrimLeft(s, " \t")

	negative := strings.HasPrefix(digits, "-")
	if negative || strings.HasPrefix(digits, "+") {
		digits = digits[1:]
	}

	n := 0

	for i := 0; i < len(digits) && '0' <= digits[i] && digits[i] <= '9'; i++ {
		n = n*10 + int(digits[i]-'0')
		if n > limit {
			return 0, false
		}
	}

	if n == 0 {
		return 0, s == "0"
	}

	return n, !negative
}

func (n Network) String() string {
	if !n.prefix.IsValid() {
		return ""
	}

	return n.prefix.String()
}

// Action is what Unbound does with a client's queries. Only ParseAction makes a non-empty one.
type Action struct{ action string }

func ParseAction(s string) (Action, error) {
	i := slices.Index(actions, s)
	if i < 0 {
		return Action{}, ErrInvalidAction
	}

	return Action{action: actions[i]}, nil
}

func (a Action) String() string { return a.action }

type AccessControlRule struct {
	Network Network
	Action  Action
}

// parseAccessControlRule reads the two values of an access-control.
func parseAccessControlRule(s string) (AccessControlRule, error) {
	netblock, rest, err := splitValue(s)
	if err != nil {
		return AccessControlRule{}, err
	}

	action, err := lastValue(rest)
	if err != nil {
		return AccessControlRule{}, err
	}

	var rule AccessControlRule

	if rule.Network, err = ParseNetwork(netblock); err != nil {
		return AccessControlRule{}, err
	}

	rule.Action, err = ParseAction(action)

	return rule, err
}
