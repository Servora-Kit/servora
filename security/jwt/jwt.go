// Package jwt provides claims-neutral RS256 signing and verification primitives.
package jwt

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"reflect"

	"github.com/golang-jwt/jwt/v5"
)

// Signer signs arbitrary JWT claims with one RSA private key.
type Signer struct {
	key *rsa.PrivateKey
	kid string
}

// NewSigner accepts PEM-encoded PKCS#1 or PKCS#8 RSA private keys.
func NewSigner(privateKeyPEM []byte) (*Signer, error) {
	block, _ := pem.Decode(privateKeyPEM)
	if block == nil {
		return nil, fmt.Errorf("jwt: failed to decode PEM block")
	}

	key, pkcs1Err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if pkcs1Err != nil {
		pkcs8Key, pkcs8Err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if pkcs8Err != nil {
			return nil, fmt.Errorf("jwt: failed to parse private key as PKCS#1 or PKCS#8: %w", errors.Join(pkcs1Err, pkcs8Err))
		}
		var ok bool
		key, ok = pkcs8Key.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("jwt: PKCS#8 key is not RSA")
		}
	}
	if err := key.Validate(); err != nil {
		return nil, fmt.Errorf("jwt: invalid RSA private key: %w", err)
	}

	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("jwt: failed to marshal public key: %w", err)
	}
	hash := sha256.Sum256(der)
	kid := hex.EncodeToString(hash[:])[:8]

	return &Signer{key: key, kid: kid}, nil
}

// Sign creates an RS256 token and writes this signer's stable KID header.
func (signer *Signer) Sign(claims jwt.Claims) (string, error) {
	if signer.key == nil {
		return "", fmt.Errorf("jwt: signer key is nil")
	}
	if claims == nil || nilValue(claims) {
		return "", fmt.Errorf("jwt: claims are nil")
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = signer.kid
	return token.SignedString(signer.key)
}

// PublicKey returns a detached copy of this signer's RSA public key.
func (signer *Signer) PublicKey() *rsa.PublicKey {
	if signer.key == nil || signer.key.N == nil {
		return nil
	}
	return &rsa.PublicKey{N: new(big.Int).Set(signer.key.N), E: signer.key.E}
}

// KID returns the stable public-key-derived key ID.
func (signer *Signer) KID() string {
	return signer.kid
}

// Verifier selects registered RSA public keys by KID and verifies signatures.
type Verifier struct {
	source KeySource
	parser *jwt.Parser
}

// New validates and snapshots an immutable KID-to-public-key set.
func New(publicKeys map[string]*rsa.PublicKey) (*Verifier, error) {
	if len(publicKeys) == 0 {
		return nil, fmt.Errorf("jwt: public key set is empty")
	}
	cloned := make(map[string]*rsa.PublicKey, len(publicKeys))
	for kid, publicKey := range publicKeys {
		if kid == "" {
			return nil, fmt.Errorf("jwt: public key KID is empty")
		}
		if publicKey == nil || publicKey.N == nil || publicKey.N.Sign() <= 0 || publicKey.E <= 1 {
			return nil, fmt.Errorf("jwt: public key for KID %q is invalid", kid)
		}
		cloned[kid] = &rsa.PublicKey{N: new(big.Int).Set(publicKey.N), E: publicKey.E}
	}
	return NewWithKeySource(func(context.Context) jwt.Keyfunc {
		return func(token *jwt.Token) (any, error) {
			key, ok := cloned[token.Header["kid"].(string)]
			if !ok {
				return nil, fmt.Errorf("jwt: unknown kid: %s", token.Header["kid"])
			}
			return key, nil
		}
	})
}

// KeySource supplies the native JWT key function for each request context.
type KeySource func(context.Context) jwt.Keyfunc

// NewWithKeySource accepts an application-owned trusted key source.
func NewWithKeySource(source KeySource) (*Verifier, error) {
	if source == nil {
		return nil, fmt.Errorf("jwt: key source is nil")
	}
	return &Verifier{
		source: source,
		parser: jwt.NewParser(jwt.WithValidMethods([]string{"RS256"}), jwt.WithStrictDecoding(), jwt.WithoutClaimsValidation()),
	}, nil
}

// VerifySignature verifies one RS256 signature into caller-owned claims.
// Registered and custom claims policy belongs to the concrete token consumer.
func (verifier *Verifier) VerifySignature(ctx context.Context, tokenString string, claims jwt.Claims) (*jwt.Token, error) {
	if verifier.source == nil || verifier.parser == nil {
		return nil, fmt.Errorf("jwt: verifier is invalid")
	}
	if tokenString == "" {
		return nil, fmt.Errorf("jwt: token is empty")
	}
	if claims == nil || nilValue(claims) {
		return nil, fmt.Errorf("jwt: claims are nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return verifier.parser.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (any, error) {
		if kid, ok := token.Header["kid"].(string); !ok || kid == "" {
			return nil, fmt.Errorf("jwt: missing kid in token header")
		}
		keyfunc := verifier.source(ctx)
		if keyfunc == nil {
			return nil, fmt.Errorf("jwt: key function is nil")
		}
		key, err := keyfunc(token)
		if err != nil {
			return nil, err
		}
		if _, ok := key.(*rsa.PublicKey); !ok {
			return nil, fmt.Errorf("jwt: public key is not RSA")
		}
		return key, nil
	})
}

func nilValue(value any) bool {
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	default:
		return false
	}
}
