// Package jwt — минимальная реализация JWT (HS256/384/512, RS256/384/512,
// ES256/384) на стандартной библиотеке.
package jwt

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"math/big"
	"strings"
	"time"

	jsonv2 "encoding/json/v2"
)

// Algorithm — алгоритм подписи.
type Algorithm string

// Поддерживаемые алгоритмы.
const (
	HS256 Algorithm = "HS256"
	HS384 Algorithm = "HS384"
	HS512 Algorithm = "HS512"
	RS256 Algorithm = "RS256"
	RS384 Algorithm = "RS384"
	RS512 Algorithm = "RS512"
	ES256 Algorithm = "ES256"
	ES384 Algorithm = "ES384"
)

// MinHMACSecretBytes — минимальная длина секрета для HS256/HS384/HS512.
// Короткий секрет легко перебрать офлайн, поэтому более короткие значения
// отклоняются конструктором NewSigner/NewSignerKeys.
const MinHMACSecretBytes = 32

// Ошибки проверки токена.
var (
	ErrMalformed    = errors.New("jwt: malformed token")
	ErrAlgorithm    = errors.New("jwt: unexpected algorithm")
	ErrBadSignature = errors.New("jwt: bad signature")
	ErrExpired      = errors.New("jwt: token expired")
	ErrNotYetValid  = errors.New("jwt: token is not valid yet")
	ErrIssuer       = errors.New("jwt: unexpected issuer")
	// ErrMissingIssuer — в токене нет обязательного claim iss.
	ErrMissingIssuer = errors.New("jwt: missing iss claim")
	// ErrMissingExpiry — в токене нет обязательного claim exp.
	ErrMissingExpiry = errors.New("jwt: missing exp claim")
	// ErrAudience — claim aud не содержит ожидаемого значения.
	ErrAudience = errors.New("jwt: unexpected audience")
	// ErrUnknownKeyID — заголовок токена ссылается на неизвестный kid.
	ErrUnknownKeyID = errors.New("jwt: unknown kid")
)

// Claims — полезная нагрузка токена.
type Claims struct {
	Subject   string
	Issuer    string
	Audience  []string
	ExpiresAt time.Time
	NotBefore time.Time
	IssuedAt  time.Time
	// AuthTime — момент начала цепочки сессий (claim auth_time, OIDC).
	// Заполняется при логине и сохраняется при refresh, чтобы абсолютный
	// срок жизни (auth.Section.AbsoluteTTL) не сбрасывался ротацией.
	AuthTime time.Time
	ID       string
	Roles    []string
	Scopes   []string
	Extra    map[string]any
}

// Key — материал ключа.
type Key struct {
	Algorithm  Algorithm
	Secret     []byte
	PrivatePEM []byte
	PublicPEM  []byte
	KeyID      string
}

// Signer подписывает и проверяет токены. Signer может содержать набор
// ключей (ротация, A-08/R-03): первый ключ используется для подписи, все
// ключи — для проверки, выбор идёт по claim kid из заголовка токена.
type Signer struct {
	keys    []*signerKey
	byKid   map[string]*signerKey
	primary *signerKey
}

// signerKey — разобранный материал одного ключа набора.
type signerKey struct {
	alg Algorithm
	kid string

	secret []byte
	rsaKey *rsa.PrivateKey
	rsaPub *rsa.PublicKey
	ecKey  *ecdsa.PrivateKey
	ecPub  *ecdsa.PublicKey
}

// NewSigner создаёт подписант по одному ключу.
func NewSigner(k Key) (*Signer, error) { return NewSignerKeys(k) }

// NewSignerKeys создаёт подписант по набору ключей. Первый ключ подписывает
// новые токены (его kid попадает в заголовок), остальные используются только
// для проверки — это позволяет перекрыть старый и новый ключ на время
// ротации. kid должен быть уникальным внутри набора.
//
// Для HS* секрет каждого ключа обязан быть не короче MinHMACSecretBytes.
func NewSignerKeys(keys ...Key) (*Signer, error) {
	if len(keys) == 0 {
		return nil, errors.New("jwt: no keys")
	}
	s := &Signer{
		keys:  make([]*signerKey, 0, len(keys)),
		byKid: make(map[string]*signerKey, len(keys)),
	}
	for i, k := range keys {
		key, err := newSignerKey(k)
		if err != nil {
			return nil, fmt.Errorf("jwt: key %d: %w", i, err)
		}
		if key.kid != "" {
			if _, dup := s.byKid[key.kid]; dup {
				return nil, fmt.Errorf("jwt: duplicate kid %q in key set", key.kid)
			}
			s.byKid[key.kid] = key
		}
		s.keys = append(s.keys, key)
	}
	s.primary = s.keys[0]
	return s, nil
}

