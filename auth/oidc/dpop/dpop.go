// Package dpop — DPoP (RFC 9449): доказательство владения ключом (proof)
// на клиенте и его проверка на ресурсном сервере.
//
// Клиент создаёт ключ P-256 через GenerateKey или KeyFromPEM и на каждый
// запрос получает Proof: компактный JWT с заголовком
// {"typ":"dpop+jwt","alg":"ES256","jwk":{...}} и claims htm/htu/iat/jti
// (плюс ath, если передан access token). Сервер проверяет подпись ES256
// ключом из header.jwk, метод, URL, свежесть iat и уникальность jti
// в Verifier.Verify/VerifyWithToken/VerifyBinding, а привязку access token к
// ключу — через Verifier.VerifyAccessTokenBinding (cnf.jkt).
package dpop

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// defaultMaxAge — окно допустимого iat по умолчанию.
	defaultMaxAge = 5 * time.Minute
	// maxDuration — предел time.Duration (защита от переполнения TTL).
	maxDuration = time.Duration(1<<63 - 1)

	// proofType — обязательное значение заголовка typ.
	proofType = "dpop+jwt"
	// algES256 — единственный поддерживаемый алгоритм.
	algES256 = "ES256"
	// curveP256 — имя кривой в терминах JWK/JWA.
	curveP256 = "P-256"

	// coordSize — размер координаты P-256 в байтах.
	coordSize = 32
	// sigSize — размер подписи ES256 (raw r||s).
	sigSize = 2 * coordSize
	// jwtParts — число сегментов компактного JWT.
	jwtParts = 3
)

// Ошибки разбора и проверки proof. Все ошибки обёрнуты через %w, поэтому
// проверяются errors.Is.
var (
	// ErrMalformed — proof не является корректным компактным JWT.
	ErrMalformed = errors.New("dpop: malformed proof")
	// ErrAlgorithm — заголовочный alg не ES256.
	ErrAlgorithm = errors.New("dpop: unsupported algorithm")
	// ErrProofType — заголовочный typ не dpop+jwt.
	ErrProofType = errors.New("dpop: unexpected proof type")
	// ErrJWK — jwk отсутствует, повреждён, не P-256 или содержит приватные поля.
	ErrJWK = errors.New("dpop: invalid jwk")
	// ErrSignature — подпись ES256 неверна.
	ErrSignature = errors.New("dpop: invalid signature")
	// ErrMethod — htm не совпадает с методом запроса.
	ErrMethod = errors.New("dpop: htm does not match request method")
	// ErrURL — htu не совпадает с URL запроса (scheme+host+path).
	ErrURL = errors.New("dpop: htu does not match request url")
	// ErrIssuedAt — iat отсутствует или выходит за окно MaxAge.
	ErrIssuedAt = errors.New("dpop: iat outside the allowed window")
	// ErrJTI — jti отсутствует, пуст или слишком длинный.
	ErrJTI = errors.New("dpop: missing or empty jti")
	// ErrReplay — proof с таким jti уже проверялся.
	ErrReplay = errors.New("dpop: proof replay detected")
	// ErrAth — ath отсутствует или не совпадает с access token.
	ErrAth = errors.New("dpop: ath does not match access token")
	// ErrTokenRequired — в серверном пути не передан access token: сверять ath
	// не с чем, и привязка proof к токену молча отключилась бы.
	ErrTokenRequired = errors.New("dpop: access token is required for ath check")
	// ErrTokenBinding — cnf.jkt в claims отсутствует или не совпадает с jkt.
	ErrTokenBinding = errors.New("dpop: access token binding mismatch")
)

// privateJWKMembers — члены JWK, которые несут приватный ключ.
var privateJWKMembers = []string{"d", "p", "q", "dp", "dq", "qi", "oth", "k"}

// publicJWK — публичный EC-ключ в формате JWK (только обязательные поля).
type publicJWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// proofHeader — заголовок DPoP proof-JWT.
type proofHeader struct {
	Typ string    `json:"typ"`
	Alg string    `json:"alg"`
	JWK publicJWK `json:"jwk"`
}

