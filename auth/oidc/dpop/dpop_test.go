package dpop_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/baibeicha/flecta/auth/oidc/dpop"
)

const (
	testURL = "https://api.example.com/resource"

	// RFC 7638, §3.1: эталонный RSA JWK и его thumbprint.
	rfc7638RSAThumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"
	rfc7638RSAN          = "0vx7agoebGcQSuuPiLJXZptN9nndrQmbXEps2aiAFbWhM78LhWx4cbbfAAtVT86zwu1RK7aPFFxuhDR1L6tSoc_BJECPebWKRXjBZCiFV4n3oknjhMstn64tZ_2W-5JsGY4Hc5n9yBXArwl93lqt7_RN5w6Cf0h4QyQ5v-65YGjQR0_FDW2QvzqY368QQMicAtaSqzs8KJZgnYb9c7d0zgdAZHzu6qMQvRL5hajrn1n91CbOpbISD08qNLyrdkt-bFTWhAI4vMQFh6WeZu0fM4lFd2NcRwr3XPksINHaQ-G_xBniIqbw0Ls1jF44-csFCur-kEgU8awapJzKnqDKgw"

	// RFC 7517, Appendix A.2: публичный EC P-256 ключ.
	rfc7517ECX = "MKBCTNIcKUSDii11ySs3526iDZ8AiTo7Tu6KPAqv7D4"
	rfc7517ECY = "4Etl6SRW2YiLUrN5vfvVHuhp7x8PxltmWWlbbM4IFyM"
	// base64url(SHA-256("{\"crv\":\"P-256\",\"kty\":\"EC\",...}")) для ключа выше.
	rfc7517ECThumbprint = "cn-I_WNMClehiVp51i_0VpOENW1upEerA8sEam5hn-s"
)

// testSigner хранит приватный ключ, чтобы подписывать произвольные
// (в том числе заведомо испорченные) proof, и dpop.Key для сравнения
// thumbprint.
type testSigner struct {
	priv *ecdsa.PrivateKey
	key  *dpop.Key
}

func newTestSigner(t *testing.T) *testSigner {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey: %v", err)
	}
	key, err := dpop.KeyFromPEM(pkcs8PEM(t, priv))
	if err != nil {
		t.Fatalf("KeyFromPEM: %v", err)
	}
	return &testSigner{priv: priv, key: key}
}

func pkcs8PEM(t *testing.T, priv *ecdsa.PrivateKey) []byte {
	t.Helper()

	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func (s *testSigner) publicJWK(t *testing.T) map[string]any {
	t.Helper()

	raw, err := s.priv.PublicKey.Bytes()
	if err != nil {
		t.Fatalf("ecdsa.PublicKey.Bytes: %v", err)
	}
	if len(raw) != 65 || raw[0] != 4 {
		t.Fatalf("unexpected public key encoding: %x", raw)
	}
	return map[string]any{
		"kty": "EC",
		"crv": "P-256",
		"x":   b64(raw[1:33]),
		"y":   b64(raw[33:]),
	}
}

func (s *testSigner) header(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{
		"typ": "dpop+jwt",
		"alg": "ES256",
		"jwk": s.publicJWK(t),
	}
}

// signSegments собирает и подписывает JWT из произвольных сегментов.
func (s *testSigner) signSegments(t *testing.T, header, payload []byte) string {
	t.Helper()

	input := b64(header) + "." + b64(payload)
	digest := sha256.Sum256([]byte(input))
	r, sv, err := ecdsa.Sign(rand.Reader, s.priv, digest[:])
	if err != nil {
		t.Fatalf("ecdsa.Sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	sv.FillBytes(sig[32:])
	return input + "." + b64(sig)
}

func (s *testSigner) proof(t *testing.T, header, claims map[string]any) string {
	t.Helper()

	hb, err := json.Marshal(header)
	if err != nil {
		t.Fatalf("json.Marshal(header): %v", err)
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("json.Marshal(claims): %v", err)
	}
	return s.signSegments(t, hb, cb)
}

func b64(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(data)
}

func unb64(t *testing.T, value string) []byte {
	t.Helper()
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		t.Fatalf("base64url decode %q: %v", value, err)
	}
	return data
}

func freshJTI(t *testing.T) string {
	t.Helper()
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	return b64(buf[:])
}

func newClaims(t *testing.T, method, htu string, iat time.Time) map[string]any {
	t.Helper()
	return map[string]any{
		"htm": method,
		"htu": htu,
		"iat": iat.Unix(),
		"jti": freshJTI(t),
	}
}

func athOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return b64(sum[:])
}

func withATH(claims map[string]any, token string) map[string]any {
	claims["ath"] = athOf(token)
	return claims
}

func decodeProof(t *testing.T, proof string) (header, claims map[string]any) {
	t.Helper()

	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof has %d segments, want 3", len(parts))
	}
	if err := json.Unmarshal(unb64(t, parts[0]), &header); err != nil {
		t.Fatalf("decode header: %v", err)
	}
	if err := json.Unmarshal(unb64(t, parts[1]), &claims); err != nil {
		t.Fatalf("decode claims: %v", err)
	}
	return header, claims
}

