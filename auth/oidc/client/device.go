package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	// deviceGrantType — grant_type опроса token endpoint в device flow
	// (RFC 8628).
	deviceGrantType = "urn:ietf:params:oauth:grant-type:device_code"

	// defaultDeviceInterval — интервал опроса, если сервер его не прислал.
	defaultDeviceInterval = 5 * time.Second

	// defaultDeviceExpiresIn — время жизни device code, если сервер его не
	// прислал.
	defaultDeviceExpiresIn = 10 * time.Minute

	// slowDownStep — на сколько увеличивается интервал опроса по требованию
	// slow_down (RFC 8628 §3.5).
	slowDownStep = 5 * time.Second

	// maxTokenBody — предел размера читаемого ответа token endpoint.
	maxTokenBody = 1 << 20
)

// Ошибки device flow.
var (
	// ErrNoDeviceCode возвращается, когда ответ device_authorization_endpoint
	// не содержит device_code.
	ErrNoDeviceCode = errors.New("oidc/client: device authorization response has no device_code")
)

// DeviceCode — ответ device_authorization_endpoint (RFC 8628 §3.2).
type DeviceCode struct {
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresIn               time.Duration
	Interval                time.Duration
}

// deviceAuthorizationResponse — JSON-ответ device_authorization_endpoint.
//
// expires_in и interval по RFC заданы в секундах; доли секунды принимаем,
// чтобы серверы (и тесты) могли задавать интервал меньше секунды.
type deviceAuthorizationResponse struct {
	DeviceCode              string  `json:"device_code"`
	UserCode                string  `json:"user_code"`
	VerificationURI         string  `json:"verification_uri"`
	VerificationURIComplete string  `json:"verification_uri_complete"`
	ExpiresIn               float64 `json:"expires_in"`
	Interval                float64 `json:"interval"`

	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// DeviceAuthorization запускает device authorization grant: запрашивает у
// device_authorization_endpoint коды и адрес подтверждения.
//
// scope берётся из Config.DeviceScopes, а если он пуст — из Config.Scopes.
// Клиент аутентифицируется basic-аутентификацией, когда задан client_secret.
func (c *Clients) DeviceAuthorization(ctx context.Context, name string) (*DeviceCode, error) {
	cl, err := c.lookup(name)
	if err != nil {
		return nil, err
	}

	endpoint, err := c.deviceEndpoint(ctx, cl.issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc/client: device authorization for client %q: %w", name, err)
	}

	form := url.Values{"client_id": {cl.conf.ClientID}}
	if scopes := cl.deviceScope(); len(scopes) > 0 {
		form.Set("scope", strings.Join(scopes, " "))
	}

	status, body, err := c.postForm(ctx, endpoint, form, cl)
	if err != nil {
		return nil, fmt.Errorf("oidc/client: device authorization for client %q: %w", name, err)
	}

	resp, err := decodeDeviceAuthorization(status, body)
	if err != nil {
		return nil, fmt.Errorf("oidc/client: device authorization for client %q: %w", name, err)
	}
	if resp.DeviceCode == "" {
		return nil, fmt.Errorf("oidc/client: device authorization for client %q: %w", name, ErrNoDeviceCode)
	}

	dc := &DeviceCode{
		DeviceCode:              resp.DeviceCode,
		UserCode:                resp.UserCode,
		VerificationURI:         resp.VerificationURI,
		VerificationURIComplete: resp.VerificationURIComplete,
		ExpiresIn:               secondsDuration(resp.ExpiresIn),
		Interval:                secondsDuration(resp.Interval),
	}
	if dc.ExpiresIn <= 0 {
		dc.ExpiresIn = defaultDeviceExpiresIn
	}
	if dc.Interval <= 0 {
		dc.Interval = defaultDeviceInterval
	}
	return dc, nil
}

// WaitForToken опрашивает token endpoint, пока пользователь не подтвердит
// device code или не истечёт его срок.
//
// Интервал опроса — dc.Interval, при slow_down он увеличивается на 5s.
// authorization_pending продолжает опрос, access_denied и expired_token
// возвращают ошибку. Общий дедлайн задаётся dc.ExpiresIn и контекстом;
// ожидание между запросами прерывается отменой контекста.
func (c *Clients) WaitForToken(ctx context.Context, name string, dc *DeviceCode) (*oauth2.Token, error) {
	cl, err := c.lookup(name)
	if err != nil {
		return nil, err
	}
	if dc == nil || dc.DeviceCode == "" {
		return nil, fmt.Errorf("oidc/client: device token for client %q: %w", name, ErrNoDeviceCode)
	}

	interval := dc.Interval
	if interval <= 0 {
		interval = defaultDeviceInterval
	}
	expiresIn := dc.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = defaultDeviceExpiresIn
	}

	pollCtx, cancel := context.WithTimeout(ctx, expiresIn)
	defer cancel()

	form := url.Values{
		"grant_type":  {deviceGrantType},
		"device_code": {dc.DeviceCode},
		"client_id":   {cl.conf.ClientID},
	}

	for {
		// Ждём интервал таймером, а не Sleep: отмена контекста должна
		// возвращать управление сразу.
		if err := waitInterval(pollCtx, interval); err != nil {
			return nil, fmt.Errorf("oidc/client: device token for client %q: %w", name, err)
		}

		tok, err := c.requestToken(pollCtx, cl.conf.TokenURL, form, cl)
		if err == nil {
			return tok, nil
		}

		var oe *oauthError
		if !errors.As(err, &oe) {
			return nil, fmt.Errorf("oidc/client: device token for client %q: %w", name, err)
		}
		switch oe.code {
		case "authorization_pending":
			continue
		case "slow_down":
			interval += slowDownStep
			continue
		}
		return nil, fmt.Errorf("oidc/client: device token for client %q: %w", name, oe)
	}
}

