package websocket_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	coderws "github.com/coder/websocket"

	"github.com/baibeicha/flecta/di"
	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/websocket"
)

// echo возвращает каждое полученное сообщение обратно, пока клиент не
// закроет соединение.
func echo(ctx context.Context, c *websocket.Conn) error {
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return err
		}
		if err := c.Write(ctx, typ, data); err != nil {
			return err
		}
	}
}

// serveRoutes поднимает роутер на 127.0.0.1:0 и возвращает адрес listener'а.
func serveRoutes(t *testing.T, r http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv := &http.Server{Handler: r}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return ln.Addr().String()
}

func dial(t *testing.T, ctx context.Context, addr string) *coderws.Conn {
	t.Helper()
	client, _, err := coderws.Dial(ctx, "ws://"+addr+"/ws", nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = client.CloseNow() })
	return client
}

func TestHandleEcho(t *testing.T) {
	r := web.NewRouter()
	done := make(chan error, 1)
	r.GET("/ws", func(ctx context.Context) error {
		err := websocket.Handle(ctx, echo)
		done <- err
		return err
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	addr := serveRoutes(t, r)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := dial(t, ctx, addr)

	for _, msg := range []string{"hello", "привет"} {
		if err := client.Write(ctx, coderws.MessageText, []byte(msg)); err != nil {
			t.Fatalf("write %q: %v", msg, err)
		}
		typ, data, err := client.Read(ctx)
		if err != nil {
			t.Fatalf("read %q: %v", msg, err)
		}
		if typ != coderws.MessageText || string(data) != msg {
			t.Fatalf("echo = %d %q, want text %q", typ, data, msg)
		}
	}

	// Штатное закрытие клиентом не считается ошибкой хендлера.
	if err := client.Close(coderws.StatusNormalClosure, ""); err != nil {
		t.Fatalf("client close: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Handle after normal close = %v, want nil", err)
		}
	case <-ctx.Done():
		t.Fatal("handler did not finish after client close")
	}
}

func TestHandleOriginRejected(t *testing.T) {
	r := web.NewRouter()
	r.GET("/ws", func(ctx context.Context) error {
		return websocket.Handle(ctx, echo)
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	addr := serveRoutes(t, r)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Accept проверяет Origin по умолчанию: чужой Origin не пускается.
	opts := &coderws.DialOptions{HTTPHeader: http.Header{"Origin": {"http://evil.example"}}}
	client, resp, err := coderws.Dial(ctx, "ws://"+addr+"/ws", opts)
	if err == nil {
		_ = client.CloseNow()
		t.Fatal("dial from foreign origin succeeded, want rejection")
	}
	if resp == nil {
		t.Fatalf("no HTTP response for rejected origin: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
}

// wsController регистрирует WebSocket-маршрут через полноценный web.Server.
type wsController struct{}

func (wsController) Routes(r *web.Router) {
	r.GET("/ws", func(ctx context.Context) error {
		return websocket.Handle(ctx, echo)
	})
}

// TestServerMiddlewareIntegration проверяет, что upgrade работает через
// штатную цепочку middleware web.Server (access-log оборачивает writer).
func TestServerMiddlewareIntegration(t *testing.T) {
	c := di.New()
	if err := c.Provide(di.Provider{Value: wsController{}}); err != nil {
		t.Fatal(err)
	}
	if err := c.Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := web.NewServer(c, &web.HTTPSection{Addr: "127.0.0.1:0"}, logger)
	if err := srv.Init(context.Background()); err != nil {
		t.Fatalf("init: %v", err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := dial(t, ctx, srv.Addr())

	const msg = "through middleware"
	if err := client.Write(ctx, coderws.MessageText, []byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
	typ, data, err := client.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if typ != coderws.MessageText || string(data) != msg {
		t.Fatalf("echo = %d %q, want text %q", typ, data, msg)
	}
	_ = client.Close(coderws.StatusNormalClosure, "")
}
