package unbound

import (
	"context"

	"github.com/gringolito/unbound-manager/conf"
)

var accessControlRules = entries[conf.AccessControlRule, conf.Network]{
	file:      "access-control.conf",
	list:      func(s *conf.Settings) *[]conf.AccessControlRule { return &s.AccessControl },
	key:       func(r conf.AccessControlRule) conf.Network { return r.Network },
	elsewhere: (*Manager).accessControlElsewhere,
}

func (m *Manager) AccessControlRules() ([]conf.AccessControlRule, error) {
	return accessControlRules.all(m)
}

func (m *Manager) FindAccessControlRule(network conf.Network) (conf.AccessControlRule, error) {
	return accessControlRules.find(m, network)
}

func (m *Manager) CreateAccessControlRule(ctx context.Context, rule conf.AccessControlRule) error {
	return accessControlRules.create(ctx, m, rule)
}

func (m *Manager) UpdateAccessControlRule(ctx context.Context, rule conf.AccessControlRule) error {
	return accessControlRules.update(ctx, m, rule)
}

func (m *Manager) DeleteAccessControlRule(ctx context.Context, network conf.Network) error {
	return accessControlRules.delete(ctx, m, network)
}

// accessControlElsewhere fails when a file the service doesn't own has an access-control for this
// network. Unbound would use only the last one it reads.
func (m *Manager) accessControlElsewhere(network conf.Network) error {
	return m.declaredElsewhere(func(s conf.Statement) bool {
		if s.Clause != "server" || s.Key != "access-control" {
			return false
		}

		declared, ok := conf.DeclaredNetwork(s.Values[0])

		return ok && declared == network
	})
}
