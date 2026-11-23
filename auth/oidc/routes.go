package oidc

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/web"
)

// Controller — встроенные OIDC-роуты: login, callback, logout.
type Controller struct {
	svc     *Service
	cfg     *Section
	authCfg *auth.Section
	store   auth.Store

	// states — серверные записи login-попыток (O-06). Cookie несёт только id,
	// nonce и code_verifier остаются на сервере; Take одноразовый.
	states StateStore
	// replay — jti уже принятых logout_token'ов (O-05).
	replay *logoutReplay
}

// NewController создаёт контроллер OIDC с процессным MemoryStateStore.
func NewController(svc *Service, cfg *Section, authCfg *auth.Section, store auth.Store) *Controller {
	return NewControllerWithStateStore(svc, cfg, authCfg, store, nil)
}

// NewControllerWithStateStore — как NewController, но с явным StateStore
// (например, Redis-драйвером приложения). nil — процессный MemoryStateStore.
func NewControllerWithStateStore(svc *Service, cfg *Section, authCfg *auth.Section, store auth.Store, states StateStore) *Controller {
	if states == nil {
		states = NewMemoryStateStore()
	}
	return &Controller{
		svc:     svc,
		cfg:     normalize(cfg),
		authCfg: authCfg,
		store:   store,
		states:  states,
		replay:  newLogoutReplay(),
	}
}

// Routes регистрирует OIDC-роуты, если включён login.
func (c *Controller) Routes(r *web.Router) {
	if c.cfg.Login {
		r.GET(c.cfg.Routes.Login, c.login)
		r.GET(c.cfg.Routes.Callback, c.callback)
		r.GET(c.cfg.Routes.Logout, c.logout)
		r.POST(c.cfg.Routes.Logout, c.logout)

		// O-04: вход и выход — точки, до которых пользователь ещё (или уже) не
		// аутентифицирован. Под правилом /** → Authenticated они должны
		// оставаться доступными, иначе вход/выход невозможны.
		registerPublicPath(r, http.MethodGet, c.cfg.Routes.Login)
		registerPublicPath(r, http.MethodGet, c.cfg.Routes.Callback)
		registerPublicPath(r, http.MethodGet, c.cfg.Routes.Logout)
		registerPublicPath(r, http.MethodPost, c.cfg.Routes.Logout)
	}
	c.logoutRoutes(r)
}

