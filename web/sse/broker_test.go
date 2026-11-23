package sse_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/sse"
)

// streamRecorder — потокобезопасный ResponseWriter для SSE-хендлера: тело
// читается тестом параллельно с записью хендлера.
type streamRecorder struct {
	mu     sync.Mutex
	header http.Header
	status int
	body   bytes.Buffer
	wrote  chan struct{}
	once   sync.Once
}

func newStreamRecorder() *streamRecorder {
	return &streamRecorder{header: make(http.Header), wrote: make(chan struct{})}
}

func (r *streamRecorder) Header() http.Header { return r.header }

func (r *streamRecorder) WriteHeader(code int) {
	r.mu.Lock()
	if r.status == 0 {
		r.status = code
	}
	r.mu.Unlock()
	r.once.Do(func() { close(r.wrote) })
}

func (r *streamRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.Write(p)
}

func (r *streamRecorder) Flush() {}

func (r *streamRecorder) Status() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *streamRecorder) Body() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

func (r *streamRecorder) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-r.wrote:
	case <-time.After(5 * time.Second):
		t.Fatal("SSE handler did not start")
	}
}

func (r *streamRecorder) waitContains(t *testing.T, substr string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if strings.Contains(r.Body(), substr) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("body does not contain %q in %v; body:\n%s", substr, timeout, r.Body())
		}
		time.Sleep(time.Millisecond)
	}
}

// blockingWriter изображает медленного клиента: первая запись данных висит до
// release.
type blockingWriter struct {
	header   http.Header
	started  chan struct{}
	blocked  chan struct{}
	release  chan struct{}
	startOne sync.Once
	blockOne sync.Once
	relOne   sync.Once
}

func newBlockingWriter() *blockingWriter {
	return &blockingWriter{
		header:  make(http.Header),
		started: make(chan struct{}),
		blocked: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (w *blockingWriter) Header() http.Header { return w.header }

func (w *blockingWriter) WriteHeader(int) { w.startOne.Do(func() { close(w.started) }) }

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.blockOne.Do(func() { close(w.blocked) })
	<-w.release
	return len(p), nil
}

func (w *blockingWriter) Flush() {}

func (w *blockingWriter) releaseAll() { w.relOne.Do(func() { close(w.release) }) }

func (w *blockingWriter) waitStarted(t *testing.T) {
	t.Helper()
	select {
	case <-w.started:
	case <-time.After(5 * time.Second):
		t.Fatal("SSE handler did not start")
	}
}

func (w *blockingWriter) waitBlocked(t *testing.T) {
	t.Helper()
	select {
	case <-w.blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("SSE handler did not block on write")
	}
}

// handlerContext собирает контекст web-хендлера.
func handlerContext(req *http.Request, w http.ResponseWriter) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	ctx = web.WithRequest(ctx, req)
	ctx = web.WithResponse(ctx, w)
	return ctx, cancel
}

// runHandler вызывает web-хендлер из Broker.Handler.
func runHandler(ctx context.Context, h any) error {
	return h.(func(context.Context) error)(ctx)
}

// startSSE запускает хендлер в горутине и ждёт старта потока.
func startSSE(t *testing.T, b *sse.Broker, stream string, req *http.Request, w http.ResponseWriter, waitStarted func(*testing.T)) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := handlerContext(req, w)
	done := make(chan error, 1)
	go func() { done <- runHandler(ctx, b.Handler(stream)) }()
	waitStarted(t)
	t.Cleanup(cancel)
	return cancel, done
}

// waitHandler ждёт штатного завершения хендлера.
func waitHandler(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("handler returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not stop")
	}
}

