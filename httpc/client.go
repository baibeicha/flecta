package httpc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/baibeicha/flecta/resilience"
	"github.com/baibeicha/flecta/web"
)

// errBodyTooLarge — тело ответа превысило maxResponseBytes.
var errBodyTooLarge = errors.New("response body too large")

// ErrAbsoluteURL возвращается, если абсолютный URL запрещён конфигурацией
// (allow_absolute_urls=false) или его host отсутствует в allowed_hosts.
var ErrAbsoluteURL = errors.New("httpc: absolute URL is not allowed")

// Client — именованный HTTP-клиент. Безопасен для конкурентного использования:
// все поля неизменяемы, кроме WithHeader/WithTokenSource, которые меняют
// клиента, полученного из Manager (Manager отдаёт копию).
type Client struct {
	name        string
	cfg         ClientConfig
	base        *url.URL
	headers     http.Header
	http        *http.Client
	streamHTTP  *http.Client
	tokenSource func(context.Context) string
	log         *slog.Logger
}

// clone возвращает копию клиента с собственной картой заголовков.
func (c *Client) clone() *Client {
	cp := *c
	cp.headers = c.headers.Clone()
	return &cp
}

// WithHeader добавляет заголовок клиента и возвращает его же для чейнинга.
// Заголовок, явно заданный в запросе, имеет приоритет.
func (c *Client) WithHeader(key, value string) *Client {
	if c == nil {
		return nil
	}
	if c.headers == nil {
		c.headers = make(http.Header)
	}
	c.headers.Set(key, value)
	return c
}

// WithTokenSource задаёт источник токена: на каждый вызов Do у него
// запрашивается значение для заголовка Authorization: Bearer <token>.
func (c *Client) WithTokenSource(fn func(context.Context) string) *Client {
	if c == nil {
		return nil
	}
	c.tokenSource = fn
	return c
}