// deviceScope возвращает scope для device flow: DeviceScopes, иначе Scopes.
func (cl *clientEntry) deviceScope() []string {
	if len(cl.deviceScopes) > 0 {
		return cl.deviceScopes
	}
	return cl.conf.Scopes
}

// waitInterval ждёт d или отмены контекста.
func waitInterval(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// decodeDeviceAuthorization разбирает ответ device_authorization_endpoint.
func decodeDeviceAuthorization(status int, body []byte) (*deviceAuthorizationResponse, error) {
	var resp deviceAuthorizationResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("decode response (status %d): %w", status, err)
	}
	if resp.Error != "" {
		return nil, &oauthError{code: resp.Error, description: resp.ErrorDescription, status: status}
	}
	if status < 200 || status > 299 {
		return nil, fmt.Errorf("device authorization endpoint status %d", status)
	}
	return &resp, nil
}

// postForm выполняет POST application/x-www-form-urlencoded на endpoint.
//
// Basic-аутентификация добавляется, если у клиента задан client_secret.
// Возвращаются HTTP-статус и тело ответа.
func (c *Clients) postForm(ctx context.Context, endpoint string, form url.Values, cl *clientEntry) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if cl.conf.ClientSecret != "" {
		req.SetBasicAuth(cl.conf.ClientID, cl.conf.ClientSecret)
	}
	if err := c.addDPoP(ctx, req, endpoint); err != nil {
		return 0, nil, err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenBody))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, body, nil
}

// tokenResponse — ответ token endpoint (RFC 6749 §5.1 и §5.2).
type tokenResponse struct {
	AccessToken      string  `json:"access_token"`
	TokenType        string  `json:"token_type"`
	RefreshToken     string  `json:"refresh_token"`
	ExpiresIn        float64 `json:"expires_in"`
	Scope            string  `json:"scope"`
	Error            string  `json:"error"`
	ErrorDescription string  `json:"error_description"`
}

// oauthError — ошибка OAuth2 из ответа сервера.
type oauthError struct {
	code        string
	description string
	status      int
}

// Error описывает ошибку: код, описание и HTTP-статус.
func (e *oauthError) Error() string {
	msg := e.code
	if e.description != "" {
		msg += ": " + e.description
	}
	if e.status != 0 {
		msg += fmt.Sprintf(" (HTTP %d)", e.status)
	}
	return msg
}

// requestToken отправляет form-запрос на token endpoint и разбирает ответ.
func (c *Clients) requestToken(ctx context.Context, endpoint string, form url.Values, cl *clientEntry) (*oauth2.Token, error) {
	status, body, err := c.postForm(ctx, endpoint, form, cl)
	if err != nil {
		return nil, err
	}
	return c.decodeTokenResponse(status, body)
}

// decodeTokenResponse разбирает ответ token endpoint в oauth2.Token.
func (c *Clients) decodeTokenResponse(status int, body []byte) (*oauth2.Token, error) {
	var resp tokenResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("decode token response (status %d): %w", status, err)
	}
	if resp.Error != "" {
		return nil, &oauthError{code: resp.Error, description: resp.ErrorDescription, status: status}
	}
	if status < 200 || status > 299 {
		return nil, fmt.Errorf("token endpoint status %d", status)
	}
	if resp.AccessToken == "" {
		return nil, errors.New("token response has no access_token")
	}

	tok := &oauth2.Token{
		AccessToken:  resp.AccessToken,
		TokenType:    resp.TokenType,
		RefreshToken: resp.RefreshToken,
	}
	if resp.ExpiresIn > 0 {
		tok.Expiry = c.currentTime().Add(secondsDuration(resp.ExpiresIn))
	}
	return tok, nil
}

// secondsDuration переводит секунды из JSON в Duration.
func secondsDuration(seconds float64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds * float64(time.Second))
}