// newSignerKey разбирает материал одного ключа.
func newSignerKey(k Key) (*signerKey, error) {
	s := &signerKey{alg: k.Algorithm, kid: k.KeyID}

	switch k.Algorithm {
	case HS256, HS384, HS512:
		if len(k.Secret) < MinHMACSecretBytes {
			// Короткий HMAC-секрет подбирается офлайн по одному известному
			// токену; требуем полноценный случайный ключ (A-07).
			return nil, fmt.Errorf("jwt: %s secret must be at least %d bytes, got %d (generate one with `openssl rand -base64 48`)",
				k.Algorithm, MinHMACSecretBytes, len(k.Secret))
		}
		s.secret = append([]byte(nil), k.Secret...)

	case RS256, RS384, RS512:
		priv, err := parseRSAPrivate(k.PrivatePEM)
		if err != nil {
			return nil, err
		}
		s.rsaKey = priv
		pub := &priv.PublicKey
		if len(k.PublicPEM) > 0 {
			p, err := parseRSAPublic(k.PublicPEM)
			if err != nil {
				return nil, err
			}
			pub = p
		}
		s.rsaPub = pub

	case ES256, ES384:
		priv, err := parseECPrivate(k.PrivatePEM)
		if err != nil {
			return nil, err
		}
		want := curveFor(k.Algorithm)
		if priv.Curve != want {
			return nil, fmt.Errorf("jwt: key curve %s does not match %s", priv.Curve.Params().Name, k.Algorithm)
		}
		s.ecKey = priv
		pub := &priv.PublicKey
		if len(k.PublicPEM) > 0 {
			p, err := parseECPublic(k.PublicPEM)
			if err != nil {
				return nil, err
			}
			pub = p
		}
		s.ecPub = pub

	default:
		return nil, fmt.Errorf("jwt: unsupported algorithm %q", k.Algorithm)
	}
	return s, nil
}

// Algorithm возвращает алгоритм ключа подписи.
func (s *Signer) Algorithm() Algorithm {
	if s == nil || s.primary == nil {
		return ""
	}
	return s.primary.alg
}

// Sign подписывает claims ключом подписи (первым в наборе).
func (s *Signer) Sign(c Claims) (string, error) {
	if s == nil || s.primary == nil {
		return "", errors.New("jwt: signer has no key")
	}
	header := map[string]any{"alg": string(s.primary.alg), "typ": "JWT"}
	if s.primary.kid != "" {
		header["kid"] = s.primary.kid
	}
	hb, err := jsonv2.Marshal(header)
	if err != nil {
		return "", err
	}
	cb, err := jsonv2.Marshal(claimsToMap(c))
	if err != nil {
		return "", err
	}

	signing := b64(hb) + "." + b64(cb)
	sig, err := s.primary.sign([]byte(signing))
	if err != nil {
		return "", err
	}
	return signing + "." + b64(sig), nil
}

// Verify проверяет подпись и разбирает claims. Ключ выбирается по kid из
// заголовка: неизвестный kid — ошибка; при отсутствии kid перебираются все
// ключи набора. Валидность по времени проверяется отдельно через
// Claims.Validate.
func (s *Signer) Verify(token string) (*Claims, error) {
	if s == nil || len(s.keys) == 0 {
		return nil, errors.New("jwt: signer has no key")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, ErrMalformed
	}
	hb, err := rawB64(parts[0])
	if err != nil {
		return nil, ErrMalformed
	}
	cb, err := rawB64(parts[1])
	if err != nil {
		return nil, ErrMalformed
	}
	sig, err := rawB64(parts[2])
	if err != nil {
		return nil, ErrMalformed
	}

	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := jsonv2.Unmarshal(hb, &header); err != nil {
		return nil, ErrMalformed
	}

	candidates := s.keys
	if header.Kid != "" {
		key, ok := s.byKid[header.Kid]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownKeyID, header.Kid)
		}
		candidates = []*signerKey{key}
	}

	alg := Algorithm(header.Alg)
	signed := []byte(parts[0] + "." + parts[1])
	algMatched := false
	var lastErr error
	for _, key := range candidates {
		if key.alg != alg {
			continue
		}
		algMatched = true
		if err := key.verify(signed, sig); err != nil {
			lastErr = err
			continue
		}
		var raw map[string]any
		if err := jsonv2.Unmarshal(cb, &raw); err != nil {
			return nil, ErrMalformed
		}
		return claimsFromMap(raw), nil
	}
	if !algMatched {
		return nil, fmt.Errorf("%w: token=%q signer=%q", ErrAlgorithm, header.Alg, s.primary.alg)
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ErrBadSignature
}

