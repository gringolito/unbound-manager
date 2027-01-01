package httpapi

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/golang-jwt/jwt/v5"
)

const (
	scopeRead  = "unbound:read"
	scopeWrite = "unbound:write"
)

var errNoSubject = errors.New("token has no subject")

type claims struct {
	jwt.RegisteredClaims

	Scope string `json:"scope"`
}

func (c claims) allows(scope string) bool {
	scopes := strings.Fields(c.Scope)

	return slices.Contains(scopes, scope) || slices.Contains(scopes, scopeWrite)
}

// Verifier checks bearer tokens against one public key.
type Verifier struct {
	key    crypto.PublicKey
	parser *jwt.Parser
}

// NewVerifier takes a PEM public key: RSA, ECDSA or Ed25519.
func NewVerifier(publicKey []byte) (*Verifier, error) {
	block, _ := pem.Decode(publicKey)
	if block == nil || block.Type != "PUBLIC KEY" {
		return nil, errors.New("httpapi: the token key isn't a PEM public key")
	}

	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("httpapi: parse the token key: %w", err)
	}

	// Allowing only the key's own algorithms stops a token from choosing how it is checked.
	var methods []string

	switch key.(type) {
	case *rsa.PublicKey:
		methods = []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512"}
	case *ecdsa.PublicKey:
		methods = []string{"ES256", "ES384", "ES512"}
	case ed25519.PublicKey:
		methods = []string{"EdDSA"}
	default:
		return nil, fmt.Errorf("httpapi: unsupported token key type %T", key)
	}

	return &Verifier{key: key, parser: jwt.NewParser(jwt.WithValidMethods(methods), jwt.WithExpirationRequired())}, nil
}

// verify reads an Authorization header. Its errors are safe to log: they never quote the token.
func (v *Verifier) verify(header string) (claims, error) {
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return claims{}, errors.New("no bearer token")
	}

	var c claims

	_, err := v.parser.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return v.key, nil })
	if err != nil {
		// The library's messages can quote parts of the token, so only the kind of failure is kept.
		for _, reason := range []error{
			jwt.ErrTokenExpired, jwt.ErrTokenNotValidYet, jwt.ErrTokenSignatureInvalid,
			jwt.ErrTokenRequiredClaimMissing, jwt.ErrTokenMalformed,
		} {
			if errors.Is(err, reason) {
				return claims{}, reason
			}
		}

		return claims{}, jwt.ErrTokenUnverifiable
	}

	if c.Subject == "" {
		return claims{}, errNoSubject
	}

	return c, nil
}
