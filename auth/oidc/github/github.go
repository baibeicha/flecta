// Package github — вход через GitHub OAuth2 (Authorization Code flow) для flecta/auth.
//
// Пакет регистрирует секцию конфига flecta.github и встроенные роуты
// login/callback/logout. GitHub не поддерживает OIDC, поэтому профиль
// пользователя читается из REST API (api_base + /user и /user/emails),
// а аутентификация хранится в stateful-сессии flecta/auth (auth.Store).
package github

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/baibeicha/flecta"
	"github.com/baibeicha/flecta/auth"
	"github.com/baibeicha/flecta/config"
	"github.com/baibeicha/flecta/web"
)

// Значения по умолчанию: они дублируют теги default (для DI/конфига), но
// применяются и при прямом создании Section в коде.
const (
	defaultRedirectURL = "/auth/github/callback"
	defaultAfterLogin  = "/"
	defaultAuthURL     = "https://github.com/login/oauth/authorize"
	defaultTokenURL    = "https://github.com/login/oauth/access_token"
	defaultAPIBase     = "https://api.github.com"
	defaultStateCookie = "flecta_github_state"

	defaultSessionTTL = 24 * time.Hour
	stateMaxAge       = 10 * 60 // 10 минут на прохождение callback
	apiTimeout        = 10 * time.Second
	maxBodyBytes      = 1 << 20
)

// Section — секция конфига flecta.github.
type Section struct {
	ClientID     string         `json:"client_id" validate:"required"`
	ClientSecret config.Secret  `json:"client_secret"`
	RedirectURL  string         `json:"redirect_url" default:"/auth/github/callback"`
	AfterLogin   string         `json:"after_login" default:"/"`
	Scopes       []string       `json:"scopes" default:"read:user,user:email"`
	AuthURL      string         `json:"auth_url" default:"https://github.com/login/oauth/authorize"`
	TokenURL     string         `json:"token_url" default:"https://github.com/login/oauth/access_token"`
	APIBase      string         `json:"api_base" default:"https://api.github.com"`
	SessionTTL   time.Duration  `json:"session_ttl" default:"24h"`
	CookieSecure bool           `json:"cookie_secure" default:"true"`
	StateCookie  string         `json:"state_cookie" default:"flecta_github_state"`
	Routes       *RoutesSection `json:"routes"`
}

// RoutesSection — пути встроенных GitHub-роутов.
type RoutesSection struct {
	Login    string `json:"login" default:"/auth/github/login"`
	Callback string `json:"callback" default:"/auth/github/callback"`
	Logout   string `json:"logout" default:"/auth/github/logout"`
}

// normalize заполняет нулевые поля значениями по умолчанию.
// Как и в пакете oidc, секция нормализуется на месте.
func normalize(cfg *Section) *Section {
	if cfg.RedirectURL == "" {
		cfg.RedirectURL = defaultRedirectURL
	}
	if cfg.AfterLogin == "" {
		cfg.AfterLogin = defaultAfterLogin
	}
	if len(cfg.Scopes) == 0 {
		cfg.Scopes = []string{"read:user", "user:email"}
	}
	if cfg.AuthURL == "" {
		cfg.AuthURL = defaultAuthURL
	}
	if cfg.TokenURL == "" {
		cfg.TokenURL = defaultTokenURL
	}
	if cfg.APIBase == "" {
		cfg.APIBase = defaultAPIBase
	}
	cfg.APIBase = strings.TrimRight(cfg.APIBase, "/")
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = defaultSessionTTL
	}
	if cfg.StateCookie == "" {
		cfg.StateCookie = defaultStateCookie
	}
	if cfg.Routes == nil {
		cfg.Routes = &RoutesSection{}
	}
	if cfg.Routes.Login == "" {
		cfg.Routes.Login = "/auth/github/login"
	}
	if cfg.Routes.Callback == "" {
		cfg.Routes.Callback = "/auth/github/callback"
	}
	if cfg.Routes.Logout == "" {
		cfg.Routes.Logout = "/auth/github/logout"
	}
	return cfg
}

