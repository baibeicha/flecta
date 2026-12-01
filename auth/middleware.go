package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/baibeicha/flecta/auth/jwt"
	"github.com/baibeicha/flecta/web"
)

const (
	// claimTokenUse — claim, различающий access- и refresh-токены.
	claimTokenUse = "tok"

	// tokenUseAccess / tokenUseRefresh — значения claim tok.
	tokenUseAccess  = "access"
	tokenUseRefresh = "refresh"

	// HeaderCSRF — заголовок с double-submit CSRF-токеном.
	HeaderCSRF = "X-CSRF-Token"

	// bearerPrefix — единственная принимаемая схема Authorization (A-09).
	bearerPrefix = "Bearer "

	// defaultAbsoluteTTL — абсолютный срок жизни цепочки сессий по умолчанию.
	defaultAbsoluteTTL = 720 * time.Hour
)

// handler — scoped-компонент запроса: знает конфиг, подписант и store.
type handler struct {
	cfg     *Section
	signer  *jwt.Signer
	store   Store
	rules   []Rule
	revoker Revoker
	log     *slog.Logger
}

func newHandler(cfg *Section, signer *jwt.Signer, store Store, log *slog.Logger) (*handler, error) {
	return newHandlerWithOptions(cfg, signer, store, log, nil)
}