// TestBrokerThroughRouter проверяет поток через штатный роутер и настоящий HTTP:
// заголовки, подписка и живая доставка.
func TestBrokerThroughRouter(t *testing.T) {
	b := sse.NewBroker(8)
	t.Cleanup(func() { _ = b.Close() })

	r := web.NewRouter()
	r.GET("/events", b.Handler("chat"))
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	reqCtx, cancelReq := context.WithCancel(context.Background())
	defer cancelReq()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, srv.URL+"/events", nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	t.Cleanup(func() {
		cancelReq()
		_ = resp.Body.Close()
	})

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q", ct)
	}

	lines := make(chan string, 1)
	go func() {
		br := bufio.NewReader(resp.Body)
		var sb strings.Builder
		for {
			line, rerr := br.ReadString('\n')
			sb.WriteString(line)
			if strings.Contains(sb.String(), "data: live") || rerr != nil {
				lines <- sb.String()
				return
			}
		}
	}()

	b.Publish("chat", sse.Event{Name: "msg", Data: []byte("live")})
	select {
	case got := <-lines:
		if !strings.Contains(got, "data: live") {
			t.Fatalf("stream did not deliver the event: %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no SSE event through the router")
	}
}

func TestBrokerPublishLive(t *testing.T) {
	b := sse.NewBroker(8)
	t.Cleanup(func() { _ = b.Close() })

	rec := newStreamRecorder()
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	cancel, done := startSSE(t, b, "chat", req, rec, rec.waitStarted)

	b.Publish("chat", sse.Event{Name: "msg", Data: []byte("hello")})
	rec.waitContains(t, "data: hello", 5*time.Second)

	body := rec.Body()
	for _, want := range []string{"id: 1\n", "event: msg\n"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in body:\n%s", want, body)
		}
	}

	cancel()
	waitHandler(t, done)
}

func TestBrokerResumeFromLastEventID(t *testing.T) {
	b := sse.NewBroker(16)
	t.Cleanup(func() { _ = b.Close() })

	b.Publish("chat", sse.Event{Data: []byte("one")})
	b.Publish("chat", sse.Event{Data: []byte("two")})
	b.Publish("chat", sse.Event{Data: []byte("three")})

	tests := []struct {
		name    string
		request func() *http.Request
	}{
		{
			name: "header",
			request: func() *http.Request {
				req := httptest.NewRequest(http.MethodGet, "/events", nil)
				req.Header.Set("Last-Event-ID", "1")
				return req
			},
		},
		{
			name: "query",
			request: func() *http.Request {
				return httptest.NewRequest(http.MethodGet, "/events?last_event_id=1", nil)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := newStreamRecorder()
			req := tc.request()
			cancel, done := startSSE(t, b, "chat", req, rec, rec.waitStarted)

			rec.waitContains(t, "data: three", 5*time.Second)
			body := rec.Body()
			for _, want := range []string{"id: 2\n", "data: two", "id: 3\n", "data: three"} {
				if !strings.Contains(body, want) {
					t.Fatalf("missing %q in body:\n%s", want, body)
				}
			}
			for _, unwanted := range []string{"id: 1\n", "data: one"} {
				if strings.Contains(body, unwanted) {
					t.Fatalf("resume replayed %q; body:\n%s", unwanted, body)
				}
			}

			cancel()
			waitHandler(t, done)
		})
	}
}

func TestBrokerFreshClientGetsOnlyNew(t *testing.T) {
	b := sse.NewBroker(8)
	t.Cleanup(func() { _ = b.Close() })

	b.Publish("chat", sse.Event{Data: []byte("before")})

	rec := newStreamRecorder()
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	cancel, done := startSSE(t, b, "chat", req, rec, rec.waitStarted)

	b.Publish("chat", sse.Event{Data: []byte("after")})
	rec.waitContains(t, "data: after", 5*time.Second)

	body := rec.Body()
	for _, unwanted := range []string{"id: 1\n", "data: before"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("fresh client received history %q; body:\n%s", unwanted, body)
		}
	}

	cancel()
	waitHandler(t, done)
}

func TestBrokerReplayAll(t *testing.T) {
	b := sse.NewBroker(8)
	t.Cleanup(func() { _ = b.Close() })

	b.Publish("chat", sse.Event{Data: []byte("one")})
	b.Publish("chat", sse.Event{Data: []byte("two")})

	rec := newStreamRecorder()
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	req.Header.Set("Last-Event-ID", "0")
	cancel, done := startSSE(t, b, "chat", req, rec, rec.waitStarted)

	rec.waitContains(t, "data: two", 5*time.Second)
	body := rec.Body()
	for _, want := range []string{"id: 1\n", "data: one", "id: 2\n", "data: two"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in body:\n%s", want, body)
		}
	}

	cancel()
	waitHandler(t, done)
}