// Controller — встроенные GitHub-роуты: login, callback, logout.
type Controller struct {
	cfg     *Section
	authCfg *auth.Section
	store   auth.Store
	states  StateStore

	oauth2 *oauth2.Config
	http   *http.Client
	log    *slog.Logger
}

// Option настраивает Controller.
type Option func(*Controller)

// WithStateStore задаёт серверное хранилище OAuth-state (например, Redis).
// По умолчанию используется MemoryStateStore.
func WithStateStore(s StateStore) Option {
	return func(c *Controller) {
		if s != nil {
			c.states = s
		}
	}
}

var _ web.Routable = (*Controller)(nil)

// NewController создаёт контроллер GitHub-входа.
//
// Требует stateful-режим flecta.auth и хранилище сессий: GitHub-логин
// выдаёт серверную сессию, а не JWT.
func NewController(cfg *Section, store auth.Store, authCfg *auth.Section) (*Controller, error) {
	return NewControllerWithOptions(cfg, store, authCfg)
}

// NewControllerWithOptions — как NewController, но с опциями (например,
// WithStateStore).
func NewControllerWithOptions(cfg *Section, store auth.Store, authCfg *auth.Section, opts ...Option) (*Controller, error) {
	if authCfg == nil || authCfg.Mode != "stateful" {
		return nil, errors.New("github: login requires flecta.auth.mode=stateful")
	}
	if cfg == nil {
		return nil, errors.New("github: nil config section")
	}
	cfg = normalize(cfg)
	if strings.TrimSpace(cfg.ClientID) == "" {
		return nil, errors.New("github: flecta.github.client_id is required")
	}
	// G-04: в api_base уходит Authorization: Bearer <github token>, поэтому
	// http допустим только для локальной разработки.
	if err := validateAPIBase(cfg.APIBase); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, errors.New("github: session store is required")
	}

	c := &Controller{
		cfg:     cfg,
		authCfg: authCfg,
		store:   store,
		states:  NewMemoryStateStore(),
		http:    &http.Client{Timeout: apiTimeout},
		log:     slog.Default(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	c.oauth2 = &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret.Reveal(),
		Endpoint: oauth2.Endpoint{
			AuthURL:   cfg.AuthURL,
			TokenURL:  cfg.TokenURL,
			AuthStyle: oauth2.AuthStyleInParams, // GitHub ждёт client_secret в теле запроса
		},
		RedirectURL: cfg.RedirectURL,
		Scopes:      cfg.Scopes,
	}
	return c, nil
}

// WithLogger задаёт логгер контроллера (nil — slog.Default()).
//
// Детали ошибок провайдера уходят только в лог: клиенту отдаётся фиксированный
// текст (G-03).
func (c *Controller) WithLogger(l *slog.Logger) *Controller {
	if l != nil {
		c.log = l
	}
	return c
}

// Routes регистрирует GitHub-роуты. Logout — только POST (G-05): GET даёт 405,
// иначе выход срабатывал бы по ссылке, префетчу или с чужого сайта.
func (c *Controller) Routes(r *web.Router) {
	r.GET(c.cfg.Routes.Login, c.login)
	r.GET(c.cfg.Routes.Callback, c.callback)
	r.POST(c.cfg.Routes.Logout, c.logout)
}

func randomState() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// stateCookie формирует Set-Cookie для CSRF-state. maxAge<0 удаляет cookie.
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
// поэтому cookie удаляется на всех путях, а не только при успехе (G-01).
func (c *Controller) expireStateCookie(ctx context.Context) {
	w := web.Response(ctx)
	if w == nil {
		return
	}
	w.Header().Add("Set-Cookie", c.stateCookie("", -1))
}

// validateAPIBase требует https для REST API GitHub: туда уходит
// Authorization: Bearer <token>. http допустим только для localhost
// (локальная разработка и тесты), иначе токен ушёл бы открытым текстом (G-04).
func validateAPIBase(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("github: flecta.github.api_base %q must be an absolute URL", raw)
	}
	if schemeAllows(u) {
		return nil
	}
	return errors.New("github: flecta.github.api_base must use https (http is allowed only for localhost)")
}