// proofClaims — полезная нагрузка DPoP proof-JWT.
type proofClaims struct {
	HTM string `json:"htm"`
	HTU string `json:"htu"`
	IAT int64  `json:"iat"`
	JTI string `json:"jti"`
	ATH string `json:"ath,omitempty"`
}

// Key — клиентский ключ DPoP (ECDSA P-256, ES256).
// Ключ неизменяем и безопасен для одновременного использования.
type Key struct {
	priv  *ecdsa.PrivateKey
	jwk   publicJWK
	thumb string
}

// GenerateKey создаёт новый ключ P-256.
func GenerateKey() (*Key, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("dpop: generate P-256 key: %w", err)
	}
	return newKey(priv)
}

// KeyFromPEM читает EC-ключ P-256 из PEM-блока PKCS#8 (PRIVATE KEY)
// или SEC 1 (EC PRIVATE KEY).
func KeyFromPEM(pemBytes []byte) (*Key, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("dpop: no PEM block in key")
	}

	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		ec, ecErr := x509.ParseECPrivateKey(block.Bytes)
		if ecErr != nil {
			return nil, fmt.Errorf("dpop: parse private key: %w", err)
		}
		parsed = ec
	}

	priv, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("dpop: PEM contains %T, want ECDSA private key", parsed)
	}
	return newKey(priv)
}

// newKey проверяет кривую и кэширует публичный JWK с thumbprint.
func newKey(priv *ecdsa.PrivateKey) (*Key, error) {
	if priv == nil {
		return nil, errors.New("dpop: nil private key")
	}
	pub := &priv.PublicKey
	if pub.Curve == nil || pub.Curve.Params() == nil || pub.Curve.Params().Name != curveP256 {
		return nil, fmt.Errorf("dpop: key curve is not %s", curveP256)
	}

	raw, err := pub.Bytes()
	if err != nil {
		return nil, fmt.Errorf("dpop: encode public key: %w", err)
	}
	if len(raw) != 1+2*coordSize || raw[0] != 4 {
		return nil, fmt.Errorf("dpop: unexpected public key encoding (%d bytes)", len(raw))
	}

	jwk := publicJWK{
		Kty: "EC",
		Crv: curveP256,
		X:   encodeSegment(raw[1 : 1+coordSize]),
		Y:   encodeSegment(raw[1+coordSize:]),
	}
	thumb, err := thumbprintOfJWK(map[string]any{
		"kty": jwk.Kty,
		"crv": jwk.Crv,
		"x":   jwk.X,
		"y":   jwk.Y,
	})
	if err != nil {
		return nil, fmt.Errorf("dpop: key thumbprint: %w", err)
	}
	return &Key{priv: priv, jwk: jwk, thumb: thumb}, nil
}

// Thumbprint возвращает RFC 7638 thumbprint открытого ключа:
// base64url(SHA-256(canonical JWK)). Для nil-ключа возвращает "".
func (k *Key) Thumbprint() string {
	if k == nil {
		return ""
	}
	return k.thumb
}

// Proof создаёт DPoP proof-JWT для запроса method rawURL.
//
// Заголовок: typ=dpop+jwt, alg=ES256, jwk — публичный ключ P-256.
// Claims: htm, htu (scheme+host+path без query/fragment), iat (Unix),
// случайный jti и ath = base64url(SHA-256(accessToken)), если токен непуст.
// Подпись — ES256, raw r||s (64 байта).
func (k *Key) Proof(ctx context.Context, method, rawURL, accessToken string) (string, error) {
	if k == nil || k.priv == nil {
		return "", errors.New("dpop: nil key")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	method = strings.TrimSpace(method)
	if method == "" {
		return "", errors.New("dpop: proof requires an http method")
	}
	htu, err := normalizeURL(rawURL)
	if err != nil {
		return "", fmt.Errorf("dpop: proof url: %v", err)
	}
	jti, err := newJTI()
	if err != nil {
		return "", err
	}

	headerJSON, err := json.Marshal(proofHeader{
		Typ: proofType,
		Alg: algES256,
		JWK: k.jwk,
	})
	if err != nil {
		return "", fmt.Errorf("dpop: encode proof header: %w", err)
	}

	claims := proofClaims{
		HTM: method,
		HTU: htu,
		IAT: time.Now().Unix(),
		JTI: jti,
	}
	if accessToken != "" {
		claims.ATH = hashAccessToken(accessToken)
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("dpop: encode proof claims: %w", err)
	}

	signingInput := encodeSegment(headerJSON) + "." + encodeSegment(claimsJSON)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, k.priv, digest[:])
	if err != nil {
		return "", fmt.Errorf("dpop: sign proof: %w", err)
	}
	sig := make([]byte, sigSize)
	r.FillBytes(sig[:coordSize])
	s.FillBytes(sig[coordSize:])

	return signingInput + "." + encodeSegment(sig), nil
}