func TestBrokerExplicitNumericIDAdvancesGenerator(t *testing.T) {
	b := sse.NewBroker(8)
	t.Cleanup(func() { _ = b.Close() })

	rec := newStreamRecorder()
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	cancel, done := startSSE(t, b, "chat", req, rec, rec.waitStarted)

	b.Publish("chat", sse.Event{ID: "7", Data: []byte("explicit")})
	b.Publish("chat", sse.Event{Data: []byte("generated")})
	rec.waitContains(t, "data: generated", 5*time.Second)

	body := rec.Body()
	for _, want := range []string{"id: 7\n", "id: 8\n"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in body:\n%s", want, body)
		}
	}

	cancel()
	waitHandler(t, done)
}

func TestBrokerSlowSubscriberDoesNotBlockPublish(t *testing.T) {
	b := sse.NewBroker(8)
	t.Cleanup(func() { _ = b.Close() })

	w := newBlockingWriter()
	defer w.releaseAll()

	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	cancel, done := startSSE(t, b, "chat", req, w, w.waitStarted)

	b.Publish("chat", sse.Event{Data: []byte("first")})
	w.waitBlocked(t)

	start := time.Now()
	for i := 0; i < 200; i++ {
		b.Publish("chat", sse.Event{Data: []byte("filler")})
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Publish blocked for %v on a slow subscriber", elapsed)
	}

	// Подписчик должен быть отключён по переполнению: после разблокировки
	// записи хендлер завершается сам, без отмены контекста.
	w.releaseAll()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("handler returned %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow subscriber was not dropped on queue overflow")
	}

	cancel()
}

func TestBrokerCancelUnsubscribes(t *testing.T) {
	b := sse.NewBroker(8)
	t.Cleanup(func() { _ = b.Close() })

	rec := newStreamRecorder()
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	cancel, done := startSSE(t, b, "chat", req, rec, rec.waitStarted)

	cancel()
	waitHandler(t, done)

	// После отписки публикация не блокируется и не паникует.
	start := time.Now()
	for i := 0; i < 200; i++ {
		b.Publish("chat", sse.Event{Data: []byte("after cancel")})
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Publish blocked for %v after unsubscribe", elapsed)
	}

	rec2 := newStreamRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/events", nil)
	req2.Header.Set("Last-Event-ID", "0")
	cancel2, done2 := startSSE(t, b, "chat", req2, rec2, rec2.waitStarted)
	rec2.waitContains(t, "data: after cancel", 5*time.Second)
	cancel2()
	waitHandler(t, done2)
}

func TestBrokerClose(t *testing.T) {
	b := sse.NewBroker(8)

	rec := newStreamRecorder()
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	cancel, done := startSSE(t, b, "chat", req, rec, rec.waitStarted)
	defer cancel()

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	// Закрытый брокер завершает активный поток.
	waitHandler(t, done)

	// Публикация после Close — no-op, без паники.
	b.Publish("chat", sse.Event{Data: []byte("ignored")})

	// Новый поток получает ErrClosed и HTTP 503.
	rec2 := newStreamRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/events", nil)
	ctx, cancel2 := handlerContext(req2, rec2)
	defer cancel2()

	err := runHandler(ctx, b.Handler("chat"))
	if !errors.Is(err, sse.ErrClosed) {
		t.Fatalf("Handler on closed broker = %v, want ErrClosed", err)
	}
	var webErr *web.Error
	if !errors.As(err, &webErr) {
		t.Fatalf("Handler error %v is not *web.Error", err)
	}
	if webErr.Status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", webErr.Status)
	}
	if rec2.Status() != 0 || rec2.Body() != "" {
		t.Fatalf("closed broker wrote a stream: status=%d body=%q", rec2.Status(), rec2.Body())
	}
}