func requireErrorIs(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want errors.Is(_, %v)", err, target)
	}
}

// expectedThumbprint считает RFC 7638 thumbprint независимо от пакета.
func expectedThumbprint(t *testing.T, jwk map[string]any) string {
	t.Helper()

	x, ok := jwk["x"].(string)
	if !ok {
		t.Fatalf("jwk.x is not a string: %v", jwk)
	}
	y, ok := jwk["y"].(string)
	if !ok {
		t.Fatalf("jwk.y is not a string: %v", jwk)
	}
	canonical := `{"crv":"P-256","kty":"EC","x":"` + x + `","y":"` + y + `"}`
	sum := sha256.Sum256([]byte(canonical))
	return b64(sum[:])
}

func TestKeyFromPEM(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("ecdsa.GenerateKey: %v", err)
	}

	pkcs8Key, err := dpop.KeyFromPEM(pkcs8PEM(t, priv))
	if err != nil {
		t.Fatalf("KeyFromPEM(PKCS8): %v", err)
	}

	sec1DER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey: %v", err)
	}
	sec1Key, err := dpop.KeyFromPEM(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1DER}))
	if err != nil {
		t.Fatalf("KeyFromPEM(SEC1): %v", err)
	}

	if pkcs8Key.Thumbprint() != sec1Key.Thumbprint() {
		t.Fatalf("thumbprints differ: PKCS8=%q SEC1=%q", pkcs8Key.Thumbprint(), sec1Key.Thumbprint())
	}

	t.Run("no PEM block", func(t *testing.T) {
		if _, err := dpop.KeyFromPEM([]byte("not a pem")); err == nil {
			t.Fatal("KeyFromPEM accepted garbage")
		}
	})

	t.Run("RSA key", func(t *testing.T) {
		rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("rsa.GenerateKey: %v", err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(rsaKey)
		if err != nil {
			t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
		}
		_, err = dpop.KeyFromPEM(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
		if err == nil {
			t.Fatal("KeyFromPEM accepted RSA key")
		}
	})

	t.Run("wrong curve", func(t *testing.T) {
		p384, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatalf("ecdsa.GenerateKey(P-384): %v", err)
		}
		_, err = dpop.KeyFromPEM(pkcs8PEM(t, p384))
		if err == nil {
			t.Fatal("KeyFromPEM accepted P-384 key")
		}
	})
}

func TestProofVerifyRoundTrip(t *testing.T) {
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	const token = "access-token-1234567890"
	proof, err := key.Proof(context.Background(), "POST", "https://API.Example.com:443/v1/items?page=2#frag", token)
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}

	header, claims := decodeProof(t, proof)
	if got := header["typ"]; got != "dpop+jwt" {
		t.Errorf("header.typ = %v, want dpop+jwt", got)
	}
	if got := header["alg"]; got != "ES256" {
		t.Errorf("header.alg = %v, want ES256", got)
	}

	jwk, ok := header["jwk"].(map[string]any)
	if !ok {
		t.Fatalf("header.jwk is %T, want object", header["jwk"])
	}
	if len(jwk) != 4 {
		t.Errorf("jwk has %d members (%v), want only kty/crv/x/y", len(jwk), jwk)
	}
	for _, name := range []string{"d", "p", "q", "dp", "dq", "qi"} {
		if _, found := jwk[name]; found {
			t.Errorf("jwk leaks private member %q", name)
		}
	}
	if jwk["kty"] != "EC" || jwk["crv"] != "P-256" {
		t.Errorf("jwk kty/crv = %v/%v, want EC/P-256", jwk["kty"], jwk["crv"])
	}
	for _, name := range []string{"x", "y"} {
		coord, ok := jwk[name].(string)
		if !ok {
			t.Fatalf("jwk.%s is not a string", name)
		}
		if raw := unb64(t, coord); len(raw) != 32 {
			t.Errorf("jwk.%s decodes to %d bytes, want 32", name, len(raw))
		}
	}

	if got := claims["htm"]; got != "POST" {
		t.Errorf("htm = %v, want POST", got)
	}
	if got := claims["htu"]; got != "https://api.example.com/v1/items" {
		t.Errorf("htu = %v, want https://api.example.com/v1/items", got)
	}
	iat, ok := claims["iat"].(float64)
	if !ok {
		t.Fatalf("iat is %T, want number", claims["iat"])
	}
	if drift := time.Since(time.Unix(int64(iat), 0)); drift < -time.Minute || drift > time.Minute {
		t.Errorf("iat drift = %v, want within a minute", drift)
	}
	if jti, _ := claims["jti"].(string); jti == "" {
		t.Error("jti is empty")
	}
	if got := claims["ath"]; got != athOf(token) {
		t.Errorf("ath = %v, want %q", got, athOf(token))
	}

	v := dpop.NewVerifier(dpop.WithAccessToken(token))
	thumb, err := v.Verify("POST", "https://api.example.com/v1/items?page=2", proof)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if thumb != key.Thumbprint() {
		t.Errorf("Verify thumbprint = %q, Key.Thumbprint = %q", thumb, key.Thumbprint())
	}
	if want := expectedThumbprint(t, jwk); thumb != want {
		t.Errorf("thumbprint = %q, independent computation = %q", thumb, want)
	}

	binding := map[string]any{"cnf": map[string]any{"jkt": thumb}}
	if err := v.VerifyAccessTokenBinding(thumb, binding); err != nil {
		t.Errorf("VerifyAccessTokenBinding: %v", err)
	}
}