func newHandlerWithOptions(cfg *Section, signer *jwt.Signer, store Store, log *slog.Logger, opts *options) (*handler, error) {
	if cfg == nil {
		return nil, errors.New("auth: nil section")
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	cfg = normalize(cfg)
	if err := validateCookieConfig(cfg); err != nil {
		return nil, err
	}
	h := &handler{cfg: cfg, signer: signer, store: store, log: log}
	if opts != nil {
		h.rules = opts.rules
		h.revoker = opts.revoker
	}
	if h.revoker == nil {
		h.revoker = NewMemoryRevoker()
	}
	if len(h.rules) > 0 && !hasAnyRequestRule(h.rules) {
		log.Warn("auth: rules are configured without AnyRequest(); unmatched paths are denied (403) — add AnyRequest().Authenticated()/PermitAll() explicitly")
	}
	if cfg.Cookie != nil && cfg.Cookie.Enabled && cfg.Cookie.Domain != "" {
		log.Warn("auth: cookie domain is set; host-only cookie (empty domain) and __Host- prefix are safer", "domain", cfg.Cookie.Domain)
	}
	if cfg.Cookie != nil && cfg.Cookie.Enabled && !cfg.CSRF && cfg.AllowCookieWithoutCSRF {
		log.Warn("auth: cookie.enabled=true with allow_cookie_without_csrf=true: CSRF protection is disabled; use only for trusted non-browser clients")
	}
	if _, memory := h.revoker.(*MemoryRevoker); memory && cfg.Store != nil && cfg.Store.Type == "redis" {
		log.Warn("auth: Redis session store configured but in-memory revoker is used; call auth.WithRevoker(storeredis.NewRevoker(client)) for HA logout/refresh rotation")
	}
	return h, nil
}

func normalize(cfg *Section) *Section {
	if cfg.Mode == "" {
		cfg.Mode = "stateless"
	}
	if cfg.Algorithm == "" {
		cfg.Algorithm = string(jwt.HS256)
	}
	if cfg.Issuer == "" {
		cfg.Issuer = "flecta"
	}
	// audience по умолчанию равен издателю: иначе незаданный audience молча
	// отключал бы проверку aud (A-03).
	if cfg.Audience == "" {
		cfg.Audience = cfg.Issuer
	}
	if cfg.TTL == 0 {
		cfg.TTL = 15 * time.Minute
	}
	if cfg.RefreshTTL == 0 {
		cfg.RefreshTTL = 168 * time.Hour
	}
	if cfg.AbsoluteTTL == 0 {
		cfg.AbsoluteTTL = defaultAbsoluteTTL
	}
	if cfg.Header == "" {
		cfg.Header = "Authorization"
	}
	return cfg
}

// validateCookieConfig проверяет несовместимые флаги cookie (A-02/A-10).
func validateCookieConfig(cfg *Section) error {
	if cfg.Cookie == nil {
		return nil
	}
	c := cfg.Cookie
	if c.Enabled && !cfg.CSRF && !cfg.AllowCookieWithoutCSRF {
		return errors.New("auth: cookie.enabled=true requires csrf=true (or explicit allow_cookie_without_csrf=true): cookie authentication without CSRF protection is unsafe")
	}
	if strings.EqualFold(strings.TrimSpace(c.SameSite), "none") && !c.Secure {
		return errors.New("auth: cookie.same_site=none requires cookie.secure=true")
	}
	// Префикс __Host- не навязывается, но если приложение его использует,
	// браузерные требования к такой cookie должны выполняться.
	names := []string{CookieName(cfg), RefreshCookieName(cfg), CSRFCookieName(cfg)}
	for _, name := range names {
		if !strings.HasPrefix(name, "__Host-") {
			continue
		}
		if !c.Secure {
			return errors.New("auth: cookie " + name + " uses __Host- prefix and requires cookie.secure=true")
		}
		if c.Domain != "" {
			return errors.New("auth: cookie " + name + " uses __Host- prefix and must not set cookie.domain")
		}
		if c.Path != "" && c.Path != "/" {
			return errors.New("auth: cookie " + name + " uses __Host- prefix and requires cookie.path=/")
		}
	}
	return nil
}

// hasAnyRequestRule сообщает, есть ли правило AnyRequest().
func hasAnyRequestRule(rules []Rule) bool {
	for _, r := range rules {
		if r.anyPath {
			return true
		}
	}
	return false
}

func (h *handler) stateful() bool { return h.cfg.Mode == "stateful" }

// cookieMode сообщает, что cookie-аутентификация включена явно
// (cookie.enabled=true). По умолчанию выключена: cookie не выдаются и не
// принимаются как credentials (A-02).
func (h *handler) cookieMode() bool {
	return h.cfg.Cookie != nil && h.cfg.Cookie.Enabled
}

func (h *handler) cookieName() string { return CookieName(h.cfg) }

func (h *handler) refreshCookieName() string { return RefreshCookieName(h.cfg) }

func (h *handler) csrfCookieName() string { return CSRFCookieName(h.cfg) }

func (h *handler) cookieConfig() CookieSection {
	if h.cfg.Cookie != nil {
		return *h.cfg.Cookie
	}
	return CookieSection{
		Name:     defaultCookieName,
		Secure:   true,
		HTTPOnly: true,
		SameSite: "lax",
		Path:     "/",
	}
}

// headerToken достаёт токен из настроенного заголовка. Принимается только
// схема Bearer (A-09): значение без префикса, "Basic ...", "Token ..." не
// трактуются как токен, не передаются верификатору и не логируются.
func (h *handler) headerToken(r *http.Request) string {
	if h.cfg.Header == "" {
		return ""
	}
	v := strings.TrimSpace(r.Header.Get(h.cfg.Header))
	if v == "" {
		return ""
	}
	if len(v) > len(bearerPrefix) && strings.EqualFold(v[:len(bearerPrefix)], bearerPrefix) {
		return strings.TrimSpace(v[len(bearerPrefix):])
	}
	return ""
}

// unsupportedAuth сообщает, что в настроенном заголовке пришла не-Bearer
// схема. Такой запрос получает 401, а значение заголовка нигде не
// фиксируется (A-09).
func (h *handler) unsupportedAuth(r *http.Request) bool {
	if h.cfg.Header == "" {
		return false
	}
	v := strings.TrimSpace(r.Header.Get(h.cfg.Header))
	if v == "" {
		return false
	}
	return !(len(v) > len(bearerPrefix) && strings.EqualFold(v[:len(bearerPrefix)], bearerPrefix))
}

// cookieToken достаёт access-токен из cookie сессии. При выключенном
// cookie-режиме cookie игнорируется полностью: старые cookie не
// аутентифицируют запрос (fail closed, A-02).
func (h *handler) cookieToken(r *http.Request) string {
	if !h.cookieMode() {
		return ""
	}
	if c, err := r.Cookie(h.cookieName()); err == nil {
		return c.Value
	}
	return ""
}

// refreshCookieValue достаёт refresh-токен из отдельной cookie (только при
// включённом cookie-режиме).
func (h *handler) refreshCookieValue(r *http.Request) string {
	if !h.cookieMode() {
		return ""
	}
	if c, err := r.Cookie(h.refreshCookieName()); err == nil {
		return c.Value
	}
	return ""
}

// token возвращает access-токен запроса: заголовок приоритетнее cookie.
func (h *handler) token(r *http.Request) string {
	if t := h.headerToken(r); t != "" {
		return t
	}
	return h.cookieToken(r)
}

// refreshToken выбирает refresh-токен: тело JSON, затем cookie sid_refresh,
// затем заголовок/access-cookie (клиенты без cookie). Пригодность значения
// (claim tok=refresh или флаг сессии) проверяет refreshPrincipal.
func (h *handler) refreshToken(r *http.Request, body string) string {
	if t := strings.TrimSpace(body); t != "" {
		return t
	}
	if t := h.refreshCookieValue(r); t != "" {
		return t
	}
	return h.token(r)
}

// ensureNotRevoked проверяет denylist; ошибка хранилища трактуется как
// «отозван» (fail closed), чтобы сбой Redis не превращался в обход отзыва.
func (h *handler) ensureNotRevoked(ctx context.Context, jti string) error {
	if jti == "" || h.revoker == nil {
		return nil
	}
	revoked, err := h.revoker.Revoked(ctx, jti)
	if err != nil {
		return web.Unauthorized("token revocation check failed")
	}
	if revoked {
		return web.Unauthorized("token revoked")
	}
	return nil
}

// revoke отзывает один токен: stateful — удаляет серверную сессию,
// stateless — заносит jti в denylist до истечения срока действия.
func (h *handler) revoke(ctx context.Context, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	if h.stateful() {
		return h.store.Delete(ctx, token)
	}
	claims, err := h.signer.Verify(token)
	if err != nil {
		return err
	}
	if claims.ID == "" || h.revoker == nil {
		return nil
	}
	until := claims.ExpiresAt
	if until.IsZero() {
		until = time.Now().Add(h.cfg.RefreshTTL)
	}
	return h.revoker.Revoke(ctx, claims.ID, until)
}

// authorize проверяет токен и возвращает заполненную авторизацию.
func (h *handler) authorize(ctx context.Context, r *http.Request) (*authorization, error) {
	az := &authorization{}
	token := h.token(r)
	if token == "" {
		return az, nil
	}
	az.token = token
	now := time.Now()

	if h.stateful() {
		sess, ok := h.store.Get(ctx, token)
		if !ok || sess == nil || sess.Refresh {
			return nil, web.Unauthorized("invalid session")
		}
		if h.absoluteExpired(sess.Created, now) {
			// Цепочка сессий пережила AbsoluteTTL: удаляем сессию (A-11).
			_ = h.store.Delete(ctx, token)
			return nil, web.Unauthorized("session expired")
		}
		az.p = &Principal{Subject: sess.Subject, Roles: sess.Roles, Scopes: sess.Scopes, Expires: sess.Expires}
		az.exp = sess.Expires
		return az, nil
	}

	claims, err := h.signer.Verify(token)
	if err != nil {
		return nil, web.Unauthorized("invalid token")
	}
	if err := claims.Validate(now, h.cfg.Issuer, 0, h.cfg.Audience); err != nil {
		return nil, web.Unauthorized("invalid token")
	}
	if tokenUseOf(claims) == tokenUseRefresh {
		return nil, web.Unauthorized("refresh token cannot be used as access token")
	}
	if err := h.ensureNotRevoked(ctx, claims.ID); err != nil {
		return nil, err
	}
	if h.absoluteExpired(sessionStart(claims), now) {
		return nil, web.Unauthorized("session expired")
	}
	az.p = principalFromClaims(claims)
	az.exp = claims.ExpiresAt
	return az, nil
}

// sessionStart возвращает начало цепочки сессий для stateless-токена: claim
// auth_time, а для токенов без него — iat (так абсолютный срок хотя бы
// отсчитывается от выпуска). Пустое время означает «неизвестно».
func sessionStart(claims *jwt.Claims) time.Time {
	if claims == nil {
		return time.Time{}
	}
	if !claims.AuthTime.IsZero() {
		return claims.AuthTime
	}
	return claims.IssuedAt
}

// absoluteExpired сообщает, истёк ли абсолютный срок жизни цепочки сессий
// (Section.AbsoluteTTL). AbsoluteTTL <= 0 отключает проверку; пустое created
// означает, что начало цепочки неизвестно (запись создана до обновления), —
// такая запись проверяется только по обычному Expires.
func (h *handler) absoluteExpired(created, now time.Time) bool {
	if h.cfg.AbsoluteTTL <= 0 || created.IsZero() {
		return false
	}
	return !now.Before(created.Add(h.cfg.AbsoluteTTL))
}

// checkCSRF реализует double-submit защиту для cookie-аутентификации.
// Проверка активна только при включённом cookie-режиме: без cookie
// credentials не передаются автоматически браузером, и CSRF неприменим.
// Bearer-запросы (заголовок недостижим для cross-site форм) не проверяются;
// публичные пути (login и объявленные модулями) не проверяются — они не
// используют пользовательскую сессию (A-06/O-04).
func (h *handler) checkCSRF(r *http.Request) error {
	if !h.cfg.CSRF || !h.cookieMode() || !unsafeMethod(r.Method) {
		return nil
	}
	if h.headerToken(r) != "" {
		return nil
	}
	if h.publicPath(r.URL.Path) {
		return nil
	}
	if h.cookieToken(r) == "" && h.refreshCookieValue(r) == "" {
		return nil
	}
	if err := h.checkRequestOrigin(r); err != nil {
		return err
	}
	want := ""
	if c, err := r.Cookie(h.csrfCookieName()); err == nil {
		want = c.Value
	}
	got := r.Header.Get(HeaderCSRF)
	if want == "" || got == "" || !constantTimeEqual(got, want) {
		return web.Forbidden("invalid csrf token")
	}
	return nil
}

// checkRequestOrigin — второй слой CSRF-защиты: для небезопасных
// cookie-запросов Origin (или Referer, если Origin отсутствует) обязан
// совпадать с текущим хостом либо с одним из TrustedOrigins. Отсутствие
// обоих заголовков допускается для не-браузерных клиентов: их защищает
// double-submit токен. Значение "null" и невалидный URL отклоняются.
func (h *handler) checkRequestOrigin(r *http.Request) error {
	raw := r.Header.Get("Origin")
	if raw == "" {
		raw = r.Header.Get("Referer")
	}
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return web.Forbidden("invalid request origin")
	}
	if strings.EqualFold(u.Host, r.Host) {
		return nil
	}
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	for _, allowed := range h.cfg.TrustedOrigins {
		allowed = strings.ToLower(strings.TrimRight(strings.TrimSpace(allowed), "/"))
		if allowed == "" {
			continue
		}
		if a, err := url.Parse(allowed); err == nil && a.Scheme != "" && a.Host != "" {
			if strings.EqualFold(a.Scheme+"://"+a.Host, origin) {
				return nil
			}
		}
	}
	return web.Forbidden("cross-origin request rejected")
}

