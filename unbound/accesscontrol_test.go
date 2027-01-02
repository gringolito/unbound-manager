package unbound_test

import (
	"cmp"
	"maps"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gringolito/unbound-manager/conf"
	"github.com/gringolito/unbound-manager/unbound"
)

func rule(t *testing.T, network, action string) conf.AccessControlRule {
	t.Helper()

	n, err := conf.ParseNetwork(network)
	require.NoError(t, err)
	a, err := conf.ParseAction(action)
	require.NoError(t, err)

	return conf.AccessControlRule{Network: n, Action: a}
}

const (
	labRules = "# by hand\nserver:\n  access-control: 10.1.2.3/8 allow\n"
	twoRules = written + "server:\n  access-control: 192.0.2.0/24 allow\n  access-control: 2001:db8::/32 refuse\n"
)

func TestAccessControlRuleChanges(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(*testing.T, fixture) error
		// want is what changes in the managed directory.
		want map[string]string
	}{
		{
			name: "create",
			change: func(t *testing.T, f fixture) error {
				return f.manager.CreateAccessControlRule(t.Context(), rule(t, "198.51.100.7", "deny"))
			},
			want: map[string]string{"access-control.conf": twoRules + "  access-control: 198.51.100.7/32 deny\n"},
		},
		{
			name: "update",
			change: func(t *testing.T, f fixture) error {
				return f.manager.UpdateAccessControlRule(t.Context(), rule(t, "2001:DB8::1/32", "allow_snoop"))
			},
			want: map[string]string{"access-control.conf": written +
				"server:\n  access-control: 192.0.2.0/24 allow\n  access-control: 2001:db8::/32 allow_snoop\n"},
		},
		{
			name: "delete",
			change: func(t *testing.T, f fixture) error {
				return f.manager.DeleteAccessControlRule(t.Context(), rule(t, "192.0.2.9/24", "allow").Network)
			},
			want: map[string]string{"access-control.conf": written + "server:\n  access-control: 2001:db8::/32 refuse\n"},
		},
		{
			name: "update a rule written by hand",
			change: func(t *testing.T, f fixture) error {
				return f.manager.UpdateAccessControlRule(t.Context(), rule(t, "10.0.0.0/8", "refuse"))
			},
			want: map[string]string{"lab.conf": written + "server:\n  access-control: 10.0.0.0/8 refuse\n"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			files := map[string]string{"access-control.conf": twoRules, "lab.conf": labRules}
			f := setup(t, files)

			require.NoError(t, tt.change(t, f))

			maps.Copy(files, tt.want)

			assert.Equal(t, files, f.contents(t))
			assert.Equal(t, 1, f.control.reloads)
			assert.Empty(t, f.control.flushed, "a rule outdates no cached answer")
		})
	}
}

func TestAccessControlRuleReads(t *testing.T) {
	t.Parallel()

	f := setup(t, map[string]string{"access-control.conf": twoRules, "lab.conf": labRules})

	rules, err := f.manager.AccessControlRules()
	require.NoError(t, err)
	assert.Equal(t, []conf.AccessControlRule{
		rule(t, "192.0.2.0/24", "allow"),
		rule(t, "2001:db8::/32", "refuse"),
		rule(t, "10.0.0.0/8", "allow"),
	}, rules)

	found, err := f.manager.FindAccessControlRule(rule(t, "10.9.9.9/8", "allow").Network)
	require.NoError(t, err)
	assert.Equal(t, rule(t, "10.0.0.0/8", "allow"), found)

	// A rule is found by exactly its network, not by one that covers it or that it covers.
	_, err = f.manager.FindAccessControlRule(rule(t, "10.0.0.0/16", "allow").Network)
	assert.ErrorIs(t, err, unbound.ErrNotFound)
}

func TestAccessControlRuleFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		files  map[string]string
		change func(*testing.T, fixture) error
		check  func(*testing.T, fixture, error)
	}{
		{
			name:  "create an existing rule in another spelling",
			files: map[string]string{"lab.conf": labRules},
			change: func(t *testing.T, f fixture) error {
				return f.manager.CreateAccessControlRule(t.Context(), rule(t, "10.200.0.1/8", "deny"))
			},
			check: func(t *testing.T, f fixture, err error) {
				var exists *unbound.ExistsError
				require.ErrorAs(t, err, &exists)
				assert.Equal(t, filepath.Join(f.dir, "lab.conf"), exists.File)
			},
		},
		{
			name: "update a missing rule",
			change: func(t *testing.T, f fixture) error {
				return f.manager.UpdateAccessControlRule(t.Context(), rule(t, "10.0.0.0/8", "deny"))
			},
			check: func(t *testing.T, _ fixture, err error) { assert.ErrorIs(t, err, unbound.ErrNotFound) },
		},
		{
			name: "delete a missing rule",
			change: func(t *testing.T, f fixture) error {
				return f.manager.DeleteAccessControlRule(t.Context(), rule(t, "10.0.0.0/8", "deny").Network)
			},
			check: func(t *testing.T, _ fixture, err error) { assert.ErrorIs(t, err, unbound.ErrNotFound) },
		},
		{
			name:  "a network declared in two files",
			files: map[string]string{"a.conf": labRules, "b.conf": "server:\n  access-control: 10.0.0.0/8 deny\n"},
			change: func(_ *testing.T, f fixture) error {
				// The other kind of setting is unreadable too.
				_, err := f.manager.StubZones()
				return err
			},
			check: func(t *testing.T, f fixture, err error) {
				var unreadable *unbound.UnreadableError
				require.ErrorAs(t, err, &unreadable)
				assert.Equal(t, filepath.Join(f.dir, "b.conf"), unreadable.File)
				assert.ErrorContains(t, err, "10.0.0.0/8")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := setup(t, tt.files)
			before := f.contents(t)

			tt.check(t, f, tt.change(t, f))

			assert.Equal(t, before, f.contents(t))
			assert.Zero(t, f.control.reloads)
		})
	}
}

