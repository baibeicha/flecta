package oidc

import (
	"context"
	"errors"
	"net/http"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/web"
)

const (
	backchannelEvent = "http://schemas.openid.net/event/backchannel-logout"

	// logoutTokenMaxAge — допустимый возраст logout_token по iat (в обе
	// стороны: часы IdP и сервиса могут расходиться).
	logoutTokenMaxAge = 5 * time.Minute
)

// backChannel — OIDC Back-Channel Logout: проверяет logout_token и удаляет
// сессии субъекта из хранилища.
func (c *Controller) backChannel(ctx context.Context) (web.ResponseBody, error) {
	req := web.Request(ctx)
	if req == nil {
		return web.ResponseBody{}, errors.New("oidc: request is not available")
	}
	if err := req.ParseForm(); err != nil {
		return web.ResponseBody{}, web.BadRequest("oidc: invalid form")
	}
	raw := req.PostForm.Get("logout_token")
	if raw == "" {
		raw = req.Form.Get("logout_token")
	}
	if raw == "" {
		return web.ResponseBody{}, web.BadRequest("oidc: logout_token is required")
	}

	claims, err := c.verifyLogoutToken(ctx, raw)
	if err != nil {
		return web.ResponseBody{}, web.BadRequest("oidc: invalid logout_token")
	}

	subject, _ := claims["sub"].(string)
	if subject != "" {
		indexed, ok := c.store.(auth.SubjectStore)
		if !ok {
			return web.ResponseBody{}, web.StatusError(http.StatusNotImplemented, "oidc: store does not support back-channel logout")
		}
		if err := indexed.DeleteBySubject(ctx, subject); err != nil {
			return web.ResponseBody{}, web.StatusError(http.StatusInternalServerError, "oidc: cannot delete sessions")
		}
	}
	return web.ResponseBody{Status: http.StatusOK}, nil
}

func (c *Controller) verifyLogoutToken(ctx context.Context, raw string) (claimMap, error) {
	if c.svc.p.keyset == nil {
		return nil, errors.New("no keyset")
	}
	payload, err := c.svc.p.keyset.VerifySignature(ctx, raw)
	if err != nil {
		return nil, err
	}
	var claims claimMap
	if err := jsonv2.Unmarshal(payload, &claims); err != nil {
		return nil, err
	}

	if iss, _ := claims["iss"].(string); iss != c.cfg.Issuer {
		return nil, errors.New("issuer mismatch")
	}
	if !audienceMatches(claims["aud"], c.cfg.ClientID) {
		return nil, errors.New("audience mismatch")
	}
	if _, ok := claims["nonce"]; ok {
		return nil, errors.New("nonce must not be present in logout token")
	}
	events, ok := claims["events"].(map[string]any)
	if !ok {
		return nil, errors.New("events claim is missing")
	}
	if _, ok := events[backchannelEvent]; !ok {
		return nil, errors.New("backchannel-logout event is missing")
	}
	if _, err := expiryFromClaims(claims, time.Now()); err != nil {
		return nil, err
	}

	// O-05: iat обязателен. Без него окно свежести пропускалось бы и старый
	// logout_token можно было переигрывать бесконечно.
	issuedAt, err := logoutTokenIssuedAt(claims)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if skew := now.Sub(issuedAt); skew > logoutTokenMaxAge || skew < -logoutTokenMaxAge {
		return nil, errors.New("logout token is too old")
	}

	// O-05: jti обязателен и одноразовый — повтор токена отклоняется
	// replay-кэшем на logoutReplayTTL.
	jti, _ := claims["jti"].(string)
	if jti == "" {
		return nil, errors.New("jti claim is missing")
	}
	if len(jti) > maxLogoutJTI {
		return nil, errors.New("jti claim is too long")
	}

	sub, _ := claims["sub"].(string)
	sid, _ := claims["sid"].(string)
	if sub == "" && sid == "" {
		return nil, errors.New("sub or sid is required")
	}

	if !c.replay.Remember(jti) {
		return nil, errors.New("logout token replay detected")
	}
	return claims, nil
}

// logoutTokenIssuedAt разбирает iat logout_token: claim обязателен, значение —
// положительное число секунд Unix.
func logoutTokenIssuedAt(claims claimMap) (time.Time, error) {
	raw, ok := claims["iat"]
	if !ok {
		return time.Time{}, errors.New("iat claim is missing")
	}
	seconds := number(raw)
	if seconds <= 0 {
		return time.Time{}, errors.New("iat claim is invalid")
	}
	return time.Unix(seconds, 0), nil
}

// frontChannel — OIDC Front-Channel Logout: чистит сессию и cookie,
// возвращает пустую HTML-страницу (её грузит iframe провайдера).
func (c *Controller) frontChannel(ctx context.Context) error {
	req := web.Request(ctx)
	w := web.Response(ctx)
	if req == nil || w == nil {
		return errors.New("oidc: request is not available")
	}
	if ck, err := req.Cookie(auth.CookieName(c.authCfg)); err == nil {
		_ = c.store.Delete(ctx, ck.Value)
	}

	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Add("Set-Cookie", auth.SessionCookie(c.authCfg, "", -1))
	h.Add("Set-Cookie", c.stateCookie("", -1))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("<!doctype html><meta charset=\"utf-8\"><title>Logged out</title>Logged out"))
	return nil
}

// logoutRoutes регистрирует front/back-channel эндпоинты.
//
// O-04: оба пути вызывает провайдер без пользовательской сессии, поэтому они
// публичны для правил (auth.AddPublicPath) и защищены иначе: back-channel —
// подписью logout_token, front-channel — тем, что POST принимается только с
// cookie сессии этого браузера. GET на front-channel — 405, а не logout.
func (c *Controller) logoutRoutes(r *web.Router) {
	if c.cfg.BackChannelLogout {
		r.POST(c.cfg.Routes.BackChannel, c.backChannel)
		registerPublicPath(r, http.MethodPost, c.cfg.Routes.BackChannel)
	}
	if c.cfg.FrontChannelLogout {
		r.POST(c.cfg.Routes.FrontChannel, c.frontChannel)
		registerPublicPath(r, http.MethodPost, c.cfg.Routes.FrontChannel)
	}
}
