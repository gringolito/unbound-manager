//go:build integration

package integration_test

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"
)

const (
	rulesFile = managedDir + "/access-control.conf"

	// Denying the host's own addresses is what shows that the service doesn't depend on DNS.
	denyLocal = `{"network":"127.0.0.0/8","action":"deny"}`

	dropped = "dropped"
	refused = "RCodeRefused"
)

// reply asks Unbound for host and returns the address it answers with, the code of an answer without
// one, or "dropped".
func reply(t *testing.T) string {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "udp", "127.0.0.1:53")
	require.NoError(t, err)

	defer func() { assert.NoError(t, conn.Close()) }()

	require.NoError(t, conn.SetDeadline(time.Now().Add(time.Second)))

	query := dnsmessage.Message{
		ID:               1,
		RecursionDesired: true,
		Questions: []dnsmessage.Question{{
			Name: dnsmessage.MustNewName(host), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET,
		}},
	}
	packed, err := query.Pack()
	require.NoError(t, err)
	_, err = conn.Write(packed)
	require.NoError(t, err)

	buffer := make([]byte, 1500)

	n, err := conn.Read(buffer)
	if timeout, ok := errors.AsType[net.Error](err); ok && timeout.Timeout() {
		return dropped
	}

	require.NoError(t, err)

	var response dnsmessage.Message
	require.NoError(t, response.Unpack(buffer[:n]))

	if len(response.Answers) == 0 {
		return response.RCode.String()
	}

	require.IsType(t, &dnsmessage.AResource{}, response.Answers[0].Body)

	return net.IP(response.Answers[0].Body.(*dnsmessage.AResource).A[:]).String()
}

