package httpapi_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/gringolito/unbound-manager/httpapi"
)

type issued struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
}

func (i issued) pem() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: i.certificate.Raw})
}

// issue signs the template with the parent, or with its own key when there is none.
func issue(t *testing.T, template x509.Certificate, parent *issued) issued {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	template.SerialNumber = big.NewInt(1)
	if template.NotAfter.IsZero() {
		template.NotBefore, template.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	}

	signer := issued{certificate: &template, key: key}
	if parent != nil {
		signer = *parent
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, signer.certificate, &key.PublicKey, signer.key)
	require.NoError(t, err)
	certificate, err := x509.ParseCertificate(der)
	require.NoError(t, err)

	return issued{certificate: certificate, key: key}
}

func authority() x509.Certificate {
	return x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
}

func clientTemplate() x509.Certificate {
	return x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
}

// lapsed moves the template's validity window by offset from now.
func lapsed(template x509.Certificate, offset time.Duration) x509.Certificate {
	template.NotBefore = time.Now().Add(offset - time.Hour)
	template.NotAfter = time.Now().Add(offset + time.Hour)

	return template
}

// createZone sends a write request over TLS to a service that requires a certificate from one of
// the authorities.
func createZone(t *testing.T, authorities []byte, client *issued, scope string) (api, int, error) {
	t.Helper()

	a := setup(t)
	server := httptest.NewUnstartedServer(a.handler)
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	require.NoError(t, httpapi.RequireClientCertificate(server.TLS, authorities))
	server.StartTLS()
	t.Cleanup(server.Close)

	transport, ok := server.Client().Transport.(*http.Transport)
	require.True(t, ok)

	if client != nil {
		// Certificates would hold back one that the server's authorities didn't sign.
		transport.TLSClientConfig.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return &tls.Certificate{Certificate: [][]byte{client.certificate.Raw}, PrivateKey: client.key}, nil
		}
	}

	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/v1/stub-zones",
		strings.NewReader(`{"name":"lab.example.net","addresses":["192.0.2.54"]}`))
	require.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")

	if scope != "" {
		request.Header.Set("Authorization", "Bearer "+a.token(t, scope))
	}

	response, err := server.Client().Do(request)
	if err != nil {
		return a, 0, err
	}

	require.NoError(t, response.Body.Close())

	return a, response.StatusCode, nil
}

// rotation is an authority file in the middle of a replacement, with entries that must stay
// harmless.
type rotation struct {
	content                           []byte
	retiring, trusted, other, expired issued
	stray                             issued
}

func newRotation(t *testing.T) rotation {
	t.Helper()

	r := rotation{
		retiring: issue(t, authority(), nil),
		trusted:  issue(t, authority(), nil),
		other:    issue(t, authority(), nil),
		expired:  issue(t, lapsed(authority(), -2*time.Hour), nil),
	}
	r.stray = issue(t, clientTemplate(), &r.other)
	r.content = slices.Concat(r.expired.pem(), r.stray.pem(), []byte("# The old authority\n"), r.retiring.pem(),
		[]byte("# The new authority\n"), r.trusted.pem())

	return r
}

func TestClientCertificateRefused(t *testing.T) {
	t.Parallel()

	r := newRotation(t)
	serverOnly := x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}

	tests := []struct {
		name   string
		client *issued
	}{
		{name: "no certificate"},
		{name: "expired certificate", client: new(issue(t, lapsed(clientTemplate(), -2*time.Hour), &r.trusted))},
		{name: "expired authority", client: new(issue(t, clientTemplate(), &r.expired))},
		{name: "another authority", client: new(issue(t, clientTemplate(), &r.other))},
		{name: "listed certificate that isn't an authority", client: &r.stray},
		{name: "self-signed certificate", client: new(issue(t, clientTemplate(), nil))},
		{name: "server certificate", client: new(issue(t, serverOnly, &r.trusted))},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a, _, err := createZone(t, r.content, tt.client, "unbound:write")

			require.ErrorContains(t, err, "remote error: tls:")
			assert.Empty(t, a.manager.changes)
		})
	}
}