// Validate проверяет обязательные claims (iss и exp) и сроки. issuer —
// ожидаемый издатель (пустая строка означает «любой, но присутствующий»),
// audience — допустимые значения aud: при непустом списке токен обязан
// содержать хотя бы одно из них.
func (c *Claims) Validate(now time.Time, issuer string, leeway time.Duration, audience ...string) error {
	if c.Issuer == "" {
		return ErrMissingIssuer
	}
	if issuer != "" && c.Issuer != issuer {
		return fmt.Errorf("%w: got %q want %q", ErrIssuer, c.Issuer, issuer)
	}
	if !c.hasAnyAudience(audience) {
		return fmt.Errorf("%w: got %q want %q", ErrAudience, c.Audience, audience)
	}
	if c.ExpiresAt.IsZero() {
		return ErrMissingExpiry
	}
	if now.After(c.ExpiresAt.Add(leeway)) {
		return ErrExpired
	}
	if !c.NotBefore.IsZero() && now.Add(leeway).Before(c.NotBefore) {
		return ErrNotYetValid
	}
	return nil
}

// hasAnyAudience сообщает, содержит ли aud хотя бы одно из ожидаемых
// значений. Пустой (или целиком пустой) список ожиданий проверку отключает.
func (c *Claims) hasAnyAudience(want []string) bool {
	expected := 0
	for _, w := range want {
		if w == "" {
			continue
		}
		expected++
		for _, got := range c.Audience {
			if got == w {
				return true
			}
		}
	}
	return expected == 0
}

func (s *signerKey) hash() (crypto.Hash, func() hash.Hash, error) {
	switch s.alg {
	case HS256, RS256, ES256:
		return crypto.SHA256, sha256.New, nil
	case HS384, RS384, ES384:
		return crypto.SHA384, sha512.New384, nil
	case HS512, RS512:
		return crypto.SHA512, sha512.New, nil
	}
	return 0, nil, fmt.Errorf("jwt: unsupported algorithm %q", s.alg)
}

func (s *signerKey) sign(data []byte) ([]byte, error) {
	h, newHash, err := s.hash()
	if err != nil {
		return nil, err
	}
	hasher := newHash()
	hasher.Write(data)
	digest := hasher.Sum(nil)

	switch {
	case len(s.secret) > 0:
		mac := hmac.New(newHash, s.secret)
		mac.Write(data)
		return mac.Sum(nil), nil
	case s.rsaKey != nil:
		return rsa.SignPKCS1v15(rand.Reader, s.rsaKey, h, digest)
	case s.ecKey != nil:
		r, sv, err := ecdsa.Sign(rand.Reader, s.ecKey, digest)
		if err != nil {
			return nil, err
		}
		size := curveSize(s.ecKey.Curve)
		out := make([]byte, 2*size)
		r.FillBytes(out[:size])
		sv.FillBytes(out[size:])
		return out, nil
	}
	return nil, errors.New("jwt: signer has no key")
}

func (s *signerKey) verify(data, sig []byte) error {
	_, newHash, err := s.hash()
	if err != nil {
		return err
	}
	hasher := newHash()
	hasher.Write(data)
	digest := hasher.Sum(nil)

	switch {
	case len(s.secret) > 0:
		mac := hmac.New(newHash, s.secret)
		mac.Write(data)
		if !hmac.Equal(mac.Sum(nil), sig) {
			return ErrBadSignature
		}
		return nil
	case s.rsaPub != nil:
		h, _, err := s.hash()
		if err != nil {
			return err
		}
		if err := rsa.VerifyPKCS1v15(s.rsaPub, h, digest, sig); err != nil {
			return ErrBadSignature
		}
		return nil
	case s.ecPub != nil:
		size := curveSize(s.ecPub.Curve)
		if len(sig) != 2*size {
			return ErrBadSignature
		}
		r := new(big.Int).SetBytes(sig[:size])
		v := new(big.Int).SetBytes(sig[size:])
		if !ecdsa.Verify(s.ecPub, digest, r, v) {
			return ErrBadSignature
		}
		return nil
	}
	return errors.New("jwt: signer has no key")
}