func TestChangesKeepTheOtherKind(t *testing.T) {
	t.Parallel()

	const (
		hand  = "server:\n  access-control: 10.0.0.0/8 allow\nstub-zone:\n  name: lab.lantern\n  stub-addr: 192.0.2.1\n"
		zone  = "stub-zone:\n  name: \"lab.lantern\"\n  stub-addr: 192.0.2.1\n"
		rules = "server:\n  access-control: 10.0.0.0/8 allow\n"
	)

	tests := []struct {
		name   string
		file   string
		change func(*testing.T, fixture) error
		want   string
	}{
		{
			name: "create a rule beside a zone",
			file: "access-control.conf",
			change: func(t *testing.T, f fixture) error {
				return f.manager.CreateAccessControlRule(t.Context(), rule(t, "192.0.2.0/24", "deny"))
			},
			want: written + rules + "  access-control: 192.0.2.0/24 deny\n" + zone,
		},
		{
			name: "create a zone beside a rule",
			file: "stub-zones.conf",
			change: func(t *testing.T, f fixture) error {
				return f.manager.CreateStubZone(t.Context(), stubZone(t, "corp.lantern", "192.0.2.2"))
			},
			want: written + rules + zone + "stub-zone:\n  name: \"corp.lantern\"\n  stub-addr: 192.0.2.2\n",
		},
		{
			name: "change the rule",
			change: func(t *testing.T, f fixture) error {
				return f.manager.UpdateAccessControlRule(t.Context(), rule(t, "10.0.0.0/8", "deny"))
			},
			want: written + "server:\n  access-control: 10.0.0.0/8 deny\n" + zone,
		},
		{
			name: "delete the rule",
			change: func(t *testing.T, f fixture) error {
				return f.manager.DeleteAccessControlRule(t.Context(), rule(t, "10.0.0.0/8", "deny").Network)
			},
			want: written + zone,
		},
		{
			name: "delete the zone",
			change: func(t *testing.T, f fixture) error {
				return f.manager.DeleteStubZone(t.Context(), stubZone(t, "lab.lantern", "192.0.2.1").Name)
			},
			want: written + rules,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			file := cmp.Or(tt.file, "hand.conf")
			f := setup(t, map[string]string{file: hand})

			require.NoError(t, tt.change(t, f))

			assert.Equal(t, map[string]string{file: tt.want}, f.contents(t))
		})
	}
}

func TestAccessControlRuleDeclaredElsewhere(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		head    string
		network string
		// want is the file the error names, relative to the main configuration's directory. It is
		// empty when the rule can be created.
		want  string
		files map[string]string
	}{
		{name: "in the main configuration", head: "server:\n  access-control: 10.0.0.0/8 allow\n", network: "10.0.0.0/8", want: "unbound.conf"},
		{
			name: "with host bits set, in an included file", head: "include: BASE/acl.conf\n", network: "10.0.0.0/8",
			files: map[string]string{"acl.conf": "server: access-control: \"10.9.9.9/8\" deny\n"}, want: "acl.conf",
		},
		{
			name: "spelled out and without a length", head: "server:\n  access-control: 2001:DB8:0000::1 allow\n",
			network: "2001:db8::1/128", want: "unbound.conf",
		},
		{name: "a wider network", head: "server:\n  access-control: 10.0.0.0/8 allow\n", network: "10.0.0.0/16"},
		{name: "the IPv4-mapped form", head: "server:\n  access-control: ::ffff:192.0.2.1 allow\n", network: "192.0.2.1"},
		{name: "commented out", head: "server:\n  # access-control: 10.0.0.0/8 allow\n", network: "10.0.0.0/8"},
		{name: "only tagged", head: "server:\n  access-control-tag: 10.0.0.0/8 \"lab\"\n", network: "10.0.0.0/8"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f, base := setupElsewhere(t, tt.head, tt.files, nil)

			err := f.manager.CreateAccessControlRule(t.Context(), rule(t, tt.network, "refuse"))

			if tt.want == "" {
				require.NoError(t, err)
				assert.Contains(t, f.contents(t), "access-control.conf")

				return
			}

			var exists *unbound.ExistsError
			require.ErrorAs(t, err, &exists)
			assert.Equal(t, filepath.Join(base, tt.want), exists.File)
			assert.Empty(t, f.contents(t))
		})
	}
}

func TestRuleDeclaredElsewhereAfterwards(t *testing.T) {
	t.Parallel()

	f, base := setupElsewhere(t, "server:\n  access-control: 10.0.0.0/8 allow\n", nil,
		map[string]string{"lab.conf": labRules})

	err := f.manager.UpdateAccessControlRule(t.Context(), rule(t, "10.0.0.0/8", "deny"))

	var exists *unbound.ExistsError
	require.ErrorAs(t, err, &exists)
	assert.Equal(t, filepath.Join(base, "unbound.conf"), exists.File)
	assert.Equal(t, map[string]string{"lab.conf": labRules}, f.contents(t))

	require.NoError(t, f.manager.DeleteAccessControlRule(t.Context(), rule(t, "10.0.0.0/8", "deny").Network))
	assert.Equal(t, map[string]string{"lab.conf": written}, f.contents(t))
}