func TestProofWithoutAccessToken(t *testing.T) {
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	proof, err := key.Proof(context.Background(), "GET", testURL, "")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}

	_, claims := decodeProof(t, proof)
	if _, found := claims["ath"]; found {
		t.Errorf("ath = %v, want absent without access token", claims["ath"])
	}
	if _, err := dpop.NewVerifier().Verify("GET", testURL, proof); err != nil {
		t.Fatalf("Verify: %v", err)
	}
}

func TestProofNormalizesURL(t *testing.T) {
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}

	proof, err := key.Proof(context.Background(), "GET", "HTTPS://API.Example.COM:443/a/b?x=1&y=2#frag", "")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}
	_, claims := decodeProof(t, proof)
	if got := claims["htu"]; got != "https://api.example.com/a/b" {
		t.Errorf("htu = %v, want https://api.example.com/a/b", got)
	}

	// Query и fragment запроса не участвуют в сравнении.
	if _, err := dpop.NewVerifier().Verify("GET", "https://api.example.com/a/b?other=3#top", proof); err != nil {
		t.Fatalf("Verify: %v", err)
	}

	// Нестандартный порт сохраняется.
	proof, err = key.Proof(context.Background(), "GET", "http://localhost:8080/x?q=1", "")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}
	_, claims = decodeProof(t, proof)
	if got := claims["htu"]; got != "http://localhost:8080/x" {
		t.Errorf("htu = %v, want http://localhost:8080/x", got)
	}
	if _, err := dpop.NewVerifier().Verify("GET", "http://localhost:8080/x", proof); err != nil {
		t.Fatalf("Verify: %v", err)
	}

	// IPv6: порт по умолчанию отбрасывается, скобки сохраняются.
	proof, err = key.Proof(context.Background(), "GET", "https://[::1]:443/x", "")
	if err != nil {
		t.Fatalf("Proof: %v", err)
	}
	_, claims = decodeProof(t, proof)
	if got := claims["htu"]; got != "https://[::1]/x" {
		t.Errorf("htu = %v, want https://[::1]/x", got)
	}
	if _, err := dpop.NewVerifier().Verify("GET", "https://[::1]/x", proof); err != nil {
		t.Fatalf("Verify: %v", err)
	}
}

func TestThumbprintKnownVectors(t *testing.T) {
	rsaJWK := map[string]any{
		"kty": "RSA",
		"n":   rfc7638RSAN,
		"e":   "AQAB",
		"alg": "RS256",
		"kid": "2011-04-29",
	}
	got, err := dpop.ThumbprintJWK(rsaJWK)
	if err != nil {
		t.Fatalf("ThumbprintJWK(RSA): %v", err)
	}
	if got != rfc7638RSAThumbprint {
		t.Errorf("RFC 7638 thumbprint = %q, want %q", got, rfc7638RSAThumbprint)
	}

	ecJWK := map[string]any{
		"kty": "EC",
		"crv": "P-256",
		"x":   rfc7517ECX,
		"y":   rfc7517ECY,
		"use": "enc",
		"kid": "1",
	}
	got, err = dpop.ThumbprintJWK(ecJWK)
	if err != nil {
		t.Fatalf("ThumbprintJWK(EC): %v", err)
	}
	if got != rfc7517ECThumbprint {
		t.Errorf("RFC 7517 EC thumbprint = %q, want %q", got, rfc7517ECThumbprint)
	}
}

func TestThumbprintStability(t *testing.T) {
	signer := newTestSigner(t)
	first := signer.key.Thumbprint()
	if first == "" {
		t.Fatal("Thumbprint is empty")
	}
	if again := signer.key.Thumbprint(); again != first {
		t.Errorf("Thumbprint is unstable: %q != %q", again, first)
	}

	// Тот же приватный ключ, заново прочитанный из PEM.
	reparsed, err := dpop.KeyFromPEM(pkcs8PEM(t, signer.priv))
	if err != nil {
		t.Fatalf("KeyFromPEM: %v", err)
	}
	if got := reparsed.Thumbprint(); got != first {
		t.Errorf("reparsed thumbprint = %q, want %q", got, first)
	}

	jwk := signer.publicJWK(t)
	direct, err := dpop.ThumbprintJWK(jwk)
	if err != nil {
		t.Fatalf("ThumbprintJWK: %v", err)
	}
	if direct != first {
		t.Errorf("ThumbprintJWK = %q, Key.Thumbprint = %q", direct, first)
	}

	// Другой порядок полей и лишние публичные поля не меняют thumbprint.
	reorderedJSON := `{"y":"` + jwk["y"].(string) + `","x":"` + jwk["x"].(string) +
		`","kid":"key-1","crv":"P-256","use":"sig","kty":"EC"}`
	var reordered map[string]any
	if err := json.Unmarshal([]byte(reorderedJSON), &reordered); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	shuffled, err := dpop.ThumbprintJWK(reordered)
	if err != nil {
		t.Fatalf("ThumbprintJWK(reordered): %v", err)
	}
	if shuffled != first {
		t.Errorf("thumbprint after field permutation = %q, want %q", shuffled, first)
	}

	// Разные ключи дают разные thumbprint.
	other := newTestSigner(t)
	if other.key.Thumbprint() == first {
		t.Error("different keys produced the same thumbprint")
	}
}

