//go:build integration

package integration_test

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// Neither name is under a zone that Unbound answers for by itself.
	host    = "host.corp.lantern."
	labHost = "host.lab.lantern."

	firstStub, firstAnswer   = "127.0.0.2", "192.0.2.2"
	secondStub, secondAnswer = "127.0.0.3", "192.0.2.3"

	createCorp = `{"name":"corp.lantern","addresses":["127.0.0.2"]}`
)

func managedFiles(t *testing.T) []string {
	t.Helper()

	entries, err := os.ReadDir(managedDir)
	require.NoError(t, err)

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names
}

func TestStubZoneLifecycle(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)
	startStub(t, secondStub, secondAnswer)
	// The default log level, which has to record changes.
	e.startService(func(flags map[string]string) { delete(flags, "debug") })

	// Leaves a cached failure that the new zone has to replace.
	require.Empty(t, lookup(t, host))

	status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
	require.Equal(t, http.StatusCreated, status, body)
	assert.Equal(t, firstAnswer, lookup(t, host))
	assert.Equal(t, []string{"stub-zones.conf"}, managedFiles(t))

	info, err := os.Stat(zonesFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), info.Mode())

	status, body = e.call(http.MethodPost, "/stub-zones", createCorp)
	assert.Equal(t, http.StatusConflict, status, body)
	assert.Contains(t, body, zonesFile)

	status, body = e.call(http.MethodPut, "/stub-zones/corp.lantern", `{"addresses":["127.0.0.3"]}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, secondAnswer, lookup(t, host))

	status, body = e.call(http.MethodGet, "/stub-zones", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `[{"name":"corp.lantern","addresses":["127.0.0.3"]}]`, body)

	status, body = e.call(http.MethodDelete, "/stub-zones/corp.lantern", "")
	require.Equal(t, http.StatusNoContent, status, body)
	assert.Empty(t, lookup(t, host))

	status, body = e.call(http.MethodGet, "/stub-zones/corp.lantern", "")
	assert.Equal(t, http.StatusNotFound, status, body)

	assert.Zero(t, e.unbound.restartCount())
	assert.Regexp(t, `msg="change applied".*operation=deleteStubZone subject=ci-runner`, e.service.log.String())
}

func TestChangeKeepsTheCache(t *testing.T) {
	e := setup(t)
	corp := startStub(t, firstStub, firstAnswer)
	startStub(t, secondStub, secondAnswer)
	e.startService()

	status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
	require.Equal(t, http.StatusCreated, status, body)
	require.Equal(t, firstAnswer, lookup(t, host))

	queries := corp.count(host)
	require.Positive(t, queries)

	status, body = e.call(http.MethodPost, "/stub-zones", `{"name":"lab.lantern","addresses":["127.0.0.3"]}`)
	require.Equal(t, http.StatusCreated, status, body)
	require.Equal(t, secondAnswer, lookup(t, labHost))

	assert.Equal(t, firstAnswer, lookup(t, host))
	assert.Equal(t, queries, corp.count(host), "the answer came from the cache")
}

func TestChangeThatCheckconfRejects(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)
	e.startService()

	status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
	require.Equal(t, http.StatusCreated, status, body)

	previous := readFile(t, zonesFile)

	// Someone breaks a file the service doesn't own, without reloading Unbound.
	broken := "/etc/unbound/unbound.conf.d/zz-broken.conf"
	writeFile(t, broken, "server:\n  no-such-option: yes\n", 0o644)
	t.Cleanup(func() { assert.NoError(t, os.Remove(broken)) })

	// The hashes taken at start don't include the file added here.
	e.stopService()
	e.startService()

	status, body = e.call(http.MethodPut, "/stub-zones/corp.lantern", `{"addresses":["127.0.0.3"]}`)

	assert.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Contains(t, body, `"code":"change_rejected"`)
	assert.Regexp(t, `"unboundOutput":\[".*zz-broken.conf:2: error: `, body)
	assert.Equal(t, previous, readFile(t, zonesFile))
	assert.Equal(t, []string{"stub-zones.conf"}, managedFiles(t))
	assert.Equal(t, firstAnswer, lookup(t, host))
}

// controlThatHidesTheNextFile stands in for unbound-control. Once armed, it makes the new file
// unreadable to Unbound just before a reload, which is what a restrictive umask would do.
func controlThatHidesTheNextFile(t *testing.T, e *env) (path, arm string) {
	t.Helper()

	path = filepath.Join(e.dir, "unbound-control")
	arm = filepath.Join(e.dir, "armed")

	writeFile(t, path, "#!/bin/sh\n"+
		"if [ \"$3\" = reload_keep_cache ] && [ -e "+strconv.Quote(arm)+" ]; then\n"+
		"    rm "+strconv.Quote(arm)+"\n"+
		"    chmod 600 "+zonesFile+"\n"+
		"fi\n"+
		"exec unbound-control \"$@\"\n", 0o755)

	return path, arm
}

func TestChangeThatStopsUnbound(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)
	startStub(t, secondStub, secondAnswer)
	control, arm := controlThatHidesTheNextFile(t, e)
	e.startService(func(flags map[string]string) { flags["unbound-control"] = control })

	status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
	require.Equal(t, http.StatusCreated, status, body)

	previous := readFile(t, zonesFile)
	writeFile(t, arm, "", 0o644)
	uid, gid := account(t, "unbound-manager")
	require.NoError(t, os.Chown(arm, uid, gid))

	status, body = e.call(http.MethodPut, "/stub-zones/corp.lantern", `{"addresses":["127.0.0.3"]}`)

	assert.Equal(t, http.StatusUnprocessableEntity, status, body)
	assert.Regexp(t, regexp.QuoteMeta(`"detail":"Unbound stopped after the reload. The previous files are back."`), body)
	assert.Contains(t, body, `"unboundOutput":[]`)
	assert.Positive(t, e.unbound.restartCount(), "Unbound exited")
	assert.LessOrEqual(t, e.unbound.restartCount(), 2, "systemd gives up after five starts in ten seconds")
	assert.Contains(t, e.unbound.log.String(), "cannot open include file")
	assert.Equal(t, previous, readFile(t, zonesFile))
	assert.Equal(t, []string{"stub-zones.conf"}, managedFiles(t))
	assert.Equal(t, firstAnswer, lookup(t, host))
}