// Do выполняет запрос: клонирует req, подставляет base URL для относительного
// пути, заголовки клиента, X-Request-ID из контекста и Authorization из
// TokenSource. Ответ читается целиком (не больше 10 MiB); для 2xx JSON
// декодируется в out (кроме nil и *http.Response), иначе возвращается *Error
// с телом ответа. Тело возвращённого *http.Response доступно для повторного
// чтения.
//
// Абсолютный URL допускается только для http/https. Если его host не совпадает
// с host BaseURL, клиент не отправляет Authorization (в том числе из
// TokenSource) и заголовки из Headers, кроме безопасных User-Agent и
// X-Request-ID: учётные данные не утекают на чужой хост. Путь с сегментом ".."
// или путём вне base-префикса отклоняется с ErrPathEscape; для чужого host
// проверяется только отсутствие "..", потому что base-префикс к нему не
// относится.
//
// Повторы включаются только для идемпотентных методов (GET, HEAD, PUT, DELETE,
// OPTIONS) и только для сетевых ошибок, 5xx и 429. Тело запроса перематывается
// через GetBody; если перемотка невозможна, повторов не будет. Заголовок
// Retry-After (секунды или HTTP-дата) заменяет экспоненциальную паузу, но его
// значение клампится ClientConfig.MaxRetryAfter (по умолчанию 30s).
//
// Наблюдатели получают событие на каждую фактическую попытку запроса.
func (c *Client) Do(ctx context.Context, req *http.Request, out any) (*http.Response, error) {
	if c == nil || c.base == nil || c.http == nil {
		return nil, errors.New("httpc: client is not initialized")
	}
	if req == nil {
		return nil, errors.New("httpc: nil request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	tmpl, err := c.prepare(ctx, req)
	if err != nil {
		return nil, err
	}

	retries := c.cfg.Retries
	if retries > 0 && (!isIdempotent(tmpl.Method) || !isReplayable(tmpl)) {
		retries = 0
	}

	hint := &retryAfter{}
	policy := c.newPolicy(retries, hint)

	var (
		attempts int
		resp     *http.Response
	)
	err = policy.Do(ctx, func(attemptCtx context.Context) error {
		attempts++
		// Ответ предыдущей попытки больше не нужен — освобождаем.
		if resp != nil {
			_ = resp.Body.Close()
			resp = nil
		}
		hint.reset()

		call, err := replayRequest(tmpl, attempts, attemptCtx)
		if err != nil {
			return resilience.Permanent(err)
		}

		started := time.Now()
		raw, err := c.http.Do(call)
		elapsed := time.Since(started)
		if elapsed <= 0 {
			elapsed = time.Nanosecond
		}

		if err != nil {
			c.observe(attemptCtx, call, 0, elapsed, err)
			c.log.Debug("httpc: request failed",
				"client", c.name, "method", call.Method, "url", redactedURL(call.URL),
				"attempt", attempts, "dur", elapsed, "err", err)
			return err
		}

		body, readErr := readResponseBody(raw.Body)
		_ = raw.Body.Close()
		if readErr != nil {
			readErr = fmt.Errorf("httpc: read response: %w", readErr)
			c.observe(attemptCtx, call, raw.StatusCode, elapsed, readErr)
			if errors.Is(readErr, errBodyTooLarge) {
				return resilience.Permanent(readErr)
			}
			return readErr
		}
		raw.Body = io.NopCloser(bytes.NewReader(body))
		resp = raw

		if raw.StatusCode >= http.StatusOK && raw.StatusCode < http.StatusMultipleChoices {
			if decErr := decodeResponse(body, out); decErr != nil {
				c.observe(attemptCtx, call, raw.StatusCode, elapsed, decErr)
				return resilience.Permanent(decErr)
			}
			c.observe(attemptCtx, call, raw.StatusCode, elapsed, nil)
			return nil
		}

		httpErr := newHTTPError(raw, body, c.cfg.Debug)
		c.observe(attemptCtx, call, raw.StatusCode, elapsed, httpErr)
		if !retryableStatus(raw.StatusCode) {
			return resilience.Permanent(httpErr)
		}
		hint.set(parseRetryAfter(raw.Header.Get("Retry-After")))
		c.log.Debug("httpc: retrying",
			"client", c.name, "method", call.Method, "url", redactedURL(call.URL),
			"attempt", attempts, "status", raw.StatusCode)
		return httpErr
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			if resp != nil {
				_ = resp.Body.Close()
			}
			return nil, ctxErr
		}
		return resp, unwrapPermanent(err)
	}
	return resp, nil
}

// GetBytes выполняет GET и возвращает сырое тело 2xx-ответа (например, для
// бинарных или потоковых экспортов вроде .har).
func (c *Client) GetBytes(ctx context.Context, path string) ([]byte, error) {
	if c == nil || c.base == nil || c.http == nil {
		return nil, errors.New("httpc: client is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("httpc: GET %q: %w", path, err)
	}
	resp, err := c.Do(ctx, req, (*http.Response)(nil))
	if err != nil {
		return nil, err
	}
	if resp == nil || resp.Body == nil {
		return nil, nil
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// StreamSSE открывает долгоживущий Server-Sent Events поток без общего
// request Timeout и передаёт каждое событие в onEvent до отмены ctx или
// закрытия потока сервером.
func (c *Client) StreamSSE(ctx context.Context, path string, onEvent func(eventName, data string) error) error {
	if c == nil || c.base == nil || c.http == nil {
		return errors.New("httpc: client is not initialized")
	}
	if onEvent == nil {
		return errors.New("httpc: nil SSE callback")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return fmt.Errorf("httpc: SSE %q: %w", path, err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")

	call, err := c.prepare(ctx, req)
	if err != nil {
		return err
	}

	hc := c.streamHTTP
	if hc == nil {
		hc = &http.Client{Transport: c.http.Transport}
	}

	started := time.Now()
	resp, err := hc.Do(call)
	elapsed := time.Since(started)
	if elapsed <= 0 {
		elapsed = time.Nanosecond
	}
	if err != nil {
		c.observe(ctx, call, 0, elapsed, err)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		body, _ := readResponseBody(resp.Body)
		httpErr := newHTTPError(resp, body, c.cfg.Debug)
		c.observe(ctx, call, resp.StatusCode, elapsed, httpErr)
		return httpErr
	}
	c.observe(ctx, call, resp.StatusCode, elapsed, nil)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var (
		eventName string
		dataLines []string
	)
	dispatch := func() error {
		if len(dataLines) == 0 {
			eventName = ""
			return nil
		}
		ev := eventName
		data := strings.Join(dataLines, "\n")
		eventName = ""
		dataLines = dataLines[:0]
		return onEvent(ev, data)
	}

	for scanner.Scan() {
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := dispatch(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, val, hasColon := strings.Cut(line, ":")
		if hasColon && strings.HasPrefix(val, " ") {
			val = val[1:]
		}
		switch field {
		case "event":
			eventName = val
		case "data":
			dataLines = append(dataLines, val)
		}
	}
	if err := scanner.Err(); err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("httpc: read SSE stream: %w", err)
	}
	return dispatch()
}

// prepare клонирует запрос и дополняет его настройками клиента.
func (c *Client) prepare(ctx context.Context, req *http.Request) (*http.Request, error) {
	clone := req.Clone(ctx)
	if clone.Header == nil {
		clone.Header = make(http.Header)
	}

	target, crossHost, err := c.resolveURL(clone.URL)
	if err != nil {
		return nil, err
	}
	clone.URL = target

	for key := range c.headers {
		if clone.Header.Get(key) != "" {
			continue
		}
		// На чужой host не отправляем заголовки клиента: среди них обычно
		// API-ключи и другие учётные данные. Безопасные X-Request-ID и
		// User-Agent не раскрывают секретов и остаются для трассировки.
		if crossHost && !safeCrossHostHeader(key) {
			continue
		}
		clone.Header.Set(key, c.headers.Get(key))
	}

	if id := web.RequestIDFrom(ctx); id != "" && clone.Header.Get("X-Request-ID") == "" {
		clone.Header.Set("X-Request-ID", id)
	}
	if c.tokenSource != nil && !crossHost && clone.Header.Get("Authorization") == "" {
		if token := c.tokenSource(ctx); token != "" {
			clone.Header.Set("Authorization", "Bearer "+token)
		}
	}
	if clone.Body != nil && clone.Header.Get("Content-Type") == "" {
		clone.Header.Set("Content-Type", "application/json")
	}
	return clone, nil
}

// resolveURL подставляет base URL, если путь запроса относительный, и решает,
// можно ли отправлять запросу учётные данные клиента.
//
// Base-путь сохраняется: http://host/api + /users → http://host/api/users.
// Абсолютный URL разрешён только для http/https и не должен содержать сегмент
// ".."; на своём host его путь обязан оставаться внутри base-пути, иначе
// возвращается ErrPathEscape. Второй результат — true, если absolute URL ведёт
// на host, отличный от host BaseURL: такому запросу нельзя доверять секреты
// клиента.
func (c *Client) resolveURL(ref *url.URL) (*url.URL, bool, error) {
	if ref == nil {
		return nil, false, errors.New("httpc: request URL is nil")
	}
	if ref.IsAbs() {
		if !c.cfg.AllowAbsoluteURLs {
			return nil, false, fmt.Errorf("%w: absolute URL %q is disabled; set allow_absolute_urls and allowed_hosts", ErrAbsoluteURL, ref.Redacted())
		}
		if !c.absoluteHostAllowed(ref.Host) {
			return nil, false, fmt.Errorf("%w: host %q is not in allowed_hosts", ErrAbsoluteURL, ref.Host)
		}
		scheme := strings.ToLower(ref.Scheme)
		if scheme != "http" && scheme != "https" {
			return nil, false, fmt.Errorf("httpc: absolute URL scheme %q is not allowed: only http and https", ref.Scheme)
		}
		if ref.Host == "" {
			return nil, false, fmt.Errorf("httpc: absolute URL %q has no host", ref.String())
		}
		if hasDotDotSegment(ref.Path) {
			return nil, false, fmt.Errorf("%w: path %q contains a \"..\" segment", ErrPathEscape, ref.Path)
		}
		crossHost := !sameHost(ref, c.base)
		if !crossHost && !pathWithinBase(c.base.Path, ref.Path) {
			return nil, false, fmt.Errorf("%w: path %q is outside base path %q", ErrPathEscape, ref.Path, c.base.Path)
		}
		// http.Client выбирает транспорт по точному имени схемы, поэтому
		// приводим HTTP/HTTPS к нижнему регистру.
		ref.Scheme = scheme
		return ref, crossHost, nil
	}

	// ".." отклоняем до JoinPath: иначе нормализация молча выйдет из base-пути.
	if hasDotDotSegment(ref.Path) {
		return nil, false, fmt.Errorf("%w: path %q contains a \"..\" segment", ErrPathEscape, ref.Path)
	}

	joined, err := url.JoinPath(c.base.String(), ref.EscapedPath())
	if err != nil {
		return nil, false, fmt.Errorf("httpc: resolve path %q against %q: %w", ref.Path, c.base, err)
	}
	target, err := url.Parse(joined)
	if err != nil {
		return nil, false, fmt.Errorf("httpc: resolve path %q against %q: %w", ref.Path, c.base, err)
	}
	target.RawQuery = ref.RawQuery
	target.Fragment = ref.Fragment
	if !pathWithinBase(c.base.Path, target.Path) {
		return nil, false, fmt.Errorf("%w: path %q is outside base path %q", ErrPathEscape, target.Path, c.base.Path)
	}
	return target, false, nil
}

// safeCrossHostHeader сообщает, можно ли отправить заголовок клиента на host,
// отличный от BaseURL. Остальные заголовки считаются потенциальными
// учётными данными.
func safeCrossHostHeader(key string) bool {
	return strings.EqualFold(key, "User-Agent") || strings.EqualFold(key, "X-Request-ID")
}

// sameHost сравнивает host (вместе с портом) без учёта регистра. Схема в
// сравнение не входит: https на том же host — тот же доверенный узел.
func sameHost(a, b *url.URL) bool {
	return a != nil && b != nil && strings.EqualFold(a.Host, b.Host)
}

// absoluteHostAllowed проверяет host абсолютного URL по allowlist.
// Элемент списка без порта разрешает любой порт этого хоста; с портом —
// только точное совпадение host:port.
func (c *Client) absoluteHostAllowed(host string) bool {
	host = strings.ToLower(host)
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	for _, allowed := range c.cfg.AllowedHosts {
		allowed = strings.ToLower(strings.TrimSpace(allowed))
		if allowed == "" {
			continue
		}
		if allowed == host {
			return true
		}
		if !strings.Contains(allowed, ":") && allowed == h {
			return true
		}
	}
	return false
}

// hasDotDotSegment сообщает, есть ли в пути сегмент "..". Проверяем URL.Path,
// а не EscapedPath: url.Parse уже раскодировал %2e%2e, поэтому обход через
// процентное кодирование тоже отклоняется.
func hasDotDotSegment(p string) bool {
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." {
			return true
		}
	}
	return false
}

// pathWithinBase проверяет, что targetPath лежит внутри basePath по границам
// сегментов: /api покрывает /api и /api/users, но не /apix. Пути
// нормализуются через path.Clean, поэтому /api/./users остаётся внутри base.
func pathWithinBase(basePath, targetPath string) bool {
	base := cleanURLPath(basePath)
	if base == "/" {
		return true
	}
	target := cleanURLPath(targetPath)
	return target == base || strings.HasPrefix(target, base+"/")
}

// cleanURLPath приводит путь URL к абсолютной нормализованной форме.
func cleanURLPath(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	cleaned := path.Clean(p)
	if cleaned == "." {
		return "/"
	}
	return cleaned
}

// newPolicy создаёт retry-политику вызова. Retry-After, полученный от сервера,
// подменяет паузу, вычисленную resilience.Exponential, но не выходит за
// ClientConfig.MaxRetryAfter: чужой заголовок не должен усыплять горутину на
// произвольный срок.
func (c *Client) newPolicy(retries int, hint *retryAfter) *resilience.Policy {
	limit := maxRetryWait
	if c.cfg.RetryWait > limit {
		limit = c.cfg.RetryWait
	}
	exp := resilience.Exponential(c.cfg.RetryWait, limit)
	maxAfter := c.cfg.MaxRetryAfter
	backoff := func(attempt int) time.Duration {
		if d := hint.take(); d > 0 {
			if maxAfter > 0 && d > maxAfter {
				return maxAfter
			}
			return d
		}
		return exp(attempt)
	}
	return resilience.New(resilience.Retry(retries, backoff))
}

// replayRequest готовит запрос для попытки attempt: с первой попытки
// используется исходное тело, дальше — GetBody.
func replayRequest(tmpl *http.Request, attempt int, ctx context.Context) (*http.Request, error) {
	call := tmpl.Clone(ctx)
	if attempt == 1 || tmpl.Body == nil {
		return call, nil
	}
	if tmpl.GetBody == nil {
		return nil, errors.New("httpc: request body is not replayable")
	}
	body, err := tmpl.GetBody()
	if err != nil {
		return nil, fmt.Errorf("httpc: rewind request body: %w", err)
	}
	call.Body = body
	return call, nil
}

// isIdempotent сообщает, безопасно ли повторять метод.
func isIdempotent(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete, http.MethodOptions:
		return true
	default:
		return false
	}
}

// isReplayable сообщает, можно ли перемотать тело запроса.
func isReplayable(req *http.Request) bool {
	return req.Body == nil || req.GetBody != nil
}

// retryableStatus — статусы, которые имеет смысл повторить.
func retryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

// readResponseBody читает тело с ограничением maxResponseBytes.
func readResponseBody(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxResponseBytes {
		return nil, fmt.Errorf("%w (limit %d bytes)", errBodyTooLarge, maxResponseBytes)
	}
	return data, nil
}

// decodeResponse декодирует JSON в out (nil и *http.Response пропускаются).
// Пустое тело (например, 204) допустимо и оставляет out нулевым.
func decodeResponse(body []byte, out any) error {
	if out == nil || len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	if _, ok := out.(*http.Response); ok {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("httpc: decode response: %w", err)
	}
	return nil
}

// retryAfter — подсказка паузы из Retry-After, общая для попыток одного Do.
type retryAfter struct {
	d time.Duration
}

func (r *retryAfter) set(d time.Duration) {
	if r != nil && d > 0 {
		r.d = d
	}
}

func (r *retryAfter) take() time.Duration {
	if r == nil {
		return 0
	}
	d := r.d
	r.d = 0
	return d
}

func (r *retryAfter) reset() {
	if r != nil {
		r.d = 0
	}
}

// parseRetryAfter понимает значение в секундах и HTTP-дату.
func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := time.ParseDuration(value + "s"); err == nil {
		if seconds < 0 {
			return 0
		}
		return seconds
	}
	if when, err := http.ParseTime(value); err == nil {
		if d := time.Until(when); d > 0 {
			return d
		}
	}
	return 0
}

// unwrapPermanent снимает служебную обёртку resilience, чтобы вызывающий
// получил исходную ошибку (*Error или ошибку декодирования).
func unwrapPermanent(err error) error {
	var pe *resilience.PermanentError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}