func TestThumbprintJWKErrors(t *testing.T) {
	cases := []struct {
		name string
		jwk  map[string]any
	}{
		{"nil", nil},
		{"missing kty", map[string]any{"x": "x", "y": "y"}},
		{"unsupported kty", map[string]any{"kty": "OKP"}},
		{"EC missing x", map[string]any{"kty": "EC", "crv": "P-256", "y": "y"}},
		{"EC non-string x", map[string]any{"kty": "EC", "crv": "P-256", "x": 1, "y": "y"}},
		{"EC missing crv", map[string]any{"kty": "EC", "x": "x", "y": "y"}},
		{"RSA missing n", map[string]any{"kty": "RSA", "e": "AQAB"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := dpop.ThumbprintJWK(tc.jwk); !errors.Is(err, dpop.ErrJWK) {
				t.Fatalf("error = %v, want ErrJWK", err)
			}
		})
	}
}

func TestVerifyRejectsTampering(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()
	proof := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now))
	parts := strings.Split(proof, ".")

	t.Run("flipped signature", func(t *testing.T) {
		sig := unb64(t, parts[2])
		sig[0] ^= 0xff
		tampered := parts[0] + "." + parts[1] + "." + b64(sig)
		_, err := dpop.NewVerifier().Verify("GET", testURL, tampered)
		requireErrorIs(t, err, dpop.ErrSignature)
	})

	t.Run("truncated signature", func(t *testing.T) {
		sig := unb64(t, parts[2])[:63]
		tampered := parts[0] + "." + parts[1] + "." + b64(sig)
		_, err := dpop.NewVerifier().Verify("GET", testURL, tampered)
		requireErrorIs(t, err, dpop.ErrSignature)
	})

	t.Run("swapped payload", func(t *testing.T) {
		var claims map[string]any
		if err := json.Unmarshal(unb64(t, parts[1]), &claims); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		claims["htu"] = "https://evil.example/resource"
		cb, err := json.Marshal(claims)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		tampered := parts[0] + "." + b64(cb) + "." + parts[2]
		_, err = dpop.NewVerifier().Verify("GET", testURL, tampered)
		requireErrorIs(t, err, dpop.ErrSignature)
	})

	t.Run("swapped jwk", func(t *testing.T) {
		other := newTestSigner(t)
		var header map[string]any
		if err := json.Unmarshal(unb64(t, parts[0]), &header); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		header["jwk"] = other.publicJWK(t)
		hb, err := json.Marshal(header)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		tampered := b64(hb) + "." + parts[1] + "." + parts[2]
		_, err = dpop.NewVerifier().Verify("GET", testURL, tampered)
		requireErrorIs(t, err, dpop.ErrSignature)
	})
}

func TestVerifyHTMMismatch(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()

	proof := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now))
	_, err := dpop.NewVerifier().Verify("POST", testURL, proof)
	requireErrorIs(t, err, dpop.ErrMethod)

	claims := newClaims(t, "GET", testURL, now)
	delete(claims, "htm")
	proof = signer.proof(t, signer.header(t), claims)
	_, err = dpop.NewVerifier().Verify("GET", testURL, proof)
	requireErrorIs(t, err, dpop.ErrMethod)
}

func TestVerifyHTUMismatch(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()

	cases := []struct {
		name       string
		requestURL string
		claimsHTU  string
	}{
		{"different path", "https://api.example.com/resource/other", testURL},
		{"different host", "https://other.example/resource", testURL},
		{"different scheme", "http://api.example.com/resource", testURL},
		{"relative htu", testURL, "/resource"},
		{"invalid request url", "not a url", testURL},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			proof := signer.proof(t, signer.header(t), newClaims(t, "GET", tc.claimsHTU, now))
			_, err := dpop.NewVerifier().Verify("GET", tc.requestURL, proof)
			requireErrorIs(t, err, dpop.ErrURL)
		})
	}

	t.Run("missing htu", func(t *testing.T) {
		claims := newClaims(t, "GET", testURL, now)
		delete(claims, "htu")
		proof := signer.proof(t, signer.header(t), claims)
		_, err := dpop.NewVerifier().Verify("GET", testURL, proof)
		requireErrorIs(t, err, dpop.ErrURL)
	})
}