// Middleware проверяет токен, заполняет scoped Authorization и правила.
//
// Решение о том, какие встроенные роуты обходят правила (A-06):
//   - login публичен по смыслу: он выдаёт токены и не может требовать
//     аутентификации, поэтому правила к нему не применяются;
//   - logout/refresh/csrf обрабатывают собственные credentials, поэтому
//     невалидный access-токен для них не фатален (запрос считается
//     анонимным), но сами правила применяются: при fail-closed политике
//     доступ к ним нужно разрешить явно (Match("/auth/refresh").PermitAll()).
func Middleware() web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sc := web.Scope(r.Context())
			if sc == nil {
				next.ServeHTTP(w, r)
				return
			}
			h, err := sc.Resolve[*handler]()
			if err != nil || h == nil {
				next.ServeHTTP(w, r)
				return
			}
			if csrfErr := h.checkCSRF(r); csrfErr != nil {
				writeAuthError(w, csrfErr)
				return
			}
			// login и пути, объявленные модулями (AddPublicPath), не
			// аутентифицируются и не проверяются правилами (A-06/O-04).
			if h.publicPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			if h.unsupportedAuth(r) && !h.hasScopedAuthorization(r) {
				// Схема не Bearer: 401, значение заголовка не логируем (A-09).
				// Внешний аутентификатор (OIDC/DPoP) мог уже заполнить
				// scoped-авторизацию — тогда схему не проверяем.
				writeAuthError(w, web.Unauthorized("unsupported authorization scheme"))
				return
			}

			az, err := sc.Resolve[*authorization]()
			if err != nil || az == nil {
				next.ServeHTTP(w, r)
				return
			}
			if !az.Authenticated() {
				parsed, authErr := h.authorize(r.Context(), r)
				if authErr != nil {
					// Для logout/refresh/csrf невалидный access-токен не
					// блокирует запрос: решение принимают правила (A-06).
					if !h.anonymousPath(r.URL.Path) {
						writeAuthError(w, authErr)
						return
					}
				} else {
					az.fill(parsed.p, parsed.token, parsed.exp)
				}
			}
			ctx := r.Context()
			if az.Authenticated() {
				ctx = web.WithPrincipal(ctx, az)
			}
			r = r.WithContext(ctx)

			if ruleErr := h.checkRules(r, az); ruleErr != nil {
				writeAuthError(w, ruleErr)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// hasScopedAuthorization сообщает, что авторизацию уже заполнил внешний
// аутентификатор (OIDC/DPoP), поэтому проверка схемы Bearer не нужна.
func (h *handler) hasScopedAuthorization(r *http.Request) bool {
	sc := web.Scope(r.Context())
	if sc == nil {
		return false
	}
	az, err := sc.Resolve[*authorization]()
	return err == nil && az != nil && az.Authenticated()
}

// checkRules применяет правила по принципу «первое совпавшее». Если правила
// заданы, а ни одно не совпало, доступ запрещается (fail closed, A-05):
// отсутствие AnyRequest() больше не превращается в «разрешено всё».
func (h *handler) checkRules(r *http.Request, az *authorization) error {
	for _, rule := range h.rules {
		if !rule.matches(r.URL.Path) {
			continue
		}
		return rule.check(az)
	}
	if len(h.rules) > 0 {
		h.log.Debug("auth: no access rule matched; denying request",
			"method", r.Method, "path", r.URL.Path)
		return web.Forbidden("access denied: no matching rule")
	}
	return nil
}

// issueSession создаёт серверную сессию (stateful). created — начало
// цепочки сессий: при логине пустое (берётся now), при ротации refresh —
// Session.Created предыдущей сессии, чтобы AbsoluteTTL не сбрасывался.
func (h *handler) issueSession(ctx context.Context, p *Principal, refresh bool, created time.Time) (string, time.Time, error) {
	ttl := h.cfg.TTL
	if refresh {
		ttl = h.cfg.RefreshTTL
	}
	id, err := newSessionID()
	if err != nil {
		return "", time.Time{}, err
	}
	now := time.Now()
	if created.IsZero() {
		created = now
	}
	exp := h.absoluteCap(created, now.Add(ttl))
	sess := &Session{
		Subject: p.Subject,
		Roles:   p.Roles,
		Scopes:  p.Scopes,
		Created: created,
		Expires: exp,
		Refresh: refresh,
	}
	if err := h.store.Put(ctx, id, sess); err != nil {
		return "", time.Time{}, err
	}
	return id, exp, nil
}

// issueJWT выпускает подписанный токен с claim tok=use, заданным TTL и
// сохранённым началом цепочки (auth_time) — по нему проверяется
// Section.AbsoluteTTL.
func (h *handler) issueJWT(p *Principal, use string, ttl time.Duration, created time.Time) (string, time.Time, error) {
	now := time.Now()
	if created.IsZero() {
		created = now
	}
	exp := h.absoluteCap(created, now.Add(ttl))
	jti, err := newSessionID()
	if err != nil {
		return "", time.Time{}, err
	}
	// Копируем Extra без пользовательского tok, чтобы claim нельзя было подменить.
	extra := make(map[string]any, len(p.Extra)+1)
	for k, v := range p.Extra {
		if k == claimTokenUse {
			continue
		}
		extra[k] = v
	}
	extra[claimTokenUse] = use
	claims := jwt.Claims{
		ID:        jti,
		Subject:   p.Subject,
		Issuer:    h.cfg.Issuer,
		Audience:  audienceOf(h.cfg.Audience),
		AuthTime:  created,
		ExpiresAt: exp,
		IssuedAt:  now,
		Roles:     p.Roles,
		Scopes:    p.Scopes,
		Extra:     extra,
	}
	token, err := h.signer.Sign(claims)
	if err != nil {
		return "", time.Time{}, err
	}
	return token, exp, nil
}

// absoluteCap не даёт сроку жизни записи выйти за AbsoluteTTL, отсчитанный
// от начала цепочки.
func (h *handler) absoluteCap(created, exp time.Time) time.Time {
	if h.cfg.AbsoluteTTL <= 0 || created.IsZero() {
		return exp
	}
	if abs := created.Add(h.cfg.AbsoluteTTL); exp.After(abs) {
		return abs
	}
	return exp
}

// audienceOf превращает настроенную audience в список claims.
func audienceOf(aud string) []string {
	if aud == "" {
		return nil
	}
	return []string{aud}
}

// issuePair выпускает пару access+refresh с TTL и RefreshTTL соответственно.
// created — начало цепочки сессий (пустое при логине).
func (h *handler) issuePair(ctx context.Context, p *Principal, created time.Time) (access, refresh string, accessExp time.Time, err error) {
	if !h.stateful() {
		if access, accessExp, err = h.issueJWT(p, tokenUseAccess, h.cfg.TTL, created); err != nil {
			return "", "", time.Time{}, err
		}
		if refresh, _, err = h.issueJWT(p, tokenUseRefresh, h.cfg.RefreshTTL, created); err != nil {
			return "", "", time.Time{}, err
		}
		return access, refresh, accessExp, nil
	}

	if access, accessExp, err = h.issueSession(ctx, p, false, created); err != nil {
		return "", "", time.Time{}, err
	}
	if refresh, _, err = h.issueSession(ctx, p, true, created); err != nil {
		// Не оставляем «сиротскую» access-сессию, если refresh создать не удалось.
		_ = h.store.Delete(ctx, access)
		return "", "", time.Time{}, err
	}
	return access, refresh, accessExp, nil
}

// dropOldSession инвалидирует сессию, идентификатор которой клиент прислал
// в cookie до логина: старая cookie не должна переживать новый вход
// (session fixation, A-11). Затрагиваются только значения из cookie —
// Bearer-токен вызывающего не трогается.
func (h *handler) dropOldSession(ctx context.Context) {
	req := web.Request(ctx)
	if req == nil {
		return
	}
	ids := []string{h.cookieToken(req), h.refreshCookieValue(req)}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if h.stateful() {
			_ = h.store.Delete(ctx, id)
			continue
		}
		_ = h.revoke(ctx, id)
	}
}

