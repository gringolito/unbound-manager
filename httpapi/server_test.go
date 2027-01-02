package httpapi_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gringolito/unbound-manager/conf"
	"github.com/gringolito/unbound-manager/httpapi"
	"github.com/gringolito/unbound-manager/unbound"
)

// manager is a fake that answers with a fixed error, or holds one zone and one rule.
type manager struct {
	err     error
	stored  []conf.StubZone
	rules   []conf.AccessControlRule
	changes []string
}

func (z *manager) StubZones() ([]conf.StubZone, error) { return z.stored, z.err }

func (z *manager) FindStubZone(conf.Name) (conf.StubZone, error) {
	if z.err != nil {
		return conf.StubZone{}, z.err
	}

	return z.stored[0], nil
}

func (z *manager) record(change string, zone conf.StubZone) error {
	if z.err != nil {
		return z.err
	}

	for _, address := range zone.Addresses {
		change += " " + address.String()
	}

	z.changes = append(z.changes, change)

	return nil
}

func (z *manager) CreateStubZone(_ context.Context, zone conf.StubZone) error {
	return z.record("create "+zone.Name.String(), zone)
}

func (z *manager) UpdateStubZone(_ context.Context, zone conf.StubZone) error {
	return z.record("update "+zone.Name.String(), zone)
}

func (z *manager) DeleteStubZone(_ context.Context, name conf.Name) error {
	return z.record("delete "+name.String(), conf.StubZone{})
}

func (z *manager) AccessControlRules() ([]conf.AccessControlRule, error) { return z.rules, z.err }

func (z *manager) FindAccessControlRule(conf.Network) (conf.AccessControlRule, error) {
	if z.err != nil {
		return conf.AccessControlRule{}, z.err
	}

	return z.rules[0], nil
}

func (z *manager) recordRule(change string) error {
	if z.err != nil {
		return z.err
	}

	z.changes = append(z.changes, change)

	return nil
}

func (z *manager) CreateAccessControlRule(_ context.Context, rule conf.AccessControlRule) error {
	return z.recordRule("create " + rule.Network.String() + " " + rule.Action.String())
}

func (z *manager) UpdateAccessControlRule(_ context.Context, rule conf.AccessControlRule) error {
	return z.recordRule("update " + rule.Network.String() + " " + rule.Action.String())
}

func (z *manager) DeleteAccessControlRule(_ context.Context, network conf.Network) error {
	return z.recordRule("delete " + network.String())
}

func publicPEM(t *testing.T, key crypto.PublicKey) []byte {
	t.Helper()

	der, err := x509.MarshalPKIXPublicKey(key)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

type api struct {
	handler http.Handler
	manager *manager
	logs    *bytes.Buffer
	key     *ecdsa.PrivateKey
	router  routers.Router
}

func setup(t *testing.T) api {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	verifier, err := httpapi.NewVerifier(publicPEM(t, &key.PublicKey))
	require.NoError(t, err)

	doc, err := openapi3.NewLoader().LoadFromFile("../api/openapi.yaml")
	require.NoError(t, err)

	doc.Servers = openapi3.Servers{{URL: "/api/v1"}}
	// The validator can't decode a header whose schema uses "not". Its pattern is still checked.
	doc.Components.Headers["Location"].Value.Schema.Value.Not = nil
	router, err := gorillamux.NewRouter(doc)
	require.NoError(t, err)

	name, err := conf.ParseName("corp.example.net")
	require.NoError(t, err)
	address, err := conf.ParseAddress("192.0.2.53")
	require.NoError(t, err)

	network, err := conf.ParseNetwork("192.168.0.0/16")
	require.NoError(t, err)
	action, err := conf.ParseAction("allow")
	require.NoError(t, err)

	z := &manager{
		stored: []conf.StubZone{{Name: name, Addresses: []conf.Address{address}}},
		rules:  []conf.AccessControlRule{{Network: network, Action: action}},
	}
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	return api{handler: httpapi.New(z, verifier, log), manager: z, logs: logs, key: key, router: router}
}

func sign(t *testing.T, method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
	t.Helper()

	token, err := jwt.NewWithClaims(method, claims).SignedString(key)
	require.NoError(t, err)

	return token
}

func claimsFor(scope string) jwt.MapClaims {
	return jwt.MapClaims{"sub": "ci-runner", "scope": scope, "exp": time.Now().Add(time.Hour).Unix()}
}

func (a api) token(t *testing.T, scope string) string {
	t.Helper()

	return sign(t, jwt.SigningMethodES256, a.key, claimsFor(scope))
}

// call sends a request and checks the response against the specification.
func (a api) call(t *testing.T, method, path, token, body string) (*httptest.ResponseRecorder, string) {
	t.Helper()

	request := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")

	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	recorder := httptest.NewRecorder()
	a.handler.ServeHTTP(recorder, request)
	sent := recorder.Body.String()

	route, params, err := a.router.FindRoute(request)
	require.NoError(t, err)

	validation := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{
			Request: request, PathParams: params, Route: route,
		},
		Status:  recorder.Code,
		Header:  recorder.Header(),
		Options: &openapi3filter.Options{IncludeResponseStatus: true},
	}
	validation.SetBodyBytes([]byte(sent))
	require.NoError(t, openapi3filter.ValidateResponse(t.Context(), validation), sent)

	return recorder, sent
}

