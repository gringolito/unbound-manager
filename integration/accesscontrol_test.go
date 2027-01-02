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

// reply asks Unbound for host from the loopback address server, and returns the address it answers
// with, the code of an answer without one, or "dropped".
func reply(t *testing.T, server string) string {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "udp", net.JoinHostPort(server, "53"))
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
	tests := []struct {
		name, client, network, sameNetwork, path string
	}{
		{name: "IPv4", client: "127.0.0.1", network: "127.0.0.0/8", sameNetwork: "127.9.9.9/8", path: "127.0.0.1/8"},
		{name: "IPv6", client: "::1", network: "::1/128", sameNetwork: "0:0:0:0:0:0:0:1", path: "0::1/128"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setup(t)
			startStub(t, firstStub, firstAnswer)
			e.startService()

			status, body := e.call(http.MethodPost, "/stub-zones", createCorp)
			require.Equal(t, http.StatusCreated, status, body)
			require.Equal(t, firstAnswer, reply(t, tt.client))

			status, body = e.call(http.MethodPost, "/access-control-rules",
				`{"network":"`+tt.network+`","action":"deny"}`)
			require.Equal(t, http.StatusCreated, status, body)
			assert.Equal(t, dropped, reply(t, tt.client))

			info, err := os.Stat(rulesFile)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o644), info.Mode())

			status, body = e.call(http.MethodPost, "/access-control-rules",
				`{"network":"`+tt.sameNetwork+`","action":"allow"}`)
			assert.Equal(t, http.StatusConflict, status, body)
			assert.Contains(t, body, rulesFile)

			path := "/access-control-rules/" + tt.path
			status, body = e.call(http.MethodPut, path, `{"action":"refuse"}`)
			require.Equal(t, http.StatusOK, status, body)
			assert.Equal(t, refused, reply(t, tt.client))

			status, body = e.call(http.MethodGet, "/access-control-rules", "")
			require.Equal(t, http.StatusOK, status, body)
			assert.JSONEq(t, `[{"network":"`+tt.network+`","action":"refuse"}]`, body)

			status, body = e.call(http.MethodDelete, path, "")
			require.Equal(t, http.StatusNoContent, status, body)
			assert.Equal(t, firstAnswer, reply(t, tt.client))

			status, body = e.call(http.MethodGet, path, "")
			assert.Equal(t, http.StatusNotFound, status, body)

			assert.Zero(t, e.unbound.restartCount())
			assert.Regexp(t, `msg="change applied".*operation=deleteAccessControlRule subject=ci-runner entry=`+
				tt.network+" ", e.service.log.String())
		})
	}
}

// The service refuses these spellings as duplicates, which is right only while Unbound reads each
// pair as one network, where the later declaration decides.
func TestUnboundReadsSpellingsAsOneNetwork(t *testing.T) {
	tests := []struct {
		name, spelling, canonical, client string
	}{
		{name: "host bits set", spelling: "127.9.9.9/8", canonical: "127.0.0.0/8", client: "127.0.0.1"},
		{name: "no prefix length", spelling: "127.0.0.1", canonical: "127.0.0.1/32", client: "127.0.0.1"},
		{name: "leading zero in the length", spelling: "127.1.0.0/08", canonical: "127.0.0.0/8", client: "127.0.0.1"},
		{name: "signed length", spelling: "127.1.0.0/+8", canonical: "127.0.0.0/8", client: "127.0.0.1"},
		{name: "IPv6 spelled out", spelling: "0:0:0:0:0:0:0:1", canonical: "::1/128", client: "::1"},
		{name: "zone identifier", spelling: "::1%lo", canonical: "::1/128", client: "::1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := setup(t)
			t.Cleanup(func() { assert.NoError(t, os.Remove(adminConfig)) })

			for _, order := range [][2]string{{tt.spelling, tt.canonical}, {tt.canonical, tt.spelling}} {
				writeFile(t, adminConfig, "server:\n  access-control: "+order[0]+" deny\n"+
					"  access-control: "+order[1]+" refuse\n", 0o644)
				e.unbound.stop()
				e.unbound.start()

				assert.Equal(t, refused, reply(t, tt.client), "%s last", order[1])
			}
		})
	}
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
	assert.Equal(t, dropped, reply(t, "127.0.0.1"))

	status, body = e.call(http.MethodDelete, "/access-control-rules/127.0.0.0/8", "")
	require.Equal(t, http.StatusNoContent, status, body)
	assert.Equal(t, firstAnswer, reply(t, "127.0.0.1"))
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

	require.Equal(t, firstAnswer, reply(t, "127.0.0.1"))

	e.startService()

	assert.Equal(t, previous, readFile(t, rulesFile))
	assert.Equal(t, []string{"access-control.conf", "stub-zones.conf"}, managedFiles(t))
	assert.Equal(t, dropped, reply(t, "127.0.0.1"))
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
	require.Equal(t, refused, reply(t, "127.0.0.1"))

	status, body := e.call(http.MethodGet, "/access-control-rules", "")
	require.Equal(t, http.StatusOK, status, body)
	assert.JSONEq(t, `[{"network":"127.0.0.0/8","action":"refuse"}]`, body)

	status, body = e.call(http.MethodPut, "/access-control-rules/127.0.0.0/8", `{"action":"allow"}`)
	require.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, firstAnswer, reply(t, "127.0.0.1"))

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