// cookieHeaderFor формирует Set-Cookie с именем и флагом HttpOnly,
// наследуя Path/Domain/Secure/SameSite из секции cookie.
func (h *handler) cookieHeaderFor(name, value string, maxAge int, httpOnly bool) string {
	c := h.cookieConfig()
	if name == "" {
		name = c.Name
	}
	path := c.Path
	if path == "" {
		path = "/"
	}
	return (&http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		Domain:   c.Domain,
		MaxAge:   maxAge,
		Secure:   c.Secure,
		HttpOnly: httpOnly,
		SameSite: sameSite(c.SameSite),
	}).String()
}

func (h *handler) setCookieHeader(value string, maxAge int) string {
	c := h.cookieConfig()
	return h.cookieHeaderFor(h.cookieName(), value, maxAge, c.HTTPOnly)
}

// refreshCookieHeader всегда HttpOnly: refresh-токен не должен быть доступен JS.
func (h *handler) refreshCookieHeader(value string, maxAge int) string {
	return h.cookieHeaderFor(h.refreshCookieName(), value, maxAge, true)
}

// csrfCookieHeader намеренно HttpOnly=false и SameSite=Lax — double-submit
// токен читает JS, а кросс-сайтовые POST не должны его присылать.
// Secure/Path/Domain наследуются от cookie сессии.
func (h *handler) csrfCookieHeader(value string, maxAge int) string {
	c := h.cookieConfig()
	path := c.Path
	if path == "" {
		path = "/"
	}
	return (&http.Cookie{
		Name:     h.csrfCookieName(),
		Value:    value,
		Path:     path,
		Domain:   c.Domain,
		MaxAge:   maxAge,
		Secure:   c.Secure,
		HttpOnly: false,
		SameSite: http.SameSiteLaxMode,
	}).String()
}