type problem struct {
	RequestID     string    `json:"requestId"`
	Code          string    `json:"code"`
	Detail        string    `json:"detail"`
	Scope         string    `json:"scope"`
	File          string    `json:"file"`
	UnboundOutput *[]string `json:"unboundOutput"`
	Errors        []struct {
		Field string `json:"field"`
	} `json:"errors"`
}

func decode(t *testing.T, body string) problem {
	t.Helper()

	var p problem
	require.NoError(t, json.Unmarshal([]byte(body), &p))

	return p
}

func TestOperations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, method, path, scope, body string
		status                          int
		want                            string
		location                        string
		changes                         []string
		entry                           string
	}{
		{
			name: "list", method: "GET", path: "/stub-zones", scope: "unbound:read", status: 200,
			want: `[{"name":"corp.example.net","addresses":["192.0.2.53"]}]`,
		},
		{
			name: "read", method: "GET", path: "/stub-zones/Corp.Example.NET.", scope: "unbound:write", status: 200,
			want: `{"name":"corp.example.net","addresses":["192.0.2.53"]}`,
		},
		{
			name: "create", method: "POST", path: "/stub-zones", scope: "unbound:write",
			body:     `{"name":"Lab.Example.NET.","addresses":["192.0.2.1","2001:DB8:0::1"]}`,
			status:   201,
			want:     `{"name":"lab.example.net","addresses":["192.0.2.1","2001:db8::1"]}`,
			location: "/api/v1/stub-zones/lab.example.net",
			changes:  []string{"create lab.example.net 192.0.2.1 2001:db8::1"},
			entry:    "lab.example.net",
		},
		{
			name: "update", method: "PUT", path: "/stub-zones/corp.example.net", scope: "unbound:read unbound:write",
			body: `{"addresses":["192.0.2.54"]}`, status: 200,
			want:    `{"name":"corp.example.net","addresses":["192.0.2.54"]}`,
			changes: []string{"update corp.example.net 192.0.2.54"},
			entry:   "corp.example.net",
		},
		{
			name: "delete", method: "DELETE", path: "/stub-zones/corp.example.net.", scope: "unbound:write",
			status: 204, changes: []string{"delete corp.example.net"},
		},
		{
			name: "list rules", method: "GET", path: "/access-control-rules", scope: "unbound:read", status: 200,
			want: `[{"network":"192.168.0.0/16","action":"allow"}]`,
		},
		{
			name: "read a rule with host bits", method: "GET", path: "/access-control-rules/192.168.9.9/16",
			scope: "unbound:read", status: 200, want: `{"network":"192.168.0.0/16","action":"allow"}`,
			entry: "192.168.0.0/16",
		},
		{
			name: "create a rule", method: "POST", path: "/access-control-rules", scope: "unbound:write",
			body:     `{"network":"2001:DB8:0::1/32","action":"refuse_non_local"}`,
			status:   201,
			want:     `{"network":"2001:db8::/32","action":"refuse_non_local"}`,
			location: "/api/v1/access-control-rules/2001:db8::/32",
			changes:  []string{"create 2001:db8::/32 refuse_non_local"},
			entry:    "2001:db8::/32",
		},
		{
			name: "create a rule for one host", method: "POST", path: "/access-control-rules", scope: "unbound:write",
			body: `{"network":"192.0.2.1","action":"deny"}`, status: 201,
			want:     `{"network":"192.0.2.1/32","action":"deny"}`,
			location: "/api/v1/access-control-rules/192.0.2.1/32",
			changes:  []string{"create 192.0.2.1/32 deny"},
		},
		{
			name: "update a rule", method: "PUT", path: "/access-control-rules/::/0", scope: "unbound:write",
			body: `{"action":"deny"}`, status: 200, want: `{"network":"::/0","action":"deny"}`,
			changes: []string{"update ::/0 deny"}, entry: "::/0",
		},
		{
			name: "delete a rule", method: "DELETE", path: "/access-control-rules/2001:DB8:0:0::1/128",
			scope: "unbound:write", status: 204, changes: []string{"delete 2001:db8::1/128"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := setup(t)
			token := a.token(t, tt.scope)

			response, body := a.call(t, tt.method, tt.path, token, tt.body)

			assert.Equal(t, tt.status, response.Code)
			assert.Equal(t, tt.location, response.Header().Get("Location"))
			assert.Equal(t, tt.changes, a.manager.changes)
			assert.NotContains(t, a.logs.String(), token)

			if tt.entry != "" {
				assert.Contains(t, a.logs.String(), "entry="+tt.entry+" ")
			}

			if tt.want == "" {
				assert.Empty(t, body)
				return
			}

			assert.JSONEq(t, tt.want, body)
		})
	}
}