// ReplayStore — общий кэш использованных jti (например, Redis), чтобы
// replay-защита работала между инстансами.
type ReplayStore interface {
	// Seen возвращает true, если jti уже встречался; иначе атомарно
	// помечает его на ttl и возвращает false.
	Seen(ctx context.Context, jti string, ttl time.Duration) (bool, error)
}

var (
	defaultReplayMu sync.RWMutex
	defaultReplay   ReplayStore
)

// UseReplayStore задаёт ReplayStore по умолчанию для новых Verifier.
// Вызывается при старте приложения (до создания OIDC-сервиса).
func UseReplayStore(rs ReplayStore) {
	defaultReplayMu.Lock()
	defer defaultReplayMu.Unlock()
	defaultReplay = rs
}

func currentReplay() ReplayStore {
	defaultReplayMu.RLock()
	defer defaultReplayMu.RUnlock()
	return defaultReplay
}

// ReplayStoreConfigured сообщает, задан ли общий ReplayStore через
// UseReplayStore. Нужен OIDC-сервису для fail-closed проверки HA-конфигурации.
func ReplayStoreConfigured() bool { return currentReplay() != nil }

const (
	// maxJTI — максимальная длина jti (защита от раздувания ключей/памяти).
	maxJTI = 128
	// maxSeenJTI — верхняя граница in-memory replay-кэша одного Verifier.
	maxSeenJTI = 10000
)

// Verifier проверяет DPoP proof и помнит jti для защиты от replay.
// Нулевое значение также пригодно; безопасен для нескольких горутин.
type Verifier struct {
	maxAge      time.Duration
	now         func() time.Time
	accessToken string
	replay      ReplayStore

	mu      sync.Mutex
	seen    map[string]time.Time // jti -> момент, когда истекает запись
	sweepAt time.Time            // когда лениво чистить устаревшие jti
}

// VerifierOption настраивает Verifier.
type VerifierOption func(*Verifier)

// WithMaxAge задаёт максимальное допустимое отклонение iat от текущего
// времени. Неположительное значение оставляет значение по умолчанию (5m).
func WithMaxAge(d time.Duration) VerifierOption {
	return func(v *Verifier) {
		if d > 0 {
			v.maxAge = d
		}
	}
}

// WithClock подменяет источник текущего времени (детерминированные тесты).
func WithClock(now func() time.Time) VerifierOption {
	return func(v *Verifier) {
		if now != nil {
			v.now = now
		}
	}
}

// WithAccessToken включает проверку ath: proof обязан содержать
// base64url(SHA-256(token)) для access token текущего запроса.
// Пустой токен не включает проверку; для явного «без ath» используйте
// VerifyBinding, а пустой токен в серверном пути (VerifyWithToken) — ошибка.
func WithAccessToken(token string) VerifierOption {
	return func(v *Verifier) {
		v.accessToken = token
	}
}

// WithReplayStore подключает общий replay-кэш (Redis и т.п.).
func WithReplayStore(rs ReplayStore) VerifierOption {
	return func(v *Verifier) {
		v.replay = rs
	}
}