func TestVerifyIATWindow(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()

	cases := []struct {
		name string
		iat  any
	}{
		{"expired", now.Add(-6 * time.Minute).Unix()},
		{"too far in the future", now.Add(6 * time.Minute).Unix()},
		{"string iat", "not-a-number"},
		{"null iat", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims := newClaims(t, "GET", testURL, now)
			claims["iat"] = tc.iat
			proof := signer.proof(t, signer.header(t), claims)
			_, err := dpop.NewVerifier().Verify("GET", testURL, proof)
			requireErrorIs(t, err, dpop.ErrIssuedAt)
		})
	}

	t.Run("missing iat", func(t *testing.T) {
		claims := newClaims(t, "GET", testURL, now)
		delete(claims, "iat")
		proof := signer.proof(t, signer.header(t), claims)
		_, err := dpop.NewVerifier().Verify("GET", testURL, proof)
		requireErrorIs(t, err, dpop.ErrIssuedAt)
	})

	t.Run("inside window", func(t *testing.T) {
		proof := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now.Add(-4*time.Minute)))
		if _, err := dpop.NewVerifier().Verify("GET", testURL, proof); err != nil {
			t.Fatalf("Verify: %v", err)
		}
	})
}

func TestVerifyReplay(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()
	v := dpop.NewVerifier(dpop.WithClock(func() time.Time { return now }))

	proof := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now))
	if _, err := v.Verify("GET", testURL, proof); err != nil {
		t.Fatalf("first Verify: %v", err)
	}
	_, err := v.Verify("GET", testURL, proof)
	requireErrorIs(t, err, dpop.ErrReplay)

	// Новый jti проходит.
	next := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now))
	if _, err := v.Verify("GET", testURL, next); err != nil {
		t.Fatalf("Verify with fresh jti: %v", err)
	}

	// Неудачная проверка не должна «отравлять» replay-кэш.
	claims := newClaims(t, "GET", testURL, now)
	claims["htu"] = "https://evil.example/resource"
	bad := signer.proof(t, signer.header(t), claims)
	_, err = v.Verify("GET", testURL, bad)
	requireErrorIs(t, err, dpop.ErrURL)

	sameJTI := newClaims(t, "GET", testURL, now)
	sameJTI["jti"] = claims["jti"]
	good := signer.proof(t, signer.header(t), sameJTI)
	if _, err := v.Verify("GET", testURL, good); err != nil {
		t.Fatalf("jti from failed proof is poisoned: %v", err)
	}
}

func TestVerifyReplayCacheExpires(t *testing.T) {
	signer := newTestSigner(t)
	base := time.Now().Truncate(time.Second)
	clock := base
	v := dpop.NewVerifier(
		dpop.WithClock(func() time.Time { return clock }),
		dpop.WithMaxAge(time.Minute),
	)

	claims := newClaims(t, "GET", testURL, base)
	proof := signer.proof(t, signer.header(t), claims)
	if _, err := v.Verify("GET", testURL, proof); err != nil {
		t.Fatalf("first Verify: %v", err)
	}

	// TTL записи — 2*MaxAge. После его истечения jti забывается лениво,
	// и новый proof с тем же jti (но свежим iat) снова проходит.
	clock = base.Add(2*time.Minute + time.Second)
	reused := newClaims(t, "GET", testURL, clock)
	reused["jti"] = claims["jti"]
	reusedProof := signer.proof(t, signer.header(t), reused)
	if _, err := v.Verify("GET", testURL, reusedProof); err != nil {
		t.Fatalf("jti did not expire from replay cache: %v", err)
	}
}

func TestVerifyMissingOrBrokenJTI(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()

	cases := []struct {
		name string
		jti  any
	}{
		{"missing", nil},
		{"empty", ""},
		{"not a string", 42},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			claims := newClaims(t, "GET", testURL, now)
			if tc.jti == nil {
				delete(claims, "jti")
			} else {
				claims["jti"] = tc.jti
			}
			proof := signer.proof(t, signer.header(t), claims)
			_, err := dpop.NewVerifier().Verify("GET", testURL, proof)
			requireErrorIs(t, err, dpop.ErrJTI)
		})
	}
}