func TestChangesAreLoggedWithTheSubject(t *testing.T) {
	t.Parallel()

	a := setup(t)

	a.call(t, "DELETE", "/stub-zones/corp.example.net", a.token(t, "unbound:write"), "")

	assert.Regexp(t, `level=INFO msg="change applied" request_id=\w+ operation=deleteStubZone `+
		`subject=ci-runner entry=corp.example.net status=204`, a.logs.String())
}

func TestRejectedTokens(t *testing.T) {
	t.Parallel()

	other, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	without := func(claim string) jwt.MapClaims {
		claims := claimsFor("unbound:write")
		delete(claims, claim)

		return claims
	}
	with := func(claim string, value any) jwt.MapClaims {
		claims := claimsFor("unbound:write")
		claims[claim] = value

		return claims
	}

	tests := []struct {
		name  string
		token func(*testing.T, api) string
	}{
		{name: "none", token: func(*testing.T, api) string { return "" }},
		{name: "not a token", token: func(*testing.T, api) string { return "letmein" }},
		{name: "expired", token: func(t *testing.T, a api) string {
			return sign(t, jwt.SigningMethodES256, a.key, with("exp", time.Now().Add(-time.Minute).Unix()))
		}},
		{name: "not yet valid", token: func(t *testing.T, a api) string {
			return sign(t, jwt.SigningMethodES256, a.key, with("nbf", time.Now().Add(time.Hour).Unix()))
		}},
		{name: "never expires", token: func(t *testing.T, a api) string {
			return sign(t, jwt.SigningMethodES256, a.key, without("exp"))
		}},
		{name: "no subject", token: func(t *testing.T, a api) string {
			return sign(t, jwt.SigningMethodES256, a.key, without("sub"))
		}},
		{name: "signed by another key", token: func(t *testing.T, _ api) string {
			return sign(t, jwt.SigningMethodES256, other, claimsFor("unbound:write"))
		}},
		{name: "HMAC with the public key", token: func(t *testing.T, a api) string {
			return sign(t, jwt.SigningMethodHS256, publicPEM(t, &a.key.PublicKey), claimsFor("unbound:write"))
		}},
		{name: "marker in the header", token: func(*testing.T, api) string {
			// {"alg":"MARKER","typ":"JWT"} . {} . x
			return "eyJhbGciOiJNQVJLRVIiLCJ0eXAiOiJKV1QifQ.e30.eA"
		}},
		{name: "unsigned", token: func(t *testing.T, _ api) string {
			return sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, claimsFor("unbound:write"))
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := setup(t)
			token := tt.token(t, a)

			response, body := a.call(t, "DELETE", "/stub-zones/corp.example.net", token, "")

			assert.Equal(t, http.StatusUnauthorized, response.Code)
			assert.Equal(t, "unauthenticated", decode(t, body).Code)
			assert.Empty(t, a.manager.changes)

			if token != "" {
				assert.NotContains(t, a.logs.String(), token)
				assert.NotContains(t, a.logs.String(), "MARKER")
			}
		})
	}
}