// NewVerifier создаёт Verifier: окно iat 5m, системные часы,
// пустой replay-кэш (или глобальный из UseReplayStore).
func NewVerifier(opts ...VerifierOption) *Verifier {
	v := &Verifier{
		maxAge: defaultMaxAge,
		now:    time.Now,
		seen:   make(map[string]time.Time),
		replay: currentReplay(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(v)
		}
	}
	if v.maxAge <= 0 {
		v.maxAge = defaultMaxAge
	}
	if v.now == nil {
		v.now = time.Now
	}
	return v
}

// Verify проверяет DPoP proof для запроса method rawURL и возвращает
// RFC 7638 thumbprint ключа из header.jwk.
//
// Проверяется: формат JWT, typ=dpop+jwt, alg=ES256, отсутствие приватных
// полей в jwk, подпись ES256, htm, htu (scheme+host+path), iat в окне
// MaxAge, непустой и ранее не встречавшийся jti, а если задан
// WithAccessToken — ещё и ath. Без WithAccessToken привязка к токену не
// проверяется: это режим «proof без токена» (например, запрос к token
// endpoint). Для серверного пути с токеном используйте VerifyWithToken.
func (v *Verifier) Verify(method, rawURL, proof string) (string, error) {
	return v.verify(context.Background(), method, rawURL, proof, v.accessToken)
}

// VerifyContext — Verify с контекстом (для сетевого replay-кэша).
func (v *Verifier) VerifyContext(ctx context.Context, method, rawURL, proof string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return v.verify(ctx, method, rawURL, proof, v.accessToken)
}

// VerifyWithToken — Verify с проверкой ath для конкретного access token
// (позволяет переиспользовать Verifier и его replay-кэш между запросами).
//
// Пустой accessToken — ошибка ErrTokenRequired: иначе ath и привязка proof к
// токену молча отключались бы (D-03). Для проверки proof без привязки к токену
// есть VerifyBinding.
func (v *Verifier) VerifyWithToken(method, rawURL, proof, accessToken string) (string, error) {
	if accessToken == "" {
		return "", ErrTokenRequired
	}
	return v.verify(context.Background(), method, rawURL, proof, accessToken)
}