func TestClientCertificateStillNeedsToken(t *testing.T) {
	t.Parallel()

	r := newRotation(t)
	current := issue(t, clientTemplate(), &r.trusted)
	old := issue(t, clientTemplate(), &r.retiring)

	tests := []struct {
		name   string
		client issued
		scope  string
		status int
	}{
		{name: "write token", client: current, scope: "unbound:write", status: http.StatusCreated},
		{name: "retiring authority", client: old, scope: "unbound:write", status: http.StatusCreated},
		{name: "no token", client: current, status: http.StatusUnauthorized},
		{name: "read token", client: current, scope: "unbound:read", status: http.StatusForbidden},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, status, err := createZone(t, r.content, &tt.client, tt.scope)

			require.NoError(t, err)
			assert.Equal(t, tt.status, status)
		})
	}
}

func TestAuthorityNotYetValidIsKept(t *testing.T) {
	t.Parallel()

	trusted := issue(t, authority(), nil)
	future := issue(t, lapsed(authority(), 2*time.Hour), nil)

	want := x509.NewCertPool()
	want.AddCert(trusted.certificate)
	want.AddCert(future.certificate)

	config := &tls.Config{MinVersion: tls.VersionTLS12}

	require.NoError(t, httpapi.RequireClientCertificate(config, slices.Concat(trusted.pem(), future.pem())))
	assert.True(t, want.Equal(config.ClientCAs), "the authority is trusted once it becomes valid")
}

func TestClientAuthorityThatIsAccepted(t *testing.T) {
	t.Parallel()

	forClients := authority()
	forClients.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}

	anyPurpose := authority()
	anyPurpose.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageAny}

	noKeyUsage := authority()
	noKeyUsage.KeyUsage = 0

	tests := []struct {
		name     string
		template x509.Certificate
	}{
		{name: "lists client authentication", template: forClients},
		{name: "lists any extended key usage", template: anyPurpose},
		{name: "no key usage", template: noKeyUsage},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			config := &tls.Config{MinVersion: tls.VersionTLS12}

			require.NoError(t, httpapi.RequireClientCertificate(config, issue(t, tt.template, nil).pem()))
			assert.Equal(t, tls.RequireAndVerifyClientCert, config.ClientAuth)
		})
	}
}

func TestClientAuthorityThatCantBeUsed(t *testing.T) {
	t.Parallel()

	trusted := issue(t, authority(), nil)

	signsNothing := authority()
	signsNothing.KeyUsage = x509.KeyUsageDigitalSignature

	serversOnly := authority()
	serversOnly.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}

	broken := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a certificate")})
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("secret")})
	truncated := trusted.pem()[:100]

	tests := []struct {
		name    string
		content []byte
		message string
	}{
		{name: "empty", message: "no usable certificate"},
		{name: "not PEM", content: []byte("not a certificate"), message: "no usable certificate"},
		{name: "expired authority", content: issue(t, lapsed(authority(), -2*time.Hour), nil).pem(), message: "no usable certificate"},
		{name: "authority not yet valid", content: issue(t, lapsed(authority(), 2*time.Hour), nil).pem(), message: "no usable certificate"},
		{name: "not an authority", content: issue(t, clientTemplate(), &trusted).pem(), message: "no usable certificate"},
		{name: "key can't sign certificates", content: issue(t, signsNothing, nil).pem(), message: "no usable certificate"},
		{name: "authority for servers only", content: issue(t, serversOnly, nil).pem(), message: "no usable certificate"},
		{name: "unreadable certificate", content: slices.Concat(trusted.pem(), broken), message: "parse a certificate"},
		{name: "private key", content: slices.Concat(trusted.pem(), key), message: "PRIVATE KEY block"},
		{name: "truncated second certificate", content: slices.Concat(trusted.pem(), truncated), message: "damaged PEM block"},
		{name: "truncated first certificate", content: slices.Concat(truncated, []byte("\n"), trusted.pem()), message: "damaged PEM block"},
		{name: "damaged BEGIN line", content: slices.Concat(trusted.pem(), trusted.pem()[1:]), message: "damaged PEM block"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			config := &tls.Config{MinVersion: tls.VersionTLS12}

			err := httpapi.RequireClientCertificate(config, tt.content)

			require.ErrorContains(t, err, tt.message)
			assert.Equal(t, tls.NoClientCert, config.ClientAuth)
			assert.Nil(t, config.ClientCAs)
		})
	}
}