func TestMissingScope(t *testing.T) {
	t.Parallel()

	tests := []struct{ name, method, path, scope, body, want string }{
		{name: "create with read", method: "POST", path: "/stub-zones", scope: "unbound:read", body: `{}`, want: "unbound:write"},
		{name: "update with read", method: "PUT", path: "/stub-zones/a", scope: "unbound:read", body: `{}`, want: "unbound:write"},
		{name: "delete with read", method: "DELETE", path: "/stub-zones/a", scope: "unbound:read", want: "unbound:write"},
		{name: "list with none", method: "GET", path: "/stub-zones", scope: "", want: "unbound:read"},
		{name: "read with another", method: "GET", path: "/stub-zones/a", scope: "unbound:readonly", want: "unbound:read"},
		{name: "create a rule with read", method: "POST", path: "/access-control-rules", scope: "unbound:read", body: `{}`, want: "unbound:write"},
		{name: "update a rule with read", method: "PUT", path: "/access-control-rules/10.0.0.0/8", scope: "unbound:read", body: `{}`, want: "unbound:write"},
		{name: "delete a rule with read", method: "DELETE", path: "/access-control-rules/10.0.0.0/8", scope: "unbound:read", want: "unbound:write"},
		{name: "list rules with none", method: "GET", path: "/access-control-rules", scope: "", want: "unbound:read"},
		{name: "read a rule with none", method: "GET", path: "/access-control-rules/10.0.0.0/8", scope: "", want: "unbound:read"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := setup(t)

			response, body := a.call(t, tt.method, tt.path, a.token(t, tt.scope), tt.body)

			p := decode(t, body)
			assert.Equal(t, http.StatusForbidden, response.Code)
			assert.Equal(t, "missing_scope", p.Code)
			assert.Equal(t, tt.want, p.Scope)
			assert.Contains(t, p.Detail, tt.want)
			assert.Empty(t, a.manager.changes)
		})
	}
}

func TestInvalidInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, method, path, body string
		fields                   []string
	}{
		{name: "line break in name", method: "POST", body: `{"name":"a\nserver:","addresses":["192.0.2.1"]}`, fields: []string{"/name"}},
		{name: "quote in name", method: "POST", body: `{"name":"a\"","addresses":["192.0.2.1"]}`, fields: []string{"/name"}},
		{name: "comment in name", method: "POST", body: `{"name":"a#","addresses":["192.0.2.1"]}`, fields: []string{"/name"}},
		{
			name: "every bad address", method: "POST",
			body:   `{"name":"a","addresses":["192.0.2.1\n","192.0.2.2#","\"192.0.2.3","192.0.2.4",5,null]}`,
			fields: []string{"/addresses/0", "/addresses/1", "/addresses/2", "/addresses/4", "/addresses/5"},
		},
		{name: "repeated address", method: "POST", body: `{"name":"a","addresses":["2001:db8::1","2001:DB8:0::1"]}`, fields: []string{"/addresses/1"}},
		{name: "no fields", method: "POST", body: `{}`, fields: []string{"/name", "/addresses"}},
		{name: "null fields", method: "POST", body: `{"name":null,"addresses":null}`, fields: []string{"/name", "/addresses"}},
		{name: "empty list", method: "POST", body: `{"name":"a","addresses":[]}`, fields: []string{"/addresses"}},
		{name: "unknown field", method: "POST", body: `{"name":"a","addresses":["192.0.2.1"],"a/b":1}`, fields: []string{"/a~1b"}},
		{name: "field in another case", method: "POST", body: `{"Name":"a","addresses":["192.0.2.1"]}`, fields: []string{"/Name", "/name"}},
		{name: "repeated field", method: "POST", body: `{"name":"a","name":"b","addresses":["192.0.2.1"]}`, fields: []string{""}},
		{name: "not an object", method: "POST", body: `[]`, fields: []string{""}},
		{name: "null body", method: "POST", body: `null`, fields: []string{""}},
		{name: "two values", method: "POST", body: `{}{}`, fields: []string{""}},
		{name: "too large", method: "POST", body: `{"name":"` + strings.Repeat("a", 1<<17) + `"}`, fields: []string{""}},
		{name: "rename", method: "PUT", path: "/a", body: `{"name":"b","addresses":["192.0.2.1"]}`, fields: []string{"/name"}},
		{name: "path and body", method: "PUT", path: "/a%0Ab", body: `{}`, fields: []string{"zoneName", "/addresses"}},
		{name: "quote in path", method: "DELETE", path: "/a%22", fields: []string{"zoneName"}},
		{name: "comment in path", method: "GET", path: "/a%23", fields: []string{"zoneName"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := setup(t)

			response, body := a.call(t, tt.method, "/stub-zones"+tt.path, a.token(t, "unbound:write"), tt.body)

			p := decode(t, body)
			assert.Equal(t, http.StatusBadRequest, response.Code)
			assert.Equal(t, "invalid_input", p.Code)

			fields := make([]string, len(p.Errors))
			for i, e := range p.Errors {
				fields[i] = e.Field
			}

			assert.Equal(t, tt.fields, fields)
			assert.Empty(t, a.manager.changes)
		})
	}
}

func TestInvalidRuleInput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, method, path, body string
		fields                   []string
		// entry is the network that the log names, when the request has a valid one.
		entry string
	}{
		{name: "line break in the network", method: "POST", body: `{"network":"10.0.0.0/8\n","action":"allow"}`, fields: []string{"/network"}},
		{name: "a second value in the network", method: "POST", body: `{"network":"10.0.0.0/8 allow","action":"deny"}`, fields: []string{"/network"}},
		{name: "line break in the action", method: "POST", body: `{"network":"10.0.0.0/8","action":"allow\nserver:"}`, fields: []string{"/action"}, entry: "10.0.0.0/8"},
		{name: "zone identifier", method: "POST", body: `{"network":"fe80::1%eth0","action":"allow"}`, fields: []string{"/network"}},
		{name: "no fields", method: "POST", body: `{}`, fields: []string{"/network", "/action"}},
		{name: "wrong types", method: "POST", body: `{"network":8,"action":["allow"]}`, fields: []string{"/network", "/action"}},
		{name: "unknown field", method: "POST", body: `{"network":"10.0.0.0/8","action":"allow","tag":"a"}`, fields: []string{"/tag"}, entry: "10.0.0.0/8"},
		{name: "not an object", method: "POST", body: `[]`, fields: []string{""}},
		{name: "change the network", method: "PUT", path: "/10.0.0.0/8", body: `{"network":"10.0.0.0/8","action":"allow"}`, fields: []string{"/network"}, entry: "10.0.0.0/8"},
		{name: "path and body", method: "PUT", path: "/a/b", body: `{}`, fields: []string{"address", "prefixLength", "/action"}},
		{name: "bad address with a valid length", method: "PUT", path: "/a/8", body: `{"action":"deny"}`, fields: []string{"address"}},
		{name: "prefix in the address", method: "GET", path: "/10.0.0.0%2F8/8", fields: []string{"address"}},
		{name: "length too long for IPv4", method: "GET", path: "/10.0.0.0/33", fields: []string{"prefixLength"}},
		{name: "length too long for IPv6", method: "DELETE", path: "/::/129", fields: []string{"prefixLength"}},
		{name: "leading zero in the length", method: "DELETE", path: "/10.0.0.0/08", fields: []string{"prefixLength"}},
		{name: "line break in the length", method: "DELETE", path: "/10.0.0.0/8%0A", fields: []string{"prefixLength"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := setup(t)

			// The specification doesn't match some of these paths, so call can't check the response.
			request := httptest.NewRequestWithContext(t.Context(), tt.method,
				"/api/v1/access-control-rules"+tt.path, strings.NewReader(tt.body))
			request.Header.Set("Authorization", "Bearer "+a.token(t, "unbound:write"))

			response := httptest.NewRecorder()
			a.handler.ServeHTTP(response, request)

			p := decode(t, response.Body.String())
			assert.Equal(t, http.StatusBadRequest, response.Code)
			assert.Equal(t, "invalid_input", p.Code)

			fields := make([]string, len(p.Errors))
			for i, e := range p.Errors {
				fields[i] = e.Field
			}

			assert.Equal(t, tt.fields, fields)
			assert.Empty(t, a.manager.changes)

			if tt.entry == "" {
				assert.NotContains(t, a.logs.String(), "entry=")
				return
			}

			assert.Contains(t, a.logs.String(), "entry="+tt.entry+" ")
		})
	}
}