// VerifyWithTokenContext — то же с контекстом.
func (v *Verifier) VerifyWithTokenContext(ctx context.Context, method, rawURL, proof, accessToken string) (string, error) {
	if accessToken == "" {
		return "", ErrTokenRequired
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return v.verify(ctx, method, rawURL, proof, accessToken)
}

// VerifyBinding проверяет proof без привязки к access token: ath не
// проверяется (в том числе не требуется его отсутствие).
//
// Для случаев, где ath не нужен: client-credentials/device-запрос к token
// endpoint, проверка proof на фронт-канале без токена. В серверном пути, где
// токен есть, используйте VerifyWithToken — пустой токен там ошибка.
func (v *Verifier) VerifyBinding(method, rawURL, proof string) (string, error) {
	return v.verify(context.Background(), method, rawURL, proof, "")
}

// VerifyBindingContext — VerifyBinding с контекстом.
func (v *Verifier) VerifyBindingContext(ctx context.Context, method, rawURL, proof string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	return v.verify(ctx, method, rawURL, proof, "")
}

func (v *Verifier) verify(ctx context.Context, method, rawURL, proof, accessToken string) (string, error) {
	if v == nil {
		return "", errors.New("dpop: nil verifier")
	}

	parts := strings.Split(proof, ".")
	if len(parts) != jwtParts || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", fmt.Errorf("%w: expected header.payload.signature", ErrMalformed)
	}

	headerJSON, err := decodeSegment(parts[0])
	if err != nil {
		return "", fmt.Errorf("%w: header: %v", ErrMalformed, err)
	}
	payloadJSON, err := decodeSegment(parts[1])
	if err != nil {
		return "", fmt.Errorf("%w: payload: %v", ErrMalformed, err)
	}
	sig, err := decodeSegment(parts[2])
	if err != nil {
		return "", fmt.Errorf("%w: signature: %v", ErrMalformed, err)
	}

	var header struct {
		Alg string          `json:"alg"`
		Typ string          `json:"typ"`
		JWK json.RawMessage `json:"jwk"`
	}
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		return "", fmt.Errorf("%w: header is not a JSON object", ErrMalformed)
	}
	if header.Alg != algES256 {
		return "", fmt.Errorf("%w: alg=%q", ErrAlgorithm, header.Alg)
	}
	if header.Typ != proofType {
		return "", fmt.Errorf("%w: typ=%q", ErrProofType, header.Typ)
	}

	pub, jwk, err := parseJWK(header.JWK)
	if err != nil {
		return "", err
	}

	if len(sig) != sigSize {
		return "", fmt.Errorf("%w: signature length %d, want %d", ErrSignature, len(sig), sigSize)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r := new(big.Int).SetBytes(sig[:coordSize])
	s := new(big.Int).SetBytes(sig[coordSize:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return "", ErrSignature
	}

	var claims map[string]any
	if err := json.Unmarshal(payloadJSON, &claims); err != nil {
		return "", fmt.Errorf("%w: payload is not a JSON object", ErrMalformed)
	}

	nowFunc := v.now
	if nowFunc == nil {
		nowFunc = time.Now
	}
	now := nowFunc()
	maxAge := v.maxAge
	if maxAge <= 0 {
		maxAge = defaultMaxAge
	}

	htm, ok := stringClaim(claims, "htm")
	if !ok || htm != method {
		return "", fmt.Errorf("%w: htm=%q method=%q", ErrMethod, htm, method)
	}

	htu, ok := stringClaim(claims, "htu")
	if !ok || htu == "" {
		return "", fmt.Errorf("%w: missing htu", ErrURL)
	}
	want, err := normalizeURL(rawURL)
	if err != nil {
		return "", fmt.Errorf("%w: request url: %v", ErrURL, err)
	}
	got, err := normalizeURL(htu)
	if err != nil {
		return "", fmt.Errorf("%w: proof htu: %v", ErrURL, err)
	}
	if got != want {
		return "", fmt.Errorf("%w: htu=%q want %q", ErrURL, got, want)
	}

	iat, ok := numericDate(claims["iat"])
	if !ok {
		return "", fmt.Errorf("%w: missing or non-numeric iat", ErrIssuedAt)
	}
	skew := now.Sub(iat)
	if skew < 0 {
		skew = -skew
	}
	if skew > maxAge {
		return "", fmt.Errorf("%w: iat=%s now=%s maxAge=%s", ErrIssuedAt, iat.UTC(), now.UTC(), maxAge)
	}

	jti, ok := stringClaim(claims, "jti")
	if !ok || jti == "" || len(jti) > maxJTI {
		return "", ErrJTI
	}

	if accessToken != "" {
		ath, _ := stringClaim(claims, "ath")
		wantATH := hashAccessToken(accessToken)
		if subtle.ConstantTimeCompare([]byte(ath), []byte(wantATH)) != 1 {
			return "", ErrAth
		}
	}

	thumb, err := thumbprintOfJWK(jwk)
	if err != nil {
		return "", err
	}
	if err := v.rememberJTI(ctx, jti, now, replayTTL(maxAge)); err != nil {
		return "", err
	}
	return thumb, nil
}

// VerifyAccessTokenBinding проверяет, что access token привязан к ключу
// с thumbprint jkt: claims["cnf"] должен быть объектом, а cnf["jkt"] —
// строкой, равной jkt.
func (v *Verifier) VerifyAccessTokenBinding(jkt string, claims map[string]any) error {
	if jkt == "" {
		return fmt.Errorf("%w: empty jkt", ErrTokenBinding)
	}
	if claims == nil {
		return fmt.Errorf("%w: claims are empty", ErrTokenBinding)
	}

	raw, ok := claims["cnf"]
	if !ok || raw == nil {
		return fmt.Errorf("%w: cnf claim is missing", ErrTokenBinding)
	}
	cnf, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("%w: cnf claim is not an object", ErrTokenBinding)
	}
	value, ok := cnf["jkt"]
	if !ok {
		return fmt.Errorf("%w: cnf.jkt is missing", ErrTokenBinding)
	}
	tokenJKT, ok := value.(string)
	if !ok || tokenJKT == "" {
		return fmt.Errorf("%w: cnf.jkt is not a string", ErrTokenBinding)
	}
	if subtle.ConstantTimeCompare([]byte(tokenJKT), []byte(jkt)) != 1 {
		return fmt.Errorf("%w: token is bound to another key", ErrTokenBinding)
	}
	return nil
}