func TestVerifyJWKAndHeader(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()

	mutateJWK := func(mutate func(jwk map[string]any)) func(t *testing.T, header map[string]any) {
		return func(t *testing.T, header map[string]any) {
			jwk := signer.publicJWK(t)
			mutate(jwk)
			header["jwk"] = jwk
		}
	}

	cases := []struct {
		name   string
		mutate func(t *testing.T, header map[string]any)
		want   error
	}{
		{
			name: "missing jwk",
			mutate: func(t *testing.T, header map[string]any) {
				delete(header, "jwk")
			},
			want: dpop.ErrJWK,
		},
		{
			name: "null jwk",
			mutate: func(t *testing.T, header map[string]any) {
				header["jwk"] = nil
			},
			want: dpop.ErrJWK,
		},
		{
			name: "jwk is not an object",
			mutate: func(t *testing.T, header map[string]any) {
				header["jwk"] = "jwk"
			},
			want: dpop.ErrJWK,
		},
		{
			name: "private member d",
			mutate: mutateJWK(func(jwk map[string]any) {
				jwk["d"] = "c2VjcmV0"
			}),
			want: dpop.ErrJWK,
		},
		{
			name: "wrong kty",
			mutate: mutateJWK(func(jwk map[string]any) {
				jwk["kty"] = "RSA"
			}),
			want: dpop.ErrJWK,
		},
		{
			name: "wrong crv",
			mutate: mutateJWK(func(jwk map[string]any) {
				jwk["crv"] = "P-384"
			}),
			want: dpop.ErrJWK,
		},
		{
			name: "x is not base64url",
			mutate: mutateJWK(func(jwk map[string]any) {
				jwk["x"] = "!!!"
			}),
			want: dpop.ErrJWK,
		},
		{
			name: "x has wrong length",
			mutate: mutateJWK(func(jwk map[string]any) {
				jwk["x"] = b64(make([]byte, 31))
			}),
			want: dpop.ErrJWK,
		},
		{
			name: "point is not on the curve",
			mutate: mutateJWK(func(jwk map[string]any) {
				bad := make([]byte, 32)
				bad[31] = 1
				jwk["x"] = b64(bad)
				jwk["y"] = b64(bad)
			}),
			want: dpop.ErrJWK,
		},
		{
			name: "missing y",
			mutate: mutateJWK(func(jwk map[string]any) {
				delete(jwk, "y")
			}),
			want: dpop.ErrJWK,
		},
		{
			name: "alg none",
			mutate: func(t *testing.T, header map[string]any) {
				header["alg"] = "none"
			},
			want: dpop.ErrAlgorithm,
		},
		{
			name: "alg HS256",
			mutate: func(t *testing.T, header map[string]any) {
				header["alg"] = "HS256"
			},
			want: dpop.ErrAlgorithm,
		},
		{
			name: "missing alg",
			mutate: func(t *testing.T, header map[string]any) {
				delete(header, "alg")
			},
			want: dpop.ErrAlgorithm,
		},
		{
			name: "wrong typ",
			mutate: func(t *testing.T, header map[string]any) {
				header["typ"] = "JWT"
			},
			want: dpop.ErrProofType,
		},
		{
			name: "missing typ",
			mutate: func(t *testing.T, header map[string]any) {
				delete(header, "typ")
			},
			want: dpop.ErrProofType,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			header := signer.header(t)
			tc.mutate(t, header)
			proof := signer.proof(t, header, newClaims(t, "GET", testURL, now))
			_, err := dpop.NewVerifier().Verify("GET", testURL, proof)
			requireErrorIs(t, err, tc.want)
		})
	}
}

func TestVerifyMalformedProof(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()

	cases := []struct {
		name  string
		proof string
	}{
		{"empty", ""},
		{"one segment", "abc"},
		{"two segments", "abc.def"},
		{"four segments", "a.b.c.d"},
		{"empty payload", "abc..def"},
		{"header is not base64url", "!!!.e30.c2ln"},
		{"header is not JSON", signer.signSegments(t, []byte("not-json"), mustJSON(t, newClaims(t, "GET", testURL, now)))},
		{"payload is not JSON", signer.signSegments(t, mustJSON(t, signer.header(t)), []byte("not-json"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dpop.NewVerifier().Verify("GET", testURL, tc.proof)
			requireErrorIs(t, err, dpop.ErrMalformed)
		})
	}
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return data
}

func TestVerifyATH(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()
	const token = "token-a"

	good := signer.proof(t, signer.header(t), withATH(newClaims(t, "GET", testURL, now), token))
	if _, err := dpop.NewVerifier(dpop.WithAccessToken(token)).Verify("GET", testURL, good); err != nil {
		t.Fatalf("Verify with matching ath: %v", err)
	}

	wrong := signer.proof(t, signer.header(t), withATH(newClaims(t, "GET", testURL, now), "token-b"))
	_, err := dpop.NewVerifier(dpop.WithAccessToken(token)).Verify("GET", testURL, wrong)
	requireErrorIs(t, err, dpop.ErrAth)

	missing := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now))
	_, err = dpop.NewVerifier(dpop.WithAccessToken(token)).Verify("GET", testURL, missing)
	requireErrorIs(t, err, dpop.ErrAth)

	// Без WithAccessToken ath не сверяется с токеном.
	if _, err := dpop.NewVerifier().Verify("GET", testURL, good); err != nil {
		t.Fatalf("Verify without access token option: %v", err)
	}
}

// TestVerifyWithTokenRequiresToken проверяет D-03: пустой access token в
// серверном пути — ошибка, а не молчаливое отключение привязки proof к токену.
func TestVerifyWithTokenRequiresToken(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()
	const token = "token-a"

	withoutATH := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now))
	v := dpop.NewVerifier()

	if _, err := v.VerifyWithToken("GET", testURL, withoutATH, ""); !errors.Is(err, dpop.ErrTokenRequired) {
		t.Fatalf("VerifyWithToken with empty token: %v, want ErrTokenRequired", err)
	}
	if _, err := v.VerifyWithTokenContext(context.Background(), "GET", testURL, withoutATH, ""); !errors.Is(err, dpop.ErrTokenRequired) {
		t.Fatalf("VerifyWithTokenContext with empty token: %v, want ErrTokenRequired", err)
	}

	// Непустой токен включает проверку ath: proof без ath отклоняется.
	if _, err := v.VerifyWithToken("GET", testURL, withoutATH, token); !errors.Is(err, dpop.ErrAth) {
		t.Fatalf("VerifyWithToken without ath: %v, want ErrAth", err)
	}
}