func TestFilesEditedByHand(t *testing.T) {
	e := setup(t)
	e.startService()

	hand := managedDir + "/office.conf"
	writeFile(t, hand, "stub-zone: # office\n  name: Office.Lantern.\n  stub-addr: 127.0.0.2\n", 0o644)

	status, body := e.call(http.MethodGet, "/stub-zones", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `[{"name":"office.lantern","addresses":["127.0.0.2"]}]`, body)

	writeFile(t, hand, "server:\n  verbosity: 1\n", 0o644)

	status, body = e.call(http.MethodGet, "/stub-zones", "")
	assert.Equal(t, http.StatusInternalServerError, status, body)
	assert.Contains(t, body, `"code":"unreadable_configuration"`)
	assert.Contains(t, body, `"file":"`+hand+`"`)
}

func TestZonesSurviveRestarts(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)
	e.startService()

	status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
	require.Equal(t, http.StatusCreated, status, body)

	e.unbound.stop()
	e.unbound.start()
	assert.Equal(t, firstAnswer, lookup(t, host))

	e.stopService()
	e.startService()

	status, body = e.call(http.MethodGet, "/stub-zones/corp.lantern", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, createCorp, body)
}

func TestServiceHasNoPrivileges(t *testing.T) {
	e := setup(t)
	e.startService()

	uid, _ := account(t, "unbound-manager")
	status := readFile(t, "/proc/"+strconv.Itoa(e.service.cmd.Process.Pid)+"/status")

	assert.Regexp(t, `(?m)^Uid:\t`+strconv.Itoa(uid)+`\t`+strconv.Itoa(uid)+`\t`, status)
	assert.Regexp(t, `(?m)^CapPrm:\t0+$`, status)
	assert.Regexp(t, `(?m)^CapEff:\t0+$`, status)
	assert.Regexp(t, `(?m)^CapAmb:\t0+$`, status)
}

func TestRefusesToStart(t *testing.T) {
	tests := []struct {
		name    string
		change  func(map[string]string)
		message string
	}{
		{name: "no certificate", change: func(f map[string]string) { delete(f, "tls-cert") }, message: "-tls-cert and -tls-key are required"},
		{name: "no TLS key", change: func(f map[string]string) { delete(f, "tls-key") }, message: "-tls-cert and -tls-key are required"},
		{name: "unreadable certificate", change: func(f map[string]string) { f["tls-cert"] = "/no/such" }, message: "load the TLS certificate"},
		{name: "no token key", change: func(f map[string]string) { delete(f, "token-key") }, message: "-token-key is required"},
		{name: "unreadable token key", change: func(f map[string]string) { f["token-key"] = "/no/such" }, message: "read the token key"},
		{name: "missing client authority", change: func(f map[string]string) { f["tls-client-ca"] = "/no/such" }, message: "read the client certificate authority"},
		{name: "client authority without a certificate", change: func(f map[string]string) { f["tls-client-ca"] = "/dev/null" }, message: "no usable certificate"},
		{name: "directory not included", change: func(f map[string]string) { f["config-dir"] = "/tmp" }, message: "the managed directory isn't included"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setup(t)
			flags := e.flags()
			tt.change(flags)

			output, err := e.command(flags).CombinedOutput()

			require.Error(t, err)
			assert.Contains(t, string(output), tt.message)
		})
	}
}