// remember атомарно проверяет jti на повтор и запоминает его.
// Устаревшие записи чистятся лениво, при первом обращении после sweepAt;
// фоновой горутины нет.
func (v *Verifier) rememberJTI(ctx context.Context, jti string, now time.Time, ttl time.Duration) error {
	if v.replay != nil {
		seen, err := v.replay.Seen(ctx, jti, ttl)
		if err != nil {
			return fmt.Errorf("dpop: replay store: %w", err)
		}
		if seen {
			return ErrReplay
		}
		return nil
	}
	return v.remember(jti, now, ttl)
}

func (v *Verifier) remember(jti string, now time.Time, ttl time.Duration) error {
	v.mu.Lock()
	defer v.mu.Unlock()

	if v.seen == nil {
		v.seen = make(map[string]time.Time)
	}
	if !now.Before(v.sweepAt) {
		for key, expires := range v.seen {
			if !now.Before(expires) {
				delete(v.seen, key)
			}
		}
		v.sweepAt = now.Add(ttl)
	}
	if expires, ok := v.seen[jti]; ok && now.Before(expires) {
		return fmt.Errorf("%w: jti=%q", ErrReplay, jti)
	}
	if len(v.seen) >= maxSeenJTI {
		// Кэш переполнен: удаляем запись с ближайшим истечением, чтобы
		// ограничить память при потоке уникальных jti.
		var oldest string
		var oldestExp time.Time
		for k, exp := range v.seen {
			if oldest == "" || exp.Before(oldestExp) {
				oldest, oldestExp = k, exp
			}
		}
		delete(v.seen, oldest)
	}
	v.seen[jti] = now.Add(ttl)
	return nil
}

// replayTTL — сколько помнить jti. Доказательство принимается, пока
// |now-iat| <= maxAge, поэтому TTL удваивается, чтобы покрыть всё окно.
func replayTTL(maxAge time.Duration) time.Duration {
	if maxAge <= 0 {
		maxAge = defaultMaxAge
	}
	if maxAge > maxDuration/2 {
		return maxDuration
	}
	return 2 * maxAge
}

// parseJWK разбирает header.jwk: только публичный EC P-256 ключ.
func parseJWK(raw json.RawMessage) (*ecdsa.PublicKey, map[string]any, error) {
	if len(raw) == 0 {
		return nil, nil, fmt.Errorf("%w: header has no jwk", ErrJWK)
	}
	var jwk map[string]any
	if err := json.Unmarshal(raw, &jwk); err != nil || jwk == nil {
		return nil, nil, fmt.Errorf("%w: jwk is not a JSON object", ErrJWK)
	}
	for _, name := range privateJWKMembers {
		if _, ok := jwk[name]; ok {
			return nil, nil, fmt.Errorf("%w: jwk contains private member %q", ErrJWK, name)
		}
	}
	if kty, _ := jwk["kty"].(string); kty != "EC" {
		return nil, nil, fmt.Errorf("%w: kty=%q, want EC", ErrJWK, kty)
	}
	if crv, _ := jwk["crv"].(string); crv != curveP256 {
		return nil, nil, fmt.Errorf("%w: crv=%q, want %s", ErrJWK, crv, curveP256)
	}

	x, err := jwkCoord(jwk, "x")
	if err != nil {
		return nil, nil, err
	}
	y, err := jwkCoord(jwk, "y")
	if err != nil {
		return nil, nil, err
	}
	point := make([]byte, 1+2*coordSize)
	point[0] = 4
	copy(point[1:1+coordSize], x)
	copy(point[1+coordSize:], y)

	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrJWK, err)
	}
	return pub, jwk, nil
}