func TestAccessControlRuleLifecycle(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)
	e.startService()

	status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
	require.Equal(t, http.StatusCreated, status, body)
	require.Equal(t, firstAnswer, reply(t))

	status, body = e.call(http.MethodPost, "/access-control-rules", denyLocal)
	require.Equal(t, http.StatusCreated, status, body)
	assert.Equal(t, dropped, reply(t))

	info, err := os.Stat(rulesFile)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), info.Mode())

	status, body = e.call(http.MethodPost, "/access-control-rules", `{"network":"127.9.9.9/8","action":"allow"}`)
	assert.Equal(t, http.StatusConflict, status, body)
	assert.Contains(t, body, rulesFile)

	status, body = e.call(http.MethodPut, "/access-control-rules/127.0.0.1/8", `{"action":"refuse"}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, refused, reply(t))

	status, body = e.call(http.MethodGet, "/access-control-rules", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `[{"network":"127.0.0.0/8","action":"refuse"}]`, body)

	status, body = e.call(http.MethodDelete, "/access-control-rules/127.0.0.0/8", "")
	require.Equal(t, http.StatusNoContent, status, body)
	assert.Equal(t, firstAnswer, reply(t))

	status, body = e.call(http.MethodGet, "/access-control-rules/127.0.0.0/8", "")
	assert.Equal(t, http.StatusNotFound, status, body)

	assert.Zero(t, e.unbound.restartCount())
	assert.Regexp(t, `msg="change applied".*operation=deleteAccessControlRule subject=ci-runner entry=127.0.0.0/8`,
		e.service.log.String())
}

func TestEveryAccessControlAction(t *testing.T) {
	e := setup(t)
	e.startService()

	actions := []string{
		"deny", "refuse", "deny_non_local", "refuse_non_local", "allow", "allow_setrd", "allow_snoop", "allow_cookie",
	}

	for i, action := range actions {
		body := `{"network":"2001:db8:` + strconv.Itoa(i) + `::/48","action":"` + action + `"}`

		status, response := e.call(http.MethodPost, "/access-control-rules", body)
		assert.Equal(t, http.StatusCreated, status, response)
	}
}

func TestChangesWhileTheHostIsDenied(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)
	e.startService()

	status, body := e.call(http.MethodPost, "/access-control-rules", denyLocal)
	require.Equal(t, http.StatusCreated, status, body)

	status, body = e.call(http.MethodPost, "/stub-zones", createCorp)
	require.Equal(t, http.StatusCreated, status, body)
	assert.Equal(t, dropped, reply(t))

	status, body = e.call(http.MethodDelete, "/access-control-rules/127.0.0.0/8", "")
	require.Equal(t, http.StatusNoContent, status, body)
	assert.Equal(t, firstAnswer, reply(t))
	assert.Zero(t, e.unbound.restartCount())
}

func TestRecoveryWhileTheHostIsDenied(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)

	control, arm := filepath.Join(e.dir, "unbound-control"), filepath.Join(e.dir, "armed")
	// Kills the service once Unbound has loaded the change.
	writeFile(t, control, "#!/bin/sh\n"+
		"if [ \"$3\" = reload_keep_cache ] && [ -e "+strconv.Quote(arm)+" ]; then\n"+
		"rm "+strconv.Quote(arm)+"\n"+
		"unbound-control \"$@\"\n"+
		"kill -9 $PPID\n"+
		"exit 0\n"+
		"fi\n"+
		"exec unbound-control \"$@\"\n", 0o755)
	e.startService(func(flags map[string]string) { flags["unbound-control"] = control })

	status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
	require.Equal(t, http.StatusCreated, status, body)
	status, body = e.call(http.MethodPost, "/access-control-rules", denyLocal)
	require.Equal(t, http.StatusCreated, status, body)

	previous := readFile(t, rulesFile)
	writeFile(t, arm, "", 0o644)

	_, _, err := e.send(http.MethodPut, "/access-control-rules/127.0.0.0/8", `{"action":"allow"}`,
		e.token())
	require.Error(t, err, "the service was killed")

	select {
	case <-e.service.exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the service is still running")
	}

	require.Equal(t, firstAnswer, reply(t))

	e.startService()

	assert.Equal(t, previous, readFile(t, rulesFile))
	assert.Equal(t, []string{"access-control.conf", "stub-zones.conf"}, managedFiles(t))
	assert.Equal(t, dropped, reply(t))
}

func TestBothKindsInAFileEditedByHand(t *testing.T) {
	e := setup(t)
	startStub(t, firstStub, firstAnswer)

	hand := managedDir + "/office.conf"
	writeFile(t, hand, "server: # office\n  access-control: 127.0.0.1/8 refuse\n"+
		"stub-zone:\n  name: corp.lantern\n  stub-addr: 127.0.0.2\n", 0o644)
	e.unbound.stop()
	e.unbound.start()
	e.startService()
	require.Equal(t, refused, reply(t))

	status, body := e.call(http.MethodGet, "/access-control-rules", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `[{"network":"127.0.0.0/8","action":"refuse"}]`, body)

	status, body = e.call(http.MethodPut, "/access-control-rules/127.0.0.0/8", `{"action":"allow"}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, firstAnswer, reply(t))

	status, body = e.call(http.MethodGet, "/stub-zones/corp.lantern", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, createCorp, body)
	assert.Equal(t, []string{"office.conf"}, managedFiles(t))
}

func TestRulesDeclaredElsewhere(t *testing.T) {
	tests := []struct {
		name, declared, network string
	}{
		{name: "host bits set", declared: "127.9.9.9/8", network: "127.0.0.0/8"},
		{name: "no prefix length", declared: "127.0.0.1", network: "127.0.0.1/32"},
		{name: "IPv6 spelled out", declared: "2001:DB8:0000::1/32", network: "2001:db8::/32"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setup(t)
			writeAdminFile(t, adminConfig, "server:\n  access-control: "+tt.declared+" refuse\n", 0o644)
			e.unbound.stop()
			e.unbound.start()
			e.startService()

			status, body := e.call(http.MethodPost, "/access-control-rules",
				`{"network":"`+tt.network+`","action":"allow"}`)

			assert.Equal(t, http.StatusConflict, status, body)
			assert.Contains(t, body, `"code":"already_exists"`)
			assert.Contains(t, body, `"file":"`+adminConfig+`"`)
			assert.Empty(t, managedFiles(t))
		})
	}
}