// registerPublicPath помечает зарегистрированный маршрут публичным для
// auth-правил. Итоговый шаблон берётся у роутера: при base_path он отличается
// от path (например, /api/auth/oidc/backchannel-logout). Ищется последний
// подходящий маршрут — это только что зарегистрированный.
func registerPublicPath(r *web.Router, method, path string) {
	routes := r.Routes()
	for i := len(routes) - 1; i >= 0; i-- {
		rt := routes[i]
		if rt.Method != method {
			continue
		}
		if rt.Pattern == path || strings.HasSuffix(rt.Pattern, path) {
			auth.AddPublicPath(rt.Pattern)
			return
		}
	}
	auth.AddPublicPath(path)
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (c *Controller) stateCookie(value string, maxAge int) string {
	return (&http.Cookie{
		Name:     c.cfg.StateCookie,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   c.cfg.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	}).String()
}

// expireStateCookie гасит state-cookie. Вызывается через defer в callback,
// поэтому cookie удаляется на всех путях, включая ошибки: заголовки writer'а
// сохраняются и в ответе об ошибке.
func (c *Controller) expireStateCookie(ctx context.Context) {
	w := web.Response(ctx)
	if w == nil {
		return
	}
	w.Header().Add("Set-Cookie", c.stateCookie("", -1))
}

// login перенаправляет в провайдера (Authorization Code + PKCE + nonce).
//
// В cookie уходит только идентификатор серверной записи: nonce и
// code_verifier остаются на сервере, поэтому подделанная cookie не позволяет
// завершить вход.
func (c *Controller) login(ctx context.Context) (web.ResponseBody, error) {
	id, err := randomToken()
	if err != nil {
		return web.ResponseBody{}, err
	}
	nonce, err := randomToken()
	if err != nil {
		return web.ResponseBody{}, err
	}
	verifier := oauth2.GenerateVerifier()

	if err := c.states.Put(ctx, id, State{
		Nonce:     nonce,
		Verifier:  verifier,
		CreatedAt: time.Now(),
	}, StateTTL); err != nil {
		return web.ResponseBody{}, web.StatusError(http.StatusInternalServerError, "oidc: cannot store login state")
	}

	authURL := c.svc.p.oauth2.AuthCodeURL(id,
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("nonce", nonce),
	)

	h := http.Header{}
	h.Set("Location", authURL)
	h.Set("Set-Cookie", c.stateCookie(id, int(StateTTL.Seconds())))
	h.Set("Cache-Control", "no-store")
	return web.ResponseBody{Status: http.StatusFound, Headers: h}, nil
}

// callback обменивает code на токены, проверяет ID token и создаёт сессию.
func (c *Controller) callback(ctx context.Context) (web.ResponseBody, error) {
	req := web.Request(ctx)
	if req == nil {
		return web.ResponseBody{}, errors.New("oidc: request is not available")
	}
	// O-06/G-01: state одноразовый, cookie гасится на всех путях callback.
	defer c.expireStateCookie(ctx)

	ck, err := req.Cookie(c.cfg.StateCookie)
	if err != nil || ck.Value == "" {
		return web.ResponseBody{}, web.BadRequest("oidc: state cookie is missing")
	}
	q := req.URL.Query()
	if subtle.ConstantTimeCompare([]byte(ck.Value), []byte(q.Get("state"))) != 1 {
		return web.ResponseBody{}, web.BadRequest("oidc: state mismatch")
	}

	// Запись удаляется здесь же: даже если обмен code→token упадёт, повторный
	// callback с той же cookie уже не пройдёт.
	st, err := c.states.Take(ctx, ck.Value)
	if err != nil {
		return web.ResponseBody{}, web.BadRequest("oidc: state is unknown or expired")
	}
	if !st.CreatedAt.IsZero() && time.Since(st.CreatedAt) > StateTTL {
		return web.ResponseBody{}, web.BadRequest("oidc: state is expired")
	}

	if e := q.Get("error"); e != "" {
		// Текст ошибки провайдера клиенту не отражаем.
		return web.ResponseBody{}, web.Unauthorized("oidc: authorization failed")
	}
	code := q.Get("code")
	if code == "" {
		return web.ResponseBody{}, web.BadRequest("oidc: code is missing")
	}

	// O-03: обмен code→token идёт клиентом провайдера (с таймаутом из
	// flecta.oidc.http_timeout), а не http.DefaultClient без таймаута.
	exchangeCtx := context.WithValue(ctx, oauth2.HTTPClient, c.svc.p.http)
	token, err := c.svc.p.oauth2.Exchange(exchangeCtx, code, oauth2.VerifierOption(st.Verifier))
	if err != nil {
		return web.ResponseBody{}, web.Unauthorized("oidc: code exchange failed")
	}
	rawID, _ := token.Extra("id_token").(string)
	if rawID == "" {
		return web.ResponseBody{}, web.Unauthorized("oidc: provider returned no id_token")
	}

	idToken, err := c.svc.p.verifier.Verify(ctx, rawID)
	if err != nil {
		return web.ResponseBody{}, web.Unauthorized("oidc: invalid id_token")
	}
	if st.Nonce != "" && idToken.Nonce != st.Nonce {
		return web.ResponseBody{}, web.Unauthorized("oidc: nonce mismatch")
	}

	var claims claimMap
	if err := idToken.Claims(&claims); err != nil {
		return web.ResponseBody{}, web.Unauthorized("oidc: cannot read id_token claims")
	}

	p := auth.NewPrincipal(idToken.Subject)
	p.Roles = rolesFromClaims(claims, c.cfg.RolesClaim)
	p.Scopes = scopesFromClaims(claims, c.cfg.ScopesClaim)
	p.Extra = map[string]any(claims)

	exp := idToken.Expiry
	if exp.IsZero() {
		exp = time.Now().Add(c.cfg.SessionTTL)
	}
	p.Expires = exp

	sid, err := auth.NewSessionID()
	if err != nil {
		return web.ResponseBody{}, err
	}
	if err := c.store.Put(ctx, sid, &auth.Session{
		Subject: p.Subject,
		Roles:   p.Roles,
		Scopes:  p.Scopes,
		Expires: exp,
	}); err != nil {
		return web.ResponseBody{}, web.StatusError(http.StatusInternalServerError, "oidc: cannot create session")
	}

	ttl := int(time.Until(exp).Seconds())
	if ttl <= 0 {
		ttl = int(c.cfg.SessionTTL.Seconds())
	}

	h := http.Header{}
	h.Set("Location", c.cfg.AfterLogin)
	h.Set("Cache-Control", "no-store")
	h.Add("Set-Cookie", auth.SessionCookie(c.authCfg, sid, ttl))
	return web.ResponseBody{Status: http.StatusFound, Headers: h}, nil
}

// logout удаляет сессию и, если провайдер умеет, уводит на end_session.
func (c *Controller) logout(ctx context.Context) (web.ResponseBody, error) {
	req := web.Request(ctx)
	if req != nil {
		if ck, err := req.Cookie(auth.CookieName(c.authCfg)); err == nil {
			_ = c.store.Delete(ctx, ck.Value)
		}
	}

	h := http.Header{}
	h.Set("Set-Cookie", auth.SessionCookie(c.authCfg, "", -1))
	h.Set("Cache-Control", "no-store")

	if endSession := c.svc.p.endSessionURL; endSession != "" {
		if u, err := url.Parse(endSession); err == nil {
			q := u.Query()
			if c.cfg.AfterLogin != "" {
				q.Set("post_logout_redirect_uri", c.cfg.AfterLogin)
			}
			u.RawQuery = q.Encode()
			h.Set("Location", u.String())
			return web.ResponseBody{Status: http.StatusFound, Headers: h}, nil
		}
	}
	return web.ResponseBody{Status: http.StatusNoContent, Headers: h}, nil
}