// TestVerifyBinding проверяет D-03: явный метод без ath для случаев, где
// привязка к токену не нужна (token endpoint, device flow).
func TestVerifyBinding(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()
	const token = "token-a"

	// Proof без ath принимается.
	withoutATH := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now))
	if _, err := dpop.NewVerifier().VerifyBinding("GET", testURL, withoutATH); err != nil {
		t.Fatalf("VerifyBinding without ath: %v", err)
	}

	// Proof с ath тоже принимается: ath не проверяется и не требуется.
	withATHProof := signer.proof(t, signer.header(t), withATH(newClaims(t, "GET", testURL, now), token))
	if _, err := dpop.NewVerifier().VerifyBindingContext(context.Background(), "GET", testURL, withATHProof); err != nil {
		t.Fatalf("VerifyBinding with ath: %v", err)
	}

	// Остальные проверки proof остаются в силе.
	_, err := dpop.NewVerifier().VerifyBinding("POST", testURL, withoutATH)
	requireErrorIs(t, err, dpop.ErrMethod)
}

func TestVerifyAccessTokenBinding(t *testing.T) {
	v := dpop.NewVerifier()
	const jkt = "thumbprint-of-the-key"

	ok := map[string]any{"sub": "user", "cnf": map[string]any{"jkt": jkt}}
	if err := v.VerifyAccessTokenBinding(jkt, ok); err != nil {
		t.Fatalf("VerifyAccessTokenBinding: %v", err)
	}

	cases := []struct {
		name   string
		jkt    string
		claims map[string]any
	}{
		{"nil claims", jkt, nil},
		{"no cnf", jkt, map[string]any{"sub": "user"}},
		{"cnf is null", jkt, map[string]any{"cnf": nil}},
		{"cnf is not an object", jkt, map[string]any{"cnf": "jkt"}},
		{"no jkt", jkt, map[string]any{"cnf": map[string]any{}}},
		{"jkt is not a string", jkt, map[string]any{"cnf": map[string]any{"jkt": 42}}},
		{"empty jkt in claim", jkt, map[string]any{"cnf": map[string]any{"jkt": ""}}},
		{"other jkt", jkt, map[string]any{"cnf": map[string]any{"jkt": "other"}}},
		{"empty jkt argument", "", map[string]any{"cnf": map[string]any{"jkt": jkt}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := v.VerifyAccessTokenBinding(tc.jkt, tc.claims)
			requireErrorIs(t, err, dpop.ErrTokenBinding)
		})
	}
}

func TestVerifierDeterministicClockAndMaxAge(t *testing.T) {
	signer := newTestSigner(t)
	base := time.Now().Truncate(time.Second)
	clock := base
	v := dpop.NewVerifier(
		dpop.WithClock(func() time.Time { return clock }),
		dpop.WithMaxAge(2*time.Minute),
	)

	// iat в окне.
	proof := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, base.Add(-time.Minute)))
	if _, err := v.Verify("GET", testURL, proof); err != nil {
		t.Fatalf("Verify inside window: %v", err)
	}

	// Часы ушли на минуту вперёд: iat=base всё ещё в окне (60s <= 120s).
	clock = base.Add(time.Minute)
	proof = signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, base))
	if _, err := v.Verify("GET", testURL, proof); err != nil {
		t.Fatalf("Verify with clock +1m: %v", err)
	}

	// Часы +3m: iat=base уже вне окна.
	clock = base.Add(3 * time.Minute)
	proof = signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, base))
	_, err := v.Verify("GET", testURL, proof)
	requireErrorIs(t, err, dpop.ErrIssuedAt)

	// iat из будущего вне окна.
	clock = base
	proof = signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, base.Add(3*time.Minute)))
	_, err = v.Verify("GET", testURL, proof)
	requireErrorIs(t, err, dpop.ErrIssuedAt)

	// По умолчанию окно 5m.
	def := dpop.NewVerifier(dpop.WithClock(func() time.Time { return base }))
	proof = signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, base.Add(-4*time.Minute)))
	if _, err := def.Verify("GET", testURL, proof); err != nil {
		t.Fatalf("Verify inside default window: %v", err)
	}
	proof = signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, base.Add(-6*time.Minute)))
	_, err = def.Verify("GET", testURL, proof)
	requireErrorIs(t, err, dpop.ErrIssuedAt)

	// Replay при замороженных часах.
	clock = base
	proof = signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, base))
	if _, err := v.Verify("GET", testURL, proof); err != nil {
		t.Fatalf("Verify before replay: %v", err)
	}
	_, err = v.Verify("GET", testURL, proof)
	requireErrorIs(t, err, dpop.ErrReplay)
}

func TestVerifierZeroValue(t *testing.T) {
	signer := newTestSigner(t)
	proof := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, time.Now()))

	var v dpop.Verifier
	if _, err := v.Verify("GET", testURL, proof); err != nil {
		t.Fatalf("zero Verifier.Verify: %v", err)
	}
}

func TestProofContextCanceled(t *testing.T) {
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := key.Proof(ctx, "GET", testURL, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("Proof error = %v, want context.Canceled", err)
	}
}

