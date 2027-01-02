package httpapi

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"time"
)

// RequireClientCertificate makes config refuse every connection without a client certificate signed
// by one of the PEM authorities. It leaves config as it was when the content is damaged or none of
// them can be used.
func RequireClientCertificate(config *tls.Config, authorities []byte) error {
	pool := x509.NewCertPool()
	usable := false
	blocks := 0
	now := time.Now()

	for block, rest := pem.Decode(authorities); block != nil; block, rest = pem.Decode(rest) {
		blocks++

		if block.Type != "CERTIFICATE" {
			return fmt.Errorf("httpapi: the client authority file holds a %s block", block.Type)
		}

		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return fmt.Errorf("httpapi: parse a certificate of the client authority: %w", err)
		}

		// A certificate that isn't an authority would otherwise be trusted as a client's own. The
		// handshake checks the dates, so an authority that isn't valid yet works once it is.
		if certificate.IsCA {
			pool.AddCert(certificate)

			usable = usable || signsClients(certificate, now)
		}
	}

	// pem.Decode skips what it can't decode. Both markers are counted in case one of them is damaged.
	if blocks != bytes.Count(authorities, []byte("-----BEGIN ")) || blocks != bytes.Count(authorities, []byte("-----END ")) {
		return errors.New("httpapi: the client authority file holds a damaged PEM block")
	}

	if !usable {
		return errors.New("httpapi: the client authority file holds no usable certificate")
	}

	config.ClientCAs = pool
	config.ClientAuth = tls.RequireAndVerifyClientCert

	return nil
}

func signsClients(authority *x509.Certificate, now time.Time) bool {
	if now.Before(authority.NotBefore) || now.After(authority.NotAfter) {
		return false
	}

	if authority.KeyUsage != 0 && authority.KeyUsage&x509.KeyUsageCertSign == 0 {
		return false
	}

	if len(authority.ExtKeyUsage)+len(authority.UnknownExtKeyUsage) == 0 {
		return true
	}

	return slices.Contains(authority.ExtKeyUsage, x509.ExtKeyUsageClientAuth) ||
		slices.Contains(authority.ExtKeyUsage, x509.ExtKeyUsageAny)
}