func TestRuleFailures(t *testing.T) {
	t.Parallel()

	const rule = "/access-control-rules/10.0.0.0/8"

	tests := []struct {
		name, method, path, body string
		err                      error
		status                   int
		code                     string
		// entry is the network that the log names. A list is about no one rule.
		entry string
	}{
		{name: "read a missing rule", method: "GET", path: rule, err: unbound.ErrNotFound, status: 404, code: "not_found", entry: "10.0.0.0/8"},
		{name: "update a missing rule", method: "PUT", path: rule, body: `{"action":"deny"}`, err: unbound.ErrNotFound, status: 404, code: "not_found", entry: "10.0.0.0/8"},
		{name: "delete a missing rule", method: "DELETE", path: rule, err: unbound.ErrNotFound, status: 404, code: "not_found", entry: "10.0.0.0/8"},
		{
			name: "create an existing rule", method: "POST", path: "/access-control-rules",
			body: `{"network":"10.0.0.0/8","action":"deny"}`, err: &unbound.ExistsError{File: "/etc/unbound/m/lab.conf"},
			status: 409, code: "already_exists", entry: "10.0.0.0/8",
		},
		{name: "delete rejected", method: "DELETE", path: rule, err: &unbound.RejectedError{}, status: 422, code: "change_rejected", entry: "10.0.0.0/8"},
		{
			name: "list unreadable", method: "GET", path: "/access-control-rules",
			err: &unbound.UnreadableError{File: "/etc/unbound/m/x.conf", Err: assert.AnError}, status: 500, code: "unreadable_configuration",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := setup(t)
			a.manager.err = tt.err

			response, body := a.call(t, tt.method, tt.path, a.token(t, "unbound:write"), tt.body)

			assert.Equal(t, tt.status, response.Code)
			assert.Equal(t, tt.code, decode(t, body).Code)

			if tt.entry == "" {
				assert.NotContains(t, a.logs.String(), "entry=")
				return
			}

			assert.Contains(t, a.logs.String(), "entry="+tt.entry+" ")
		})
	}
}

func TestFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		err    error
		status int
		want   problem
		log    string
		method string
	}{
		{name: "not found", err: unbound.ErrNotFound, status: 404, want: problem{Code: "not_found", Detail: "The entry doesn't exist."}, log: "level=WARN"},
		{
			name: "already exists", err: &unbound.ExistsError{File: "/etc/unbound/m/lab.conf"}, status: 409,
			want: problem{Code: "already_exists", Detail: "The entry is already declared.", File: "/etc/unbound/m/lab.conf"},
			log:  "level=WARN",
		},
		{
			name: "no turn for the change", status: 409,
			err:  fmt.Errorf("%w: %w", unbound.ErrNotStarted, context.DeadlineExceeded),
			want: problem{Code: "conflicting_change", Detail: "Another change got in the way. Retry the request."},
			log:  `level=WARN msg="request failed"`,
		},
		{
			name: "the client gave up waiting", status: 409,
			err:  fmt.Errorf("%w: %w", unbound.ErrNotStarted, context.Canceled),
			want: problem{Code: "conflicting_change", Detail: "Another change got in the way. Retry the request."},
			log:  `reason="the change didn't start: context canceled"`,
		},
		{
			name: "rejected", err: &unbound.RejectedError{Output: []string{"error: one", "error: two"}}, status: 422,
			want: problem{Code: "change_rejected", Detail: "Unbound rejected the change.", UnboundOutput: &[]string{"error: one", "error: two"}},
			log:  "error: two",
		},
		{
			name: "stopped", status: 422,
			err:  fmt.Errorf("rolled back /etc/unbound/m/x.conf: %w", &unbound.RejectedError{Stopped: true, Cause: errors.New("connection refused")}),
			want: problem{Code: "change_rejected", Detail: "Unbound stopped after the reload. The previous files are back.", UnboundOutput: &[]string{}},
			log:  `error="rolled back /etc/unbound/m/x.conf: unbound stopped after the reload: connection refused"`,
		},
		{
			name: "unreadable", err: &unbound.UnreadableError{File: "/etc/unbound/m/x.conf", Err: assert.AnError}, status: 500,
			want: problem{Code: "unreadable_configuration", Detail: "A configuration file can't be read.", File: "/etc/unbound/m/x.conf"},
			log:  "level=ERROR",
		},
		{
			name: "internal", err: assert.AnError, status: 500,
			want: problem{Code: "internal_error", Detail: "The service failed to handle the request."},
			log:  assert.AnError.Error(),
		},
		{
			name: "delete a missing zone", method: "DELETE", err: unbound.ErrNotFound, status: 404,
			want: problem{Code: "not_found", Detail: "The entry doesn't exist."}, log: "entry=a ",
		},
		{
			name: "delete rejected", method: "DELETE", err: &unbound.RejectedError{Output: []string{"error: one"}}, status: 422,
			want: problem{Code: "change_rejected", Detail: "Unbound rejected the change.", UnboundOutput: &[]string{"error: one"}},
			log:  "entry=a ",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a := setup(t)
			a.manager.err = tt.err

			// A list can't answer 404, 409 or 422, so the status picks an operation that can.
			method, path, body := cmp.Or(tt.method, "PUT"), "/stub-zones/a", `{"addresses":["192.0.2.1"]}`
			if tt.status == http.StatusConflict {
				method, path, body = "POST", "/stub-zones", `{"name":"a","addresses":["192.0.2.1"]}`
			}

			response, sent := a.call(t, method, path, a.token(t, "unbound:write"), body)

			assert.Equal(t, tt.status, response.Code)
			p := decode(t, sent)
			assert.Contains(t, a.logs.String(), "request_id="+p.RequestID+" ")
			assert.Contains(t, a.logs.String(), "entry=a ")

			p.RequestID = ""
			assert.Equal(t, tt.want, p)
			assert.Contains(t, a.logs.String(), tt.log)

			if tt.status == http.StatusInternalServerError {
				assert.NotContains(t, sent, assert.AnError.Error())
			}
		})
	}
}

func TestVerifierKeys(t *testing.T) {
	t.Parallel()

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	edPublic, edPrivate, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)

	tests := []struct {
		name    string
		public  crypto.PublicKey
		private any
		method  jwt.SigningMethod
	}{
		{name: "RSA", public: &rsaKey.PublicKey, private: rsaKey, method: jwt.SigningMethodRS256},
		{name: "Ed25519", public: edPublic, private: edPrivate, method: jwt.SigningMethodEdDSA},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			verifier, err := httpapi.NewVerifier(publicPEM(t, tt.public))
			require.NoError(t, err)

			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/stub-zones", http.NoBody)
			request.Header.Set("Authorization", "Bearer "+sign(t, tt.method, tt.private, claimsFor("unbound:read")))

			recorder := httptest.NewRecorder()
			httpapi.New(&manager{}, verifier, slog.New(slog.DiscardHandler)).ServeHTTP(recorder, request)

			assert.Equal(t, http.StatusOK, recorder.Code)
			assert.JSONEq(t, "[]", recorder.Body.String())
		})
	}

	for name, key := range map[string]string{"empty": "", "a secret": "hunter2", "a private key": "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := httpapi.NewVerifier([]byte(key))

			assert.Error(t, err)
		})
	}
}
