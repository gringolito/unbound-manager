//go:build integration

package integration_test

import (
	"net/http"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// Ubuntu's configuration includes this directory's "*.conf".
	adminConfig = "/etc/unbound/unbound.conf.d/zz-admin.conf"
	adminNested = "/etc/unbound/zz-admin-zones"
	adminData   = "/etc/unbound/zz-admin.zone"

	zoneData = "$ORIGIN corp.lantern.\n@ 60 IN SOA ns. admin. 1 60 60 60 60\n@ 60 IN NS ns.\n" +
		"host 60 IN A 192.0.2.3\n"

	// Read after the harness's own module-config.
	respipConfig = "/etc/unbound/unbound.conf.d/zz-respip.conf"
	respip       = "server:\n  module-config: \"respip iterator\"\n"
)

func writeAdminFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()

	writeFile(t, path, content, mode)
	t.Cleanup(func() { assert.NoError(t, os.Remove(path)) })
}

func TestZonesDeclaredElsewhere(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{
			name:  "a stub zone",
			files: map[string]string{adminConfig: "stub-zone:\n  name: \"CORP.Lantern.\"\n  stub-addr: 127.0.0.3\n"},
			want:  adminConfig,
		},
		{
			name: "a stub zone in a file included by an included file",
			files: map[string]string{
				adminConfig: "server:\n  include: \"" + adminNested + "\"\n",
				adminNested: "stub-zone: name: corp.lantern stub-addr: 127.0.0.3\n",
			},
			want: adminNested,
		},
		{
			name:  "a forward zone",
			files: map[string]string{adminConfig: "forward-zone:\n  name: corp.lantern\n  forward-addr: 127.0.0.3\n"},
			want:  adminConfig,
		},
		{
			name: "an authoritative zone",
			files: map[string]string{
				adminConfig: "auth-zone:\n  name: corp.lantern\n  zonefile: \"" + adminData + "\"\n",
				adminData:   zoneData,
			},
			want: adminConfig,
		},
		{
			name: "a response policy zone that answers",
			files: map[string]string{
				adminConfig:  "rpz:\n  name: corp.lantern\n  for-downstream: yes\n  zonefile: \"" + adminData + "\"\n",
				adminData:    zoneData,
				respipConfig: respip,
			},
			want: adminConfig,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setup(t)
			startStub(t, firstStub, firstAnswer)
			startStub(t, secondStub, secondAnswer)

			for path, content := range tt.files {
				writeAdminFile(t, path, content, 0o644)
			}

			e.unbound.stop()
			e.unbound.start()
			e.startService()
			require.Equal(t, secondAnswer, lookup(t, host))

			status, body := e.call(http.MethodPost, "/stub-zones", createCorp)

			assert.Equal(t, http.StatusConflict, status, body)
			assert.Contains(t, body, `"code":"already_exists"`)
			assert.Contains(t, body, `"file":"`+tt.want+`"`)
			assert.Empty(t, managedFiles(t))
			assert.NotContains(t, e.service.log.String(), "change applied")
			assert.Equal(t, secondAnswer, lookup(t, host))
		})
	}
}

func TestZonesThatDontCount(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
	}{
		{name: "commented out", files: map[string]string{adminConfig: "# stub-zone:\n#   name: corp.lantern\n"}},
		{
			name: "a response policy zone that only filters",
			files: map[string]string{
				adminConfig:  "rpz:\n  name: corp.lantern\n  zonefile: \"" + adminData + "\"\n",
				adminData:    zoneData,
				respipConfig: respip,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setup(t)
			startStub(t, firstStub, firstAnswer)

			for path, content := range tt.files {
				writeAdminFile(t, path, content, 0o644)
			}

			e.unbound.stop()
			e.unbound.start()
			e.startService()

			status, body := e.call(http.MethodPost, "/stub-zones", createCorp)

			require.Equal(t, http.StatusCreated, status, body)
			assert.Equal(t, firstAnswer, lookup(t, host))
		})
	}
}

func TestZoneDeclaredElsewhereAfterwards(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)
	startStub(t, secondStub, secondAnswer)
	e.startService()

	status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
	require.Equal(t, http.StatusCreated, status, body)

	e.stopService()
	writeAdminFile(t, adminConfig, "stub-zone:\n  name: corp.lantern\n  stub-addr: 127.0.0.3\n", 0o644)
	e.startService()

	previous := readFile(t, zonesFile)

	status, body = e.call(http.MethodPut, "/stub-zones/corp.lantern", `{"addresses":["127.0.0.2"]}`)
	assert.Equal(t, http.StatusConflict, status, body)
	assert.Contains(t, body, `"file":"`+adminConfig+`"`)
	assert.Equal(t, previous, readFile(t, zonesFile))

	status, body = e.call(http.MethodDelete, "/stub-zones/corp.lantern", "")
	require.Equal(t, http.StatusNoContent, status, body)
	assert.Equal(t, secondAnswer, lookup(t, host))
}

func TestFileTheServiceCantRead(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)
	// Only root can open it.
	writeAdminFile(t, adminConfig, "server:\n  verbosity: 1\n", 0o600)
	// The test harness hashes the foreign files as root, so it can still read this one.
	e.startService()

	status, body := e.call(http.MethodPost, "/stub-zones", createCorp)

	assert.Equal(t, http.StatusInternalServerError, status, body)
	assert.Contains(t, body, `"code":"unreadable_configuration"`)
	assert.Contains(t, body, `"file":"`+adminConfig+`"`)
	assert.Empty(t, managedFiles(t))
}
