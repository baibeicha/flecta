package websocket_test

import (
	"context"
	jsonv2 "encoding/json/v2"
	"sort"
	"testing"
	"time"

	coderws "github.com/coder/websocket"

	"github.com/baibeicha/flecta/web"
	"github.com/baibeicha/flecta/web/websocket"
)

// hubEnv — тестовый сервер с хендлером хаба. Каждое соединение регистрируется в
// комнате из пути и складывает свой ID в registered.
type hubEnv struct {
	hub        *websocket.Hub
	addr       string
	registered chan string
}

// newHubEnv поднимает хаб с read-loop хендлером.
func newHubEnv(t *testing.T, hub *websocket.Hub) *hubEnv {
	t.Helper()
	env := &hubEnv{hub: hub, registered: make(chan string, 64)}
	r := web.NewRouter()
	r.GET("/ws/{room}", func(ctx context.Context) error {
		room := web.ParamsFrom(ctx).Get("room")
		return hub.Handle(ctx, room, func(ctx context.Context, c *websocket.Client) error {
			env.registered <- c.ID
			for {
				if _, err := c.Read(ctx); err != nil {
					return nil
				}
			}
		})
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	env.addr = serveRoutes(t, r)
	t.Cleanup(func() { _ = hub.Close() })
	return env
}

// dialRoom подключается к /ws/{room}.
func dialRoom(t *testing.T, ctx context.Context, addr, room string) *coderws.Conn {
	t.Helper()
	client, _, err := coderws.Dial(ctx, "ws://"+addr+"/ws/"+room, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", room, err)
	}
	t.Cleanup(func() { _ = client.CloseNow() })
	return client
}

// waitRegistered ждёт регистрации n клиентов и возвращает их ID.
func waitRegistered(t *testing.T, ctx context.Context, env *hubEnv, n int) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for len(ids) < n {
		select {
		case id := <-env.registered:
			ids = append(ids, id)
		case <-ctx.Done():
			t.Fatalf("registration timeout, got %d of %d", len(ids), n)
		}
	}
	return ids
}

// readText читает одно сообщение с таймаутом d.
func readText(ctx context.Context, c *coderws.Conn, d time.Duration) (string, error) {
	rctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	_, data, err := c.Read(rctx)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// waitFor ждёт выполнения условия.
func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: not reached in %v", what, timeout)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestHubBroadcastByRoom(t *testing.T) {
	hub := websocket.NewHub()
	env := newHubEnv(t, hub)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	alpha1 := dialRoom(t, ctx, env.addr, "alpha")
	alpha2 := dialRoom(t, ctx, env.addr, "alpha")
	beta := dialRoom(t, ctx, env.addr, "beta")
	waitRegistered(t, ctx, env, 3)

	if got := hub.Count("alpha"); got != 2 {
		t.Fatalf("Count(alpha) = %d, want 2", got)
	}
	if got := hub.Count("beta"); got != 1 {
		t.Fatalf("Count(beta) = %d, want 1", got)
	}

	if n := hub.Broadcast("alpha", []byte("hello alpha")); n != 2 {
		t.Fatalf("Broadcast(alpha) = %d, want 2", n)
	}
	for i, client := range []*coderws.Conn{alpha1, alpha2} {
		msg, err := readText(ctx, client, 3*time.Second)
		if err != nil {
			t.Fatalf("alpha[%d] read: %v", i, err)
		}
		if msg != "hello alpha" {
			t.Fatalf("alpha[%d] got %q, want %q", i, msg, "hello alpha")
		}
	}

	// Клиент из другой комнаты не должен получить broadcast.
	if msg, err := readText(ctx, beta, 200*time.Millisecond); err == nil {
		t.Fatalf("beta received %q broadcast addressed to alpha", msg)
	}

	if n := hub.Broadcast("nobody", []byte("x")); n != 0 {
		t.Fatalf("Broadcast(empty room) = %d, want 0", n)
	}
}

func TestHubPresence(t *testing.T) {
	hub := websocket.NewHub()
	env := newHubEnv(t, hub)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Регистрируем клиентов по одному, ожидая presence после каждого dial:
	// порядок ID в registered тогда совпадает с порядком dial.
	alpha1 := dialRoom(t, ctx, env.addr, "alpha")
	waitFor(t, 5*time.Second, "alpha count 1", func() bool { return hub.Count("alpha") == 1 })
	_ = dialRoom(t, ctx, env.addr, "alpha")
	waitFor(t, 5*time.Second, "alpha count 2", func() bool { return hub.Count("alpha") == 2 })
	_ = dialRoom(t, ctx, env.addr, "beta")
	waitFor(t, 5*time.Second, "beta count 1", func() bool { return hub.Count("beta") == 1 })

	ids := waitRegistered(t, ctx, env, 3)
	alphaIDs := append([]string(nil), ids[:2]...)
	sort.Strings(alphaIDs)

	members := hub.Members("alpha")
	sort.Strings(members)
	if len(members) != 2 {
		t.Fatalf("Members(alpha) = %v, want 2 IDs", members)
	}
	if members[0] != alphaIDs[0] || members[1] != alphaIDs[1] {
		t.Fatalf("Members(alpha) = %v, want %v", members, alphaIDs)
	}
	if got := hub.Count("alpha"); got != 2 {
		t.Fatalf("Count(alpha) = %d, want 2", got)
	}
	if got := hub.Members("empty"); len(got) != 0 {
		t.Fatalf("Members(empty) = %v, want empty", got)
	}

	// Штатное закрытие клиента убирает его из presence.
	if err := alpha1.Close(coderws.StatusNormalClosure, ""); err != nil {
		t.Fatalf("close client: %v", err)
	}
	waitFor(t, 5*time.Second, "alpha count 1 after client close", func() bool {
		return hub.Count("alpha") == 1
	})

	remaining := hub.Members("alpha")
	if len(remaining) != 1 {
		t.Fatalf("Members(alpha) after close = %v, want 1 ID", remaining)
	}
	if remaining[0] != alphaIDs[0] && remaining[0] != alphaIDs[1] {
		t.Fatalf("remaining ID %q is not one of %v", remaining[0], alphaIDs)
	}
}

func TestHubServerSendJSON(t *testing.T) {
	hub := websocket.NewHub()
	type welcome struct {
		ID   string `json:"id"`
		Room string `json:"room"`
	}

	r := web.NewRouter()
	r.GET("/ws/{room}", func(ctx context.Context) error {
		room := web.ParamsFrom(ctx).Get("room")
		return hub.Handle(ctx, room, func(ctx context.Context, c *websocket.Client) error {
			if err := c.SendJSON(welcome{ID: c.ID, Room: c.Room}); err != nil {
				return err
			}
			for {
				if _, err := c.Read(ctx); err != nil {
					return nil
				}
			}
		})
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	addr := serveRoutes(t, r)
	t.Cleanup(func() { _ = hub.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := dialRoom(t, ctx, addr, "alpha")

	msg, err := readText(ctx, client, 3*time.Second)
	if err != nil {
		t.Fatalf("read welcome: %v", err)
	}
	var got welcome
	if err := jsonv2.Unmarshal([]byte(msg), &got); err != nil {
		t.Fatalf("unmarshal welcome %q: %v", msg, err)
	}
	if got.Room != "alpha" {
		t.Fatalf("welcome room = %q, want alpha", got.Room)
	}
	members := hub.Members("alpha")
	if len(members) != 1 || members[0] != got.ID {
		t.Fatalf("Members(alpha) = %v, client ID = %q", members, got.ID)
	}
}

// TestHubSlowClientDoesNotBlock проверяет политику переполнения: клиент, который
// не читает исходящие сообщения, в какой-то момент отключается, а Broadcast при
// этом не блокируется.
func TestHubSlowClientDoesNotBlock(t *testing.T) {
	hub := websocket.NewHub(websocket.WithSendBuffer(2))
	env := newHubEnv(t, hub)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	_ = dialRoom(t, ctx, env.addr, "slow")
	waitRegistered(t, ctx, env, 1)

	payload := make([]byte, 1<<20)
	var worst time.Duration
	for i := 0; i < 20 && hub.Count("slow") > 0; i++ {
		start := time.Now()
		_ = hub.Broadcast("slow", payload)
		if elapsed := time.Since(start); elapsed > worst {
			worst = elapsed
		}
	}
	if worst > time.Second {
		t.Fatalf("Broadcast blocked for %v on a slow client", worst)
	}

	waitFor(t, 10*time.Second, "slow client dropped", func() bool {
		return hub.Count("slow") == 0
	})
	if n := hub.Broadcast("slow", []byte("after drop")); n != 0 {
		t.Fatalf("Broadcast to empty room = %d, want 0", n)
	}
}

func TestHubSendBeforeReturn(t *testing.T) {
	hub := websocket.NewHub()
	r := web.NewRouter()
	r.GET("/ws/{room}", func(ctx context.Context) error {
		room := web.ParamsFrom(ctx).Get("room")
		return hub.Handle(ctx, room, func(_ context.Context, c *websocket.Client) error {
			if err := c.Send([]byte("bye")); err != nil {
				return err
			}
			return c.SendJSON(map[string]string{"reason": "done"})
		})
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	addr := serveRoutes(t, r)
	t.Cleanup(func() { _ = hub.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := dialRoom(t, ctx, addr, "alpha")

	first, err := readText(ctx, client, 5*time.Second)
	if err != nil {
		t.Fatalf("read first message: %v", err)
	}
	if first != "bye" {
		t.Fatalf("first message = %q, want %q", first, "bye")
	}
	second, err := readText(ctx, client, 5*time.Second)
	if err != nil {
		t.Fatalf("read second message: %v", err)
	}
	if second != `{"reason":"done"}` {
		t.Fatalf("second message = %q", second)
	}
}

func TestHubClientCloseCode(t *testing.T) {
	hub := websocket.NewHub()
	r := web.NewRouter()
	r.GET("/ws/{room}", func(ctx context.Context) error {
		room := web.ParamsFrom(ctx).Get("room")
		return hub.Handle(ctx, room, func(_ context.Context, c *websocket.Client) error {
			return c.Close(int(websocket.StatusPolicyViolation), "policy")
		})
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	addr := serveRoutes(t, r)
	t.Cleanup(func() { _ = hub.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := dialRoom(t, ctx, addr, "alpha")

	rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
	defer rcancel()
	_, _, err := client.Read(rctx)
	if err == nil {
		t.Fatal("client read succeeded after server Close")
	}
	if got := coderws.CloseStatus(err); got != websocket.StatusPolicyViolation {
		t.Fatalf("close code = %v, want %v (err: %v)", got, websocket.StatusPolicyViolation, err)
	}
}

func TestHubClose(t *testing.T) {
	hub := websocket.NewHub()
	env := newHubEnv(t, hub)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	alpha := dialRoom(t, ctx, env.addr, "alpha")
	beta := dialRoom(t, ctx, env.addr, "beta")
	waitRegistered(t, ctx, env, 2)

	if err := hub.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := hub.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	if got := hub.Count("alpha"); got != 0 {
		t.Fatalf("Count(alpha) after Close = %d, want 0", got)
	}
	if got := hub.Members("beta"); len(got) != 0 {
		t.Fatalf("Members(beta) after Close = %v, want empty", got)
	}
	if n := hub.Broadcast("alpha", []byte("x")); n != 0 {
		t.Fatalf("Broadcast after Close = %d, want 0", n)
	}

	for i, client := range []*coderws.Conn{alpha, beta} {
		if msg, err := readText(ctx, client, 5*time.Second); err == nil {
			t.Fatalf("client[%d] read %q after hub Close, want error", i, msg)
		}
	}
}
