package auth

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/auth/password"
	"github.com/baibeicha/flecta/web"
)

// Controller — встроенные auth-роуты.
type Controller struct {
	cfg  *Section
	h    *handler
	enc  password.Encoder
	opts *options
}

func newController(cfg *Section, h *handler, enc password.Encoder) *Controller {
	return newControllerWithOptions(cfg, h, enc, nil)
}

func newControllerWithOptions(cfg *Section, h *handler, enc password.Encoder, opts *options) *Controller {
	return &Controller{cfg: normalize(cfg), h: h, enc: enc, opts: opts}
}

// Encoder возвращает энкодер паролей (для приложения).
func (c *Controller) Encoder() password.Encoder { return c.enc }

func defaultRoutes() *RoutesSection {
	return &RoutesSection{
		Login:   "/auth/login",
		Logout:  "/auth/logout",
		Refresh: "/auth/refresh",
		Me:      "/auth/me",
		CSRF:    "/auth/csrf",
	}
}

// Routes регистрирует встроенные роуты.
func (c *Controller) Routes(r *web.Router) {
	routes := c.cfg.Routes
	if routes == nil {
		routes = defaultRoutes()
	}

	type entry struct {
		name string
		path string
		post bool
		def  any
	}
	entries := []entry{
		{RouteLogin, routes.Login, true, c.login},
		{RouteLogout, routes.Logout, true, c.logout},
		{RouteRefresh, routes.Refresh, true, c.refresh},
		{RouteMe, routes.Me, false, c.me},
	}
	if c.h.cfg.CSRF {
		entries = append(entries, entry{RouteCSRF, routes.CSRF, false, c.csrf})
	}

	for _, item := range entries {
		if item.path == "" {
			continue
		}
		if c.opts != nil && c.opts.disabled[item.name] {
			continue
		}
		h := item.def
		if c.opts != nil {
			if o, ok := c.opts.overrides[item.name]; ok {
				h = o
			}
		}
		if item.post {
			r.POST(item.path, h)
			continue
		}
		r.GET(item.path, h)
	}
}

type loginIn struct {
	Body Credentials `body:""`
}

// refreshIn — тело /auth/refresh: явный refresh_token.
type refreshIn struct {
	Body struct {
		RefreshToken string `json:"refresh_token"`
	} `body:""`
}

