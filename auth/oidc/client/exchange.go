package client

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"golang.org/x/oauth2"
)

const (
	// tokenExchangeGrantType — grant_type token exchange (RFC 8693 §2.1).
	tokenExchangeGrantType = "urn:ietf:params:oauth:grant-type:token-exchange"

	// defaultSubjectTokenType — subject_token_type по умолчанию: access_token.
	defaultSubjectTokenType = "urn:ietf:params:oauth:token-type:access_token"
)

// ErrNoSubjectToken возвращается, когда Exchange вызван без subject_token.
var ErrNoSubjectToken = errors.New("oidc/client: token exchange needs subject_token")

// TokenExchange — параметры запроса token exchange (RFC 8693 §2.1).
type TokenExchange struct {
	SubjectToken       string
	SubjectTokenType   string   // по умолчанию urn:ietf:params:oauth:token-type:access_token
	Resource           string   // целевой ресурс; пусто — не передаётся
	Audience           string   // audience выдаваемого токена; пусто — не передаётся
	Scopes             []string // scope выдаваемого токена; пусто — не передаётся
	RequestedTokenType string   // тип запрашиваемого токена; пусто — не передаётся
	ActorToken         string   // токен актора; пусто — не передаётся
	ActorTokenType     string   // тип токена актора; пусто — не передаётся
}

// Exchange обменивает токен по RFC 8693 и возвращает выданный токен.
//
// Клиент аутентифицируется basic-аутентификацией, когда задан client_secret.
// Ошибки оборачиваются именем клиента.
func (c *Clients) Exchange(ctx context.Context, name string, req TokenExchange) (*oauth2.Token, error) {
	cl, err := c.lookup(name)
	if err != nil {
		return nil, err
	}
	if req.SubjectToken == "" {
		return nil, fmt.Errorf("oidc/client: token exchange for client %q: %w", name, ErrNoSubjectToken)
	}

	subjectTokenType := req.SubjectTokenType
	if subjectTokenType == "" {
		subjectTokenType = defaultSubjectTokenType
	}

	form := url.Values{
		"grant_type":         {tokenExchangeGrantType},
		"subject_token":      {req.SubjectToken},
		"subject_token_type": {subjectTokenType},
	}
	if req.Resource != "" {
		form.Set("resource", req.Resource)
	}
	if req.Audience != "" {
		form.Set("audience", req.Audience)
	}
	if len(req.Scopes) > 0 {
		form.Set("scope", strings.Join(req.Scopes, " "))
	}
	if req.RequestedTokenType != "" {
		form.Set("requested_token_type", req.RequestedTokenType)
	}
	if req.ActorToken != "" {
		form.Set("actor_token", req.ActorToken)
	}
	if req.ActorTokenType != "" {
		form.Set("actor_token_type", req.ActorTokenType)
	}

	tok, err := c.requestToken(ctx, cl.conf.TokenURL, form, cl)
	if err != nil {
		return nil, fmt.Errorf("oidc/client: token exchange for client %q: %w", name, err)
	}
	return tok, nil
}