// jwkCoord декодирует координату x/y JWK (32 байта base64url).
func jwkCoord(jwk map[string]any, name string) ([]byte, error) {
	value, ok := jwk[name].(string)
	if !ok || value == "" {
		return nil, fmt.Errorf("%w: %s is missing or not a string", ErrJWK, name)
	}
	coord, err := decodeSegment(value)
	if err != nil || len(coord) != coordSize {
		return nil, fmt.Errorf("%w: %s must be %d base64url bytes", ErrJWK, name, coordSize)
	}
	return coord, nil
}

// thumbprintOfJWK — RFC 7638: SHA-256 по каноническому JSON из обязательных
// членов JWK. encoding/json сортирует ключи карты, что и требует RFC.
func thumbprintOfJWK(jwk map[string]any) (string, error) {
	if jwk == nil {
		return "", fmt.Errorf("%w: empty jwk", ErrJWK)
	}
	kty, _ := jwk["kty"].(string)
	var required []string
	switch kty {
	case "EC":
		required = []string{"crv", "kty", "x", "y"}
	case "RSA":
		required = []string{"e", "kty", "n"}
	case "oct":
		required = []string{"k", "kty"}
	default:
		return "", fmt.Errorf("%w: unsupported kty %q", ErrJWK, kty)
	}

	members := make(map[string]string, len(required))
	for _, name := range required {
		value, ok := jwk[name].(string)
		if !ok || value == "" {
			return "", fmt.Errorf("%w: missing or non-string %q", ErrJWK, name)
		}
		members[name] = value
	}
	canonical, err := json.Marshal(members)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrJWK, err)
	}
	sum := sha256.Sum256(canonical)
	return encodeSegment(sum[:]), nil
}

// ThumbprintJWK вычисляет RFC 7638 thumbprint публичного JWK.
// Поддерживаются EC, RSA и oct; порядок членов и дополнительные поля
// (kid, use, alg) на результат не влияют.
func ThumbprintJWK(jwk map[string]any) (string, error) {
	return thumbprintOfJWK(jwk)
}

// normalizeURL приводит URL к виду scheme://host/path: без query и fragment,
// scheme и host в нижнем регистре, порт по умолчанию отбрасывается.
func normalizeURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("invalid url %q: %w", raw, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return "", fmt.Errorf("url %q is not absolute", raw)
	}

	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("url %q has no host", raw)
	}
	if port := u.Port(); port != "" && !defaultPort(scheme, port) {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}

	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return scheme + "://" + host + path, nil
}

// defaultPort сообщает, является ли порт стандартным для scheme.
func defaultPort(scheme, port string) bool {
	switch scheme {
	case "http", "ws":
		return port == "80"
	case "https", "wss":
		return port == "443"
	}
	return false
}

// numericDate приводит значение claim iat к time.Time.
func numericDate(value any) (time.Time, bool) {
	var seconds float64
	switch x := value.(type) {
	case float64:
		seconds = x
	case int64:
		return time.Unix(x, 0), true
	case int:
		return time.Unix(int64(x), 0), true
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return time.Time{}, false
		}
		seconds = f
	default:
		return time.Time{}, false
	}
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return time.Time{}, false
	}
	sec := int64(seconds)
	nsec := int64((seconds - float64(sec)) * float64(time.Second))
	return time.Unix(sec, nsec), true
}

// stringClaim достаёт строковый claim.
func stringClaim(claims map[string]any, name string) (string, bool) {
	value, ok := claims[name]
	if !ok {
		return "", false
	}
	s, ok := value.(string)
	return s, ok
}

// hashAccessToken — ath: base64url(SHA-256(accessToken)).
func hashAccessToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return encodeSegment(sum[:])
}

// newJTI — случайный идентификатор proof (128 бит).
func newJTI() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("dpop: generate jti: %w", err)
	}
	return encodeSegment(buf[:]), nil
}

// encodeSegment кодирует сегмент JWT (base64url без padding).
func encodeSegment(data []byte) string {
	return base64.RawURLEncoding.EncodeToString(data)
}

// decodeSegment декодирует сегмент JWT (base64url без padding).
func decodeSegment(segment string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(segment)
}
