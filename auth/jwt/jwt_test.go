package jwt_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/baibeicha/flecta/auth/jwt"
)

// hsSecret — HS256-секрет длиной не меньше jwt.MinHMACSecretBytes.
const hsSecret = "0123456789abcdef0123456789abcdef"

func rsaPEM(t *testing.T) (priv, pub []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})
}

func ecPEM(t *testing.T, curve elliptic.Curve) (priv, pub []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER})
}

func TestHS256RoundTrip(t *testing.T) {
	s, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: []byte(hsSecret)})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	in := jwt.Claims{
		Subject:   "u1",
		Issuer:    "app",
		Audience:  []string{"api"},
		ExpiresAt: now.Add(time.Hour),
		IssuedAt:  now,
		Roles:     []string{"admin"},
		Scopes:    []string{"users:read"},
		Extra:     map[string]any{"tenant": "acme"},
	}
	token, err := s.Sign(in)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(token, ".") != 2 {
		t.Fatalf("token: %s", token)
	}

	out, err := s.Verify(token)
	if err != nil {
		t.Fatal(err)
	}
	if out.Subject != "u1" || out.Issuer != "app" || len(out.Roles) != 1 || out.Roles[0] != "admin" {
		t.Fatalf("claims: %+v", out)
	}
	if out.Extra["tenant"] != "acme" {
		t.Fatalf("extra: %+v", out.Extra)
	}
	if err := out.Validate(now, "app", 0); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestHS384And512(t *testing.T) {
	for _, alg := range []jwt.Algorithm{jwt.HS384, jwt.HS512} {
		s, err := jwt.NewSigner(jwt.Key{Algorithm: alg, Secret: []byte(hsSecret)})
		if err != nil {
			t.Fatalf("%s: %v", alg, err)
		}
		token, err := s.Sign(jwt.Claims{Subject: "x"})
		if err != nil {
			t.Fatalf("%s sign: %v", alg, err)
		}
		if _, err := s.Verify(token); err != nil {
			t.Fatalf("%s verify: %v", alg, err)
		}
	}
}

func TestBadSignature(t *testing.T) {
	s1, _ := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: []byte(hsSecret + "1")})
	s2, _ := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: []byte(hsSecret + "2")})

	token, err := s1.Sign(jwt.Claims{Subject: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Verify(token); !errors.Is(err, jwt.ErrBadSignature) {
		t.Fatalf("want ErrBadSignature, got %v", err)
	}

	tampered := token[:len(token)-2] + "AA"
	if _, err := s1.Verify(tampered); err == nil {
		t.Fatal("tampered token accepted")
	}
}

func TestExpired(t *testing.T) {
	s, _ := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: []byte(hsSecret)})
	past := time.Now().Add(-time.Hour)
	token, err := s.Sign(jwt.Claims{Subject: "u", Issuer: "app", ExpiresAt: past})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Verify(token)
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Validate(time.Now(), "app", 0); !errors.Is(err, jwt.ErrExpired) {
		t.Fatalf("want ErrExpired, got %v", err)
	}
}

func TestIssuerMismatch(t *testing.T) {
	s, _ := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: []byte(hsSecret)})
	token, _ := s.Sign(jwt.Claims{Subject: "u", Issuer: "other"})
	out, err := s.Verify(token)
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Validate(time.Now(), "app", 0); !errors.Is(err, jwt.ErrIssuer) {
		t.Fatalf("want ErrIssuer, got %v", err)
	}
}

func TestRS256RoundTrip(t *testing.T) {
	priv, pub := rsaPEM(t)
	s, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.RS256, PrivatePEM: priv, PublicPEM: pub, KeyID: "k1"})
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.Sign(jwt.Claims{Subject: "u", Roles: []string{"admin"}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Verify(token)
	if err != nil {
		t.Fatal(err)
	}
	if out.Subject != "u" {
		t.Fatalf("claims: %+v", out)
	}
}

func TestRS256PublicOnlyVerify(t *testing.T) {
	priv, pub := rsaPEM(t)
	signer, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.RS256, PrivatePEM: priv})
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.RS256, PublicPEM: pub, PrivatePEM: priv})
	if err != nil {
		t.Fatal(err)
	}
	token, err := signer.Sign(jwt.Claims{Subject: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(token); err != nil {
		t.Fatal(err)
	}
}

func TestES256RoundTrip(t *testing.T) {
	priv, pub := ecPEM(t, elliptic.P256())
	s, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.ES256, PrivatePEM: priv, PublicPEM: pub})
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.Sign(jwt.Claims{Subject: "u", Scopes: []string{"read"}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.Verify(token)
	if err != nil {
		t.Fatal(err)
	}
	if out.Subject != "u" || len(out.Scopes) != 1 {
		t.Fatalf("claims: %+v", out)
	}
}

func TestES384RoundTrip(t *testing.T) {
	priv, pub := ecPEM(t, elliptic.P384())
	s, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.ES384, PrivatePEM: priv, PublicPEM: pub})
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.Sign(jwt.Claims{Subject: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(token); err != nil {
		t.Fatal(err)
	}
}

func TestAlgorithmConfusion(t *testing.T) {
	hs, _ := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: []byte(hsSecret)})
	token, _ := hs.Sign(jwt.Claims{Subject: "u"})

	priv, pub := rsaPEM(t)
	rs, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.RS256, PrivatePEM: priv, PublicPEM: pub})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Verify(token); !errors.Is(err, jwt.ErrAlgorithm) {
		t.Fatalf("want ErrAlgorithm, got %v", err)
	}
}

func TestMalformed(t *testing.T) {
	s, _ := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256, Secret: []byte(hsSecret)})
	for _, token := range []string{"", "a.b", "a.b.c.d", "!!.??.$$"} {
		if _, err := s.Verify(token); err == nil {
			t.Fatalf("malformed token accepted: %q", token)
		}
	}
}

func TestUnsupportedAlgorithm(t *testing.T) {
	if _, err := jwt.NewSigner(jwt.Key{Algorithm: "none"}); err == nil {
		t.Fatal("alg none must be rejected")
	}
	if _, err := jwt.NewSigner(jwt.Key{Algorithm: jwt.HS256}); err == nil {
		t.Fatal("empty secret must be rejected")
	}
}
