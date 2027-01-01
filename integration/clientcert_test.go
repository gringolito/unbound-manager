//go:build integration

package integration_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClientCertificateIsRequired(t *testing.T) {
	e := setup(t)

	authorityKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	authority := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	authorityDER, err := x509.CreateCertificate(rand.Reader, authority, authority, &authorityKey.PublicKey, authorityKey)
	require.NoError(t, err)

	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	client := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		NotBefore:    authority.NotBefore,
		NotAfter:     authority.NotAfter,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	clientDER, err := x509.CreateCertificate(rand.Reader, client, authority, &clientKey.PublicKey, authorityKey)
	require.NoError(t, err)

	path := filepath.Join(e.dir, "client-ca.crt")
	writeFile(t, path, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authorityDER})), 0o644)
	e.startService(func(flags map[string]string) { flags["tls-client-ca"] = path })

	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, serviceURL+"/stub-zones", http.NoBody)
	require.NoError(t, err)
	request.Header.Set("Authorization", "Bearer "+e.token("unbound:write"))

	response, err := e.client.Do(request)
	if err == nil {
		require.NoError(t, response.Body.Close())
	}

	require.ErrorContains(t, err, "remote error: tls:")

	transport, ok := e.client.Transport.(*http.Transport)
	require.True(t, ok)

	transport.TLSClientConfig.Certificates = []tls.Certificate{{Certificate: [][]byte{clientDER}, PrivateKey: clientKey}}

	status, body := e.call(http.MethodGet, "/stub-zones", "")
	assert.Equal(t, http.StatusOK, status, body)
}