// schemeAllows сообщает, что URL можно использовать: https или http на
// localhost.
func schemeAllows(u *url.URL) bool {
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		return isLocalhostHost(u.Hostname())
	}
	return false
}

// isLocalhostHost сообщает, что host указывает на локальную машину.
func isLocalhostHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.IsLoopback()
}

// sanitizeLog экранирует управляющие символы и ограничивает длину значения из
// запроса, чтобы оно не ломало строку лога (log injection).
func sanitizeLog(s string) string {
	const maxLen = 256
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= maxLen {
			b.WriteString("...")
			break
		}
		if r < 0x20 || r == 0x7f {
			b.WriteString(`\x`)
			b.WriteString(strconv.FormatInt(int64(r), 16))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// login перенаправляет в GitHub с одноразовым state и PKCE S256 (G-02).
// В cookie едет только id серверной записи state (G-01).
func (c *Controller) login(ctx context.Context) (web.ResponseBody, error) {
	state, err := randomState()
	if err != nil {
		return web.ResponseBody{}, err
	}
	id, err := randomState()
	if err != nil {
		return web.ResponseBody{}, err
	}
	verifier := oauth2.GenerateVerifier()

	if err := c.states.Put(ctx, id, State{
		State:     state,
		Verifier:  verifier,
		ExpiresAt: time.Now().Add(stateMaxAge * time.Second),
	}); err != nil {
		return web.ResponseBody{}, err
	}

	h := http.Header{}
	h.Set("Location", c.oauth2.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)))
	h.Set("Set-Cookie", c.stateCookie(id, stateMaxAge))
	h.Set("Cache-Control", "no-store")
	return web.ResponseBody{Status: http.StatusFound, Headers: h}, nil
}

// githubUser — профиль из GET /user.
type githubUser struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	AvatarURL string `json:"avatar_url"`
}

// githubEmail — элемент GET /user/emails.
type githubEmail struct {
	Email    string `json:"email"`
	Primary  bool   `json:"primary"`
	Verified bool   `json:"verified"`
}