type tokenResponse struct {
	Token        string `json:"token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	ExpiresIn    int    `json:"expires_in"`
}

type meResponse struct {
	Subject string    `json:"subject"`
	Roles   []string  `json:"roles,omitempty"`
	Scopes  []string  `json:"scopes,omitempty"`
	Expires time.Time `json:"expires,omitempty"`
}

type csrfResponse struct {
	Token string `json:"csrf_token"`
}

func (c *Controller) login(ctx context.Context, in *loginIn) (web.ResponseBody, error) {
	if c.opts == nil || c.opts.authenticate == nil {
		return web.ResponseBody{}, web.StatusError(http.StatusNotImplemented, "login is not configured")
	}
	p, err := c.opts.authenticate(ctx, in.Body)
	if err != nil || p == nil {
		return web.ResponseBody{}, web.Unauthorized("invalid credentials")
	}

	// Прежняя сессия из cookie инвалидируется до выдачи новой: вход не
	// должен сохранять старый sid (session fixation, A-11).
	c.h.dropOldSession(ctx)

	access, refresh, accessExp, err := c.h.issuePair(ctx, p, time.Time{})
	if err != nil {
		return web.ResponseBody{}, err
	}
	ttl := int(time.Until(accessExp).Seconds())
	if ttl < 0 {
		ttl = 0
	}
	resp := tokenResponse{
		Token:        access,
		RefreshToken: refresh,
		TokenType:    "Bearer",
		ExpiresIn:    ttl,
	}
	headers := http.Header{}
	if c.h.cookieMode() {
		headers.Add("Set-Cookie", c.h.setCookieHeader(access, ttl))
		headers.Add("Set-Cookie", c.h.refreshCookieHeader(refresh, c.h.refreshCookieMaxAge()))
	}
	return web.ResponseBody{Status: http.StatusOK, Body: resp, Headers: headers}, nil
}

func (c *Controller) logout(ctx context.Context) (web.ResponseBody, error) {
	req := web.Request(ctx)
	headers := http.Header{}
	if req != nil {
		// Access и refresh отзываются независимо. Ошибки отзыва не делают
		// logout ошибочным: операция идемпотентна, cookie всё равно чистятся.
		_ = c.h.revoke(ctx, c.h.token(req))
		_ = c.h.revoke(ctx, c.h.refreshCookieValue(req))
		_ = c.h.revoke(ctx, refreshTokenFromBody(req))

		// stateful: logout завершает все сессии субъекта, а не только
		// текущую (A-04). Требуется SubjectStore; без него остаётся
		// поведение «текущая сессия + cookie».
		if c.h.stateful() {
			if az := From(ctx); az.Authenticated() {
				if indexed, ok := c.h.store.(SubjectStore); ok {
					if err := indexed.DeleteBySubject(ctx, az.Subject()); err != nil {
						c.h.log.Warn("auth: logout could not delete all subject sessions", "error", err)
					}
				}
			}
		}
	}
	// Cookie чистятся только в включённом cookie-режиме: при
	// cookie.enabled=false приложение их не ставило (A-02).
	if c.h.cookieMode() {
		headers.Add("Set-Cookie", c.h.setCookieHeader("", -1))
		headers.Add("Set-Cookie", c.h.refreshCookieHeader("", -1))
	}
	return web.ResponseBody{Status: http.StatusNoContent, Headers: headers}, nil
}

// refreshTokenFromBody мягко читает refresh_token из тела logout: тело
// необязательно и может быть не-JSON (logout не должен падать из-за него).
func refreshTokenFromBody(r *http.Request) string {
	if r.Body == nil || r.ContentLength == 0 {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		return ""
	}
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := jsonv2.Unmarshal(data, &body); err != nil {
		return ""
	}
	return strings.TrimSpace(body.RefreshToken)
}

func (c *Controller) refresh(ctx context.Context, in *refreshIn) (web.ResponseBody, error) {
	req := web.Request(ctx)
	if req == nil {
		return web.ResponseBody{}, web.Unauthorized("missing request")
	}
	token := c.h.refreshToken(req, in.Body.RefreshToken)
	if token == "" {
		return web.ResponseBody{}, web.Unauthorized("missing refresh token")
	}

	p, created, err := c.refreshPrincipal(ctx, token)
	if err != nil {
		return web.ResponseBody{}, err
	}

	// Ротация: старый refresh отзывается до выдачи новой пары, поэтому
	// повторное использование старого токена будет отклонено.
	if err := c.h.revoke(ctx, token); err != nil {
		return web.ResponseBody{}, web.StatusError(http.StatusInternalServerError, "token rotation failed")
	}
	// В stateful старая access-сессия, предъявленная в том же запросе,
	// тоже инвалидируется — сессия действительно ротируется.
	if c.h.stateful() {
		_ = c.h.revoke(ctx, c.h.cookieToken(req))
	}

	// created переносит начало цепочки сессий: абсолютный срок
	// (AbsoluteTTL) не продлевается ротацией (A-11).
	access, refresh, accessExp, err := c.h.issuePair(ctx, p, created)
	if err != nil {
		return web.ResponseBody{}, err
	}
	ttl := int(time.Until(accessExp).Seconds())
	if ttl < 0 {
		ttl = 0
	}
	resp := tokenResponse{
		Token:        access,
		RefreshToken: refresh,
		TokenType:    "Bearer",
		ExpiresIn:    ttl,
	}
	headers := http.Header{}
	if c.h.cookieMode() {
		headers.Add("Set-Cookie", c.h.setCookieHeader(access, ttl))
		headers.Add("Set-Cookie", c.h.refreshCookieHeader(refresh, c.h.refreshCookieMaxAge()))
	}
	return web.ResponseBody{Status: http.StatusOK, Body: resp, Headers: headers}, nil
}

// refreshPrincipal проверяет refresh-токен и возвращает субъекта и начало
// цепочки сессий (created). Access-токен (stateless tok=access / stateful
// сессия без флага Refresh) отклоняется; цепочка, пережившая AbsoluteTTL,
// отклоняется с удалением сессии (A-11).
func (c *Controller) refreshPrincipal(ctx context.Context, token string) (*Principal, time.Time, error) {
	now := time.Now()
	if c.h.stateful() {
		sess, ok := c.h.store.Get(ctx, token)
		if !ok || sess == nil {
			return nil, time.Time{}, web.Unauthorized("invalid refresh token")
		}
		if !sess.Refresh {
			return nil, time.Time{}, web.Unauthorized("access token cannot be used for refresh")
		}
		if c.h.absoluteExpired(sess.Created, now) {
			_ = c.h.store.Delete(ctx, token)
			return nil, time.Time{}, web.Unauthorized("refresh token expired")
		}
		p := &Principal{Subject: sess.Subject, Roles: sess.Roles, Scopes: sess.Scopes, Expires: sess.Expires}
		return p, sess.Created, nil
	}

	claims, err := c.h.signer.Verify(token)
	if err != nil {
		return nil, time.Time{}, web.Unauthorized("invalid refresh token")
	}
	if err := claims.Validate(now, c.h.cfg.Issuer, 0, c.h.cfg.Audience); err != nil {
		return nil, time.Time{}, web.Unauthorized("refresh token expired")
	}
	if tokenUseOf(claims) != tokenUseRefresh {
		return nil, time.Time{}, web.Unauthorized("access token cannot be used for refresh")
	}
	if err := c.h.ensureNotRevoked(ctx, claims.ID); err != nil {
		return nil, time.Time{}, err
	}
	created := sessionStart(claims)
	if c.h.absoluteExpired(created, now) {
		return nil, time.Time{}, web.Unauthorized("refresh token expired")
	}
	return principalFromClaims(claims), created, nil
}

// csrf выдаёт double-submit токен: cookie csrf_token (читается из JS) и
// значение в JSON для заголовка X-CSRF-Token.
func (c *Controller) csrf(_ context.Context) (web.ResponseBody, error) {
	if !c.h.cfg.CSRF {
		return web.ResponseBody{}, web.NotFound("csrf is not enabled")
	}
	token, err := newSessionID()
	if err != nil {
		return web.ResponseBody{}, err
	}
	ttl := int(c.h.cfg.TTL.Seconds())
	if ttl <= 0 {
		ttl = int((15 * time.Minute).Seconds())
	}
	headers := http.Header{}
	headers.Set("Cache-Control", "no-store")
	headers.Add("Set-Cookie", c.h.csrfCookieHeader(token, ttl))
	return web.ResponseBody{
		Status:  http.StatusOK,
		Body:    csrfResponse{Token: token},
		Headers: headers,
	}, nil
}

func (c *Controller) me(ctx context.Context) (*meResponse, error) {
	az := From(ctx)
	if !az.Authenticated() {
		return nil, web.Unauthorized("authentication required")
	}
	p := az.Principal()
	return &meResponse{
		Subject: p.Subject,
		Roles:   p.Roles,
		Scopes:  p.Scopes,
		Expires: p.Expires,
	}, nil
}
