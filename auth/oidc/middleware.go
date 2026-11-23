package oidc

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/auth/oidc/dpop"
	"github.com/baibeicha/flecta/web"
)

// Service — resource server: валидирует access-токены провайдера и
// заполняет scoped-авторизацию flecta/auth.
type Service struct {
	p       *Provider
	cfg     *Section
	authCfg *auth.Section
	store   auth.Store
	dpop    *dpop.Verifier

	// introspection — кэш «токен → claims» с TTL (O-08), чтобы валидный
	// трафик не превращался в усиление нагрузки на IdP.
	introspection *introspectionCache
}

// NewService создаёт сервис. Для login-режима требуется stateful auth.
func NewService(p *Provider, cfg *Section, authCfg *auth.Section, store auth.Store) (*Service, error) {
	if p == nil || cfg == nil {
		return nil, errors.New("oidc: provider is not configured")
	}
	// Та же проверка, что в NewProvider: Service можно собрать и с другой
	// секцией, чем та, с которой создан Provider.
	if err := validateSection(cfg); err != nil {
		return nil, err
	}
	cfg = normalize(cfg)
	if cfg.DPoP && authCfg != nil && authCfg.Store != nil && authCfg.Store.Type == "redis" &&
		!dpop.ReplayStoreConfigured() && !cfg.AllowInMemoryReplay {
		return nil, ErrReplayStoreRequired
	}
	if cfg.Login && !authModeValid(authCfg) {
		return nil, errors.New("oidc: login requires flecta.auth.mode=stateful")
	}
	s := &Service{p: p, cfg: cfg, authCfg: authCfg, store: store, introspection: newIntrospectionCache()}
	if cfg.DPoP {
		s.dpop = dpop.NewVerifier()
	}
	return s, nil
}

// MiddlewarePriority ставит OIDC раньше CORS/rate limit/auth.
func (s *Service) MiddlewarePriority() int { return 5 }