func TestProofRejectsBadURL(t *testing.T) {
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	if _, err := key.Proof(context.Background(), "GET", "/relative/path", ""); err == nil {
		t.Fatal("Proof accepted a relative URL")
	}
	if _, err := key.Proof(context.Background(), "", testURL, ""); err == nil {
		t.Fatal("Proof accepted an empty method")
	}
}

func TestVerifyConcurrent(t *testing.T) {
	signer := newTestSigner(t)
	const n = 24
	now := time.Now().Truncate(time.Second)
	v := dpop.NewVerifier(dpop.WithClock(func() time.Time { return now }))

	proofs := make([]string, n)
	for i := range proofs {
		proofs[i] = signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now))
	}

	var wg sync.WaitGroup
	failures := make(chan error, 2*n)
	for _, proof := range proofs {
		wg.Add(1)
		go func(proof string) {
			defer wg.Done()
			if _, err := v.Verify("GET", testURL, proof); err != nil {
				failures <- err
			}
		}(proof)
	}
	wg.Wait()

	// Один и тот же proof одновременно: успешен ровно один, остальные replay.
	single := signer.proof(t, signer.header(t), newClaims(t, "GET", testURL, now))
	var success atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := v.Verify("GET", testURL, single)
			switch {
			case err == nil:
				success.Add(1)
			case errors.Is(err, dpop.ErrReplay):
			default:
				failures <- err
			}
		}()
	}
	wg.Wait()
	close(failures)

	for err := range failures {
		t.Errorf("Verify: %v", err)
	}
	if got := success.Load(); got != 1 {
		t.Errorf("parallel replay successes = %d, want 1", got)
	}
}

// ReplayStore tests

type fakeReplayStore struct {
	mu   sync.Mutex
	seen map[string]bool
	err  error
}

func (f *fakeReplayStore) Seen(_ context.Context, jti string, _ time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return false, f.err
	}
	if f.seen[jti] {
		return true, nil
	}
	f.seen[jti] = true
	return false, nil
}

func TestVerifierReplayStore(t *testing.T) {
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeReplayStore{seen: map[string]bool{}}
	v := dpop.NewVerifier(dpop.WithReplayStore(store))

	proof, err := key.Proof(context.Background(), "GET", "https://api.example/users", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.VerifyContext(context.Background(), "GET", "https://api.example/users", proof); err != nil {
		t.Fatalf("first verify: %v", err)
	}
	if _, err := v.VerifyContext(context.Background(), "GET", "https://api.example/users", proof); !errors.Is(err, dpop.ErrReplay) {
		t.Fatalf("second verify: %v", err)
	}
}

func TestVerifierReplayStoreError(t *testing.T) {
	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	store := &fakeReplayStore{seen: map[string]bool{}, err: errors.New("redis down")}
	v := dpop.NewVerifier(dpop.WithReplayStore(store))

	proof, err := key.Proof(context.Background(), "GET", "https://api.example/users", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.VerifyContext(context.Background(), "GET", "https://api.example/users", proof); err == nil {
		t.Fatal("replay store error must be returned")
	}
}

func TestUseReplayStore(t *testing.T) {
	store := &fakeReplayStore{seen: map[string]bool{}}
	dpop.UseReplayStore(store)
	t.Cleanup(func() { dpop.UseReplayStore(nil) })

	key, err := dpop.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	v := dpop.NewVerifier()
	proof, err := key.Proof(context.Background(), "GET", "https://api.example/global", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.VerifyContext(context.Background(), "GET", "https://api.example/global", proof); err != nil {
		t.Fatalf("first verify: %v", err)
	}
	if _, err := v.VerifyContext(context.Background(), "GET", "https://api.example/global", proof); !errors.Is(err, dpop.ErrReplay) {
		t.Fatalf("global replay store must be used: %v", err)
	}
}

func TestJTILengthLimit(t *testing.T) {
	signer := newTestSigner(t)
	now := time.Now()
	long := newClaims(t, "GET", testURL, now)
	long["jti"] = strings.Repeat("a", 129)
	if _, err := dpop.NewVerifier().Verify("GET", testURL, signer.proof(t, signer.header(t), long)); !errors.Is(err, dpop.ErrJTI) {
		t.Fatalf("129-byte jti: %v, want ErrJTI", err)
	}
	ok := newClaims(t, "GET", testURL, now)
	ok["jti"] = strings.Repeat("a", 128)
	if _, err := dpop.NewVerifier().Verify("GET", testURL, signer.proof(t, signer.header(t), ok)); err != nil {
		t.Fatalf("128-byte jti must be accepted: %v", err)
	}
}

func TestReplayStoreConfigured(t *testing.T) {
	dpop.UseReplayStore(nil)
	if dpop.ReplayStoreConfigured() {
		t.Fatal("ReplayStoreConfigured must be false after reset")
	}
	dpop.UseReplayStore(&fakeReplayStore{seen: map[string]bool{}})
	t.Cleanup(func() { dpop.UseReplayStore(nil) })
	if !dpop.ReplayStoreConfigured() {
		t.Fatal("ReplayStoreConfigured must be true after UseReplayStore")
	}
}