func (h *handler) refreshCookieMaxAge() int {
	ttl := h.cfg.RefreshTTL
	if ttl <= 0 {
		ttl = 168 * time.Hour
	}
	return int(ttl.Seconds())
}

func (h *handler) routes() *RoutesSection {
	if h.cfg.Routes != nil {
		return h.cfg.Routes
	}
	return defaultRoutes()
}

func (h *handler) loginPath() string { return h.routes().Login }

// publicPath — пути, которые middleware не аутентифицирует и к которым не
// применяет правила: login (публичен по смыслу, A-06) и пути, объявленные
// модулями через AddPublicPath (OIDC front/back-channel logout и т.п.) —
// их вызывает провайдер без пользовательской сессии, правило /** им не
// подходит.
func (h *handler) publicPath(path string) bool {
	if path == h.loginPath() {
		return true
	}
	return IsPublicPath(path)
}

// anonymousPath — встроенные роуты, которые аутентифицируют запрос
// собственными credentials (refresh-токен, cookie/CSRF). Middleware не
// отвечает 401 на невалидный access-токен для них, но правила применяются
// (A-06): при политике default-deny доступ к ним надо разрешить явно.
func (h *handler) anonymousPath(path string) bool {
	routes := h.routes()
	switch path {
	case routes.Logout, routes.Refresh, routes.CSRF:
		return true
	}
	return false
}