func curveSize(c elliptic.Curve) int {
	return (c.Params().BitSize + 7) / 8
}

func curveFor(alg Algorithm) elliptic.Curve {
	if alg == ES384 {
		return elliptic.P384()
	}
	return elliptic.P256()
}

func parseRSAPrivate(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("jwt: no PEM block in private key")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("jwt: parse RSA private key: %w", err)
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("jwt: PEM does not contain an RSA private key")
	}
	return rk, nil
}

func parseRSAPublic(pemBytes []byte) (*rsa.PublicKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("jwt: no PEM block in public key")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		if pk, err2 := x509.ParsePKCS1PublicKey(block.Bytes); err2 == nil {
			return pk, nil
		}
		return nil, fmt.Errorf("jwt: parse RSA public key: %w", err)
	}
	rk, ok := k.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("jwt: PEM does not contain an RSA public key")
	}
	return rk, nil
}

func parseECPrivate(pemBytes []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("jwt: no PEM block in EC key")
	}
	if k, err := x509.ParseECPrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("jwt: parse EC private key: %w", err)
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("jwt: PEM does not contain an EC private key")
	}
	return ek, nil
}

func parseECPublic(pemBytes []byte) (*ecdsa.PublicKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("jwt: no PEM block in EC public key")
	}
	k, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("jwt: parse EC public key: %w", err)
	}
	ek, ok := k.(*ecdsa.PublicKey)
	if !ok {
		return nil, errors.New("jwt: PEM does not contain an EC public key")
	}
	return ek, nil
}

func claimsToMap(c Claims) map[string]any {
	m := make(map[string]any, len(c.Extra)+8)
	for k, v := range c.Extra {
		m[k] = v
	}
	if c.Subject != "" {
		m["sub"] = c.Subject
	}
	if c.Issuer != "" {
		m["iss"] = c.Issuer
	}
	if len(c.Audience) > 0 {
		m["aud"] = c.Audience
	}
	if !c.ExpiresAt.IsZero() {
		m["exp"] = c.ExpiresAt.Unix()
	}
	if !c.NotBefore.IsZero() {
		m["nbf"] = c.NotBefore.Unix()
	}
	if !c.IssuedAt.IsZero() {
		m["iat"] = c.IssuedAt.Unix()
	}
	if !c.AuthTime.IsZero() {
		m["auth_time"] = c.AuthTime.Unix()
	}
	if c.ID != "" {
		m["jti"] = c.ID
	}
	if len(c.Roles) > 0 {
		m["roles"] = c.Roles
	}
	if len(c.Scopes) > 0 {
		m["scopes"] = c.Scopes
	}
	return m
}

func claimsFromMap(m map[string]any) *Claims {
	c := &Claims{Extra: map[string]any{}}
	for k, v := range m {
		switch k {
		case "sub":
			c.Subject = str(v)
		case "iss":
			c.Issuer = str(v)
		case "aud":
			c.Audience = stringsOf(v)
		case "exp":
			c.ExpiresAt = unix(v)
		case "nbf":
			c.NotBefore = unix(v)
		case "iat":
			c.IssuedAt = unix(v)
		case "auth_time":
			c.AuthTime = unix(v)
		case "jti":
			c.ID = str(v)
		case "roles":
			c.Roles = stringsOf(v)
		case "scopes":
			c.Scopes = stringsOf(v)
		default:
			c.Extra[k] = v
		}
	}
	return c
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func stringsOf(v any) []string {
	switch x := v.(type) {
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return x
	case string:
		return []string{x}
	}
	return nil
}

func unix(v any) time.Time {
	switch x := v.(type) {
	case float64:
		return time.Unix(int64(x), 0).UTC()
	case int64:
		return time.Unix(x, 0).UTC()
	}
	return time.Time{}
}

func b64(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

func rawB64(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(s)
}