// callback проверяет state, меняет code на токен, читает профиль GitHub
// и создаёт stateful-сессию flecta/auth.
func (c *Controller) callback(ctx context.Context) (web.ResponseBody, error) {
	req := web.Request(ctx)
	if req == nil {
		return web.ResponseBody{}, errors.New("github: request is not available")
	}
	// G-01: state-cookie гасится на всех путях callback, включая ошибки
	// (заголовки writer'а сохраняются и в ответе об ошибке).
	defer c.expireStateCookie(ctx)

	ck, err := req.Cookie(c.cfg.StateCookie)
	if err != nil || ck.Value == "" {
		return web.ResponseBody{}, web.BadRequest("github: state cookie is missing")
	}
	st, ok, err := c.states.Take(req.Context(), ck.Value)
	if err != nil {
		c.log.Error("github: state store", "err", err)
		return web.ResponseBody{}, web.StatusError(http.StatusInternalServerError, "github: state store is unavailable")
	}
	if !ok {
		return web.ResponseBody{}, web.BadRequest("github: state is expired or already used")
	}

	q := req.URL.Query()
	if subtle.ConstantTimeCompare([]byte(st.State), []byte(q.Get("state"))) != 1 {
		return web.ResponseBody{}, web.BadRequest("github: state mismatch")
	}
	// G-03: error и error_description приходят из query — клиенту отдаём
	// фиксированный текст, детали пишем в лог с экранированием управляющих
	// символов (защита от log injection).
	if e := q.Get("error"); e != "" {
		c.log.Warn("github: authorization failed",
			"error", sanitizeLog(e),
			"error_description", sanitizeLog(q.Get("error_description")))
		return web.ResponseBody{}, web.Unauthorized("github: authorization failed")
	}

	code := q.Get("code")
	if code == "" {
		return web.ResponseBody{}, web.BadRequest("github: code is missing")
	}

	token, err := c.oauth2.Exchange(oauth2Context(ctx, c.http), code, oauth2.VerifierOption(st.Verifier))
	if err != nil {
		return web.ResponseBody{}, web.Unauthorized("github: code exchange failed")
	}
	if token.AccessToken == "" {
		return web.ResponseBody{}, web.Unauthorized("github: provider returned no access token")
	}

	var user githubUser
	if err := c.apiGet(ctx, "/user", token.AccessToken, &user); err != nil {
		return web.ResponseBody{}, web.Unauthorized("github: cannot read user profile")
	}
	if user.ID == 0 {
		return web.ResponseBody{}, web.Unauthorized("github: user profile has no id")
	}

	var emails []githubEmail
	if err := c.apiGet(ctx, "/user/emails", token.AccessToken, &emails); err != nil {
		return web.ResponseBody{}, web.Unauthorized("github: cannot read user emails")
	}
	email := primaryEmail(emails)
	if email == "" {
		email = user.Email
	}

	p := auth.NewPrincipal("github:" + strconv.FormatInt(user.ID, 10))
	p.Extra = map[string]any{
		"login":      user.Login,
		"name":       user.Name,
		"email":      email,
		"avatar_url": user.AvatarURL,
	}
	exp := time.Now().Add(c.cfg.SessionTTL)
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
		return web.ResponseBody{}, web.StatusError(http.StatusInternalServerError, "github: cannot create session")
	}

	ttl := int(c.cfg.SessionTTL.Seconds())
	if ttl <= 0 {
		ttl = 1
	}

	h := http.Header{}
	h.Set("Location", c.cfg.AfterLogin)
	h.Set("Cache-Control", "no-store")
	h.Add("Set-Cookie", auth.SessionCookie(c.authCfg, sid, ttl))
	return web.ResponseBody{Status: http.StatusFound, Headers: h}, nil
}

// logout удаляет серверную сессию и гасит cookie.
func (c *Controller) logout(ctx context.Context) (web.ResponseBody, error) {
	if req := web.Request(ctx); req != nil {
		if ck, err := req.Cookie(auth.CookieName(c.authCfg)); err == nil && ck.Value != "" {
			if err := c.store.Delete(ctx, ck.Value); err != nil {
				return web.ResponseBody{}, web.StatusError(http.StatusInternalServerError, "github: cannot delete session")
			}
		}
	}

	h := http.Header{}
	h.Set("Set-Cookie", auth.SessionCookie(c.authCfg, "", -1))
	h.Add("Set-Cookie", c.stateCookie("", -1))
	return web.ResponseBody{Status: http.StatusNoContent, Headers: h}, nil
}

// primaryEmail выбирает primary&&verified адрес, иначе первый verified.
func primaryEmail(emails []githubEmail) string {
	var first string
	for _, e := range emails {
		if !e.Verified || e.Email == "" {
			continue
		}
		if e.Primary {
			return e.Email
		}
		if first == "" {
			first = e.Email
		}
	}
	return first
}

// apiGet выполняет GET к GitHub API с Bearer-токеном и декодирует JSON.
func (c *Controller) apiGet(ctx context.Context, path, accessToken string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.APIBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("github: api %s: %s", path, resp.Status)
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("github: api %s: %w", path, err)
	}
	return nil
}

// oauth2Context подставляет HTTP-клиент с таймаутом в обмен code→token.
func oauth2Context(ctx context.Context, client *http.Client) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, client)
}

type moduleKey struct{}

// Module возвращает stateless-бандл github (секция flecta.github и *Controller).
func Module() flecta.Component {
	return flecta.Module(
		flecta.Config[Section](flecta.Path("github")),
		flecta.Of(NewController),
	)
}

// Enable регистрирует GitHub-модуль: секцию flecta.github и контроллер роутов.
// Для работы должны быть подключены web.Enable и auth.Enable (stateful).
// Идемпотентен до вызова flecta.ResetRegistry.
func Enable() {
	flecta.UseOnce(moduleKey{}, Module())
}