// Middleware проверяет Bearer-токен провайдера.
func (s *Service) Middleware() web.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !s.cfg.ResourceServer {
				next.ServeHTTP(w, r)
				return
			}
			scheme, token := authScheme(r)
			if token == "" {
				next.ServeHTTP(w, r)
				return
			}

			var (
				jkt string
				err error
			)
			if s.cfg.DPoP {
				if !strings.EqualFold(scheme, "dpop") {
					web.WriteError(w, r, web.Unauthorized("dpop proof is required"))
					return
				}
				proof := r.Header.Get("DPoP")
				if proof == "" {
					web.WriteError(w, r, web.Unauthorized("dpop proof is required"))
					return
				}
				jkt, err = s.dpop.VerifyWithTokenContext(r.Context(), r.Method, s.requestURL(r), proof, token)
				if err != nil {
					web.WriteError(w, r, web.Unauthorized("invalid dpop proof: "+err.Error()))
					return
				}
			}

			claims, err := s.validate(r.Context(), token)
			if err != nil {
				web.WriteError(w, r, web.Unauthorized("invalid token"))
				return
			}
			if s.cfg.DPoP {
				if err := s.dpop.VerifyAccessTokenBinding(jkt, map[string]any(claims)); err != nil {
					web.WriteError(w, r, web.Unauthorized("token is not bound to dpop key"))
					return
				}
			}
			p, exp, err := s.principal(claims, time.Now())
			if err != nil {
				web.WriteError(w, r, web.Unauthorized("invalid token"))
				return
			}
			if err := auth.Set(r.Context(), p, token, exp); err != nil {
				web.WriteError(w, r, web.StatusError(http.StatusInternalServerError, "auth subsystem is not initialized"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func authScheme(r *http.Request) (string, string) {
	h := r.Header.Get("Authorization")
	if h == "" {
		return "", ""
	}
	scheme, rest, ok := strings.Cut(h, " ")
	if !ok {
		return "", ""
	}
	return strings.ToLower(scheme), strings.TrimSpace(rest)
}

// requestURL строит абсолютный URL запроса для проверки htu DPoP-proof (D-02).
//
// Источник — только сконфигурированный Section.PublicURL. Host и
// X-Forwarded-Proto контролирует клиент (в том числе за прокси), поэтому
// строить из них htu нельзя: иначе проверка привязки proof к URL становится
// управляемой. Обязательность public_url при dpop=true проверяет
// validateSection.
func (s *Service) requestURL(r *http.Request) string {
	base := strings.TrimRight(s.cfg.PublicURL, "/")
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	return base + path
}

func bearerToken(r *http.Request) string {
	scheme, token := authScheme(r)
	if scheme != "bearer" {
		return ""
	}
	return token
}

func (s *Service) validate(ctx context.Context, token string) (claimMap, error) {
	if s.p.keyset != nil {
		payload, err := s.p.keyset.VerifySignature(ctx, token)
		if err == nil {
			var claims claimMap
			if err := jsonv2.Unmarshal(payload, &claims); err != nil {
				return nil, err
			}
			if iss, _ := claims["iss"].(string); iss != s.cfg.Issuer {
				return nil, errors.New("issuer mismatch")
			}
			if !audienceMatches(claims["aud"], s.cfg.Audience) {
				return nil, errors.New("audience mismatch")
			}
			// O-02: ID-токен с совпавшим aud — не access-токен.
			if err := tokenTypeError(claims, s.cfg.AccessTokenTypes, s.cfg.ClientID); err != nil {
				return nil, err
			}
			if _, err := expiryFromClaims(claims, time.Now()); err != nil {
				return nil, err
			}
			return claims, nil
		}
	}

	if s.cfg.Introspection {
		claims, err := s.introspect(ctx, token)
		if err != nil {
			return nil, err
		}
		if err := tokenTypeError(claims, s.cfg.AccessTokenTypes, s.cfg.ClientID); err != nil {
			return nil, err
		}
		return claims, nil
	}
	return nil, errors.New("token cannot be validated")
}

func (s *Service) introspect(ctx context.Context, token string) (claimMap, error) {
	if claims, active, found := s.introspection.lookup(token); found {
		if !active {
			return nil, errors.New("token is not active")
		}
		return claims, nil
	}
	if s.p.introspectionURL == "" {
		return nil, errors.New("introspection endpoint is not advertised")
	}
	form := url.Values{"token": {token}, "token_type_hint": {"access_token"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.p.introspectionURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(s.cfg.ClientID, s.cfg.ClientSecret.Reveal())

	resp, err := s.p.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("introspection failed: " + resp.Status)
	}
	var claims claimMap
	if err := jsonv2.Unmarshal(body, &claims); err != nil {
		return nil, err
	}
	if active, _ := claims["active"].(bool); !active {
		// Negative-cache: неактивный токен не должен долбить IdP на каждый
		// запрос, но отказ живёт короче положительного ответа.
		s.introspection.store(token, nil, false, introspectionNegativeTTL)
		return nil, errors.New("token is not active")
	}

	// TTL кэша — min(exp токена, introspectionCacheTTL): просроченный токен
	// из кэша не должен приниматься.
	ttl := introspectionCacheTTL
	exp, expErr := expiryFromClaims(claims, time.Now())
	if expErr != nil {
		// Токен уже истёк или ещё не вступил в силу — не кэшируем.
		ttl = 0
	} else if !exp.IsZero() {
		if left := time.Until(exp); left < ttl {
			ttl = left
		}
	}
	s.introspection.store(token, claims, true, ttl)
	return cloneClaims(claims), nil
}

func (s *Service) principal(claims claimMap, now time.Time) (*auth.Principal, time.Time, error) {
	sub, _ := claims["sub"].(string)
	if sub == "" {
		return nil, time.Time{}, errors.New("token has no subject")
	}
	exp, err := expiryFromClaims(claims, now)
	if err != nil {
		return nil, time.Time{}, err
	}
	p := auth.NewPrincipal(sub)
	p.Roles = rolesFromClaims(claims, s.cfg.RolesClaim)
	p.Scopes = scopesFromClaims(claims, s.cfg.ScopesClaim)
	p.Extra = map[string]any(claims)
	p.Expires = exp
	return p, exp, nil
}