func sameSite(v string) http.SameSite {
	switch strings.ToLower(v) {
	case "strict":
		return http.SameSiteStrictMode
	case "none":
		return http.SameSiteNoneMode
	case "default":
		return http.SameSiteDefaultMode
	}
	return http.SameSiteLaxMode
}

// unsafeMethod — методы, для которых требуется CSRF-защита.
func unsafeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// constantTimeEqual сравнивает строки за постоянное время.
func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// tokenUseOf возвращает claim tok ("" для токенов без него).
func tokenUseOf(claims *jwt.Claims) string {
	if claims == nil || claims.Extra == nil {
		return ""
	}
	use, _ := claims.Extra[claimTokenUse].(string)
	return use
}

// principalFromClaims переносит claims в Principal, убирая служебный tok.
func principalFromClaims(claims *jwt.Claims) *Principal {
	p := &Principal{
		Subject: claims.Subject,
		Roles:   claims.Roles,
		Scopes:  claims.Scopes,
		Expires: claims.ExpiresAt,
	}
	if len(claims.Extra) > 0 {
		extra := make(map[string]any, len(claims.Extra))
		for k, v := range claims.Extra {
			if k == claimTokenUse {
				continue
			}
			extra[k] = v
		}
		if len(extra) > 0 {
			p.Extra = extra
		}
	}
	return p
}

func writeAuthError(w http.ResponseWriter, err error) {
	var we *web.Error
	if errors.As(err, &we) {
		web.WriteError(w, nil, we)
		return
	}
	web.WriteError(w, nil, web.Unauthorized(err.Error()))
}
