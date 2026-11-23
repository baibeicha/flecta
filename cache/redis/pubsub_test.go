package redis_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	cacheredis "github.com/baibeicha/flecta/cache/redis"
)

// ─── unit-тесты публикации и Watch (без сети) ──────────────────────────

func TestBumpPublishesTags(t *testing.T) {
	f := &fakeClient{}
	c := cacheredis.New(f)

	if err := c.Bump(t.Context(), "users", "posts"); err != nil {
		t.Fatalf("bump: %v", err)
	}

	pubs := f.publishCalls()
	if len(pubs) != 2 {
		t.Fatalf("publish calls = %d, want 2", len(pubs))
	}
	wantChannel := "flecta:cache:invalidate"
	want := []any{"users", "posts"}
	for i, pub := range pubs {
		if pub.channel != wantChannel {
			t.Errorf("publish[%d] channel = %q, want %q", i, pub.channel, wantChannel)
		}
		if pub.message != want[i] {
			t.Errorf("publish[%d] message = %v, want %v", i, pub.message, want[i])
		}
	}

	// Пустой Bump не трогает ни версии, ни канал.
	if err := c.Bump(t.Context()); err != nil {
		t.Fatalf("empty bump: %v", err)
	}
	if got := f.publishCalls(); len(got) != 2 {
		t.Fatalf("empty bump published %d messages", len(got)-2)
	}
}

func TestBumpPublishesWithPrefix(t *testing.T) {
	f := &fakeClient{}
	c := cacheredis.New(f, cacheredis.WithPrefix("app:cache:"))

	if err := c.Bump(t.Context(), "users"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	pubs := f.publishCalls()
	if len(pubs) != 1 || pubs[0].channel != "app:cache:invalidate" {
		t.Fatalf("publish calls = %v, want app:cache:invalidate", pubs)
	}
}

func TestBumpPublishError(t *testing.T) {
	boom := errors.New("pubsub is down")
	f := &fakeClient{pubErr: boom}
	c := cacheredis.New(f)

	err := c.Bump(t.Context(), "users")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want publish error", err)
	}
	// Incr уже выполнен: Bump не откатывает версию из-за сбоя публикации.
	if keys := f.incrKeys(); len(keys) != 1 {
		t.Fatalf("incr keys = %v, want one", keys)
	}
}

func TestBumpPublishErrorDoesNotStopRemainingTags(t *testing.T) {
	boom := errors.New("pubsub is down")
	f := &fakeClient{pubErr: boom}
	c := cacheredis.New(f)

	err := c.Bump(t.Context(), "users", "posts")
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want publish error", err)
	}
	if keys := f.incrKeys(); len(keys) != 2 {
		t.Fatalf("incr keys = %v, want two", keys)
	}
	if pubs := f.publishCalls(); len(pubs) != 2 {
		t.Fatalf("publish calls = %v, want two attempts", pubs)
	}
}

func TestBumpIncrErrorSkipsPublish(t *testing.T) {
	boom := errors.New("incr failed")
	f := &fakeClient{incrErr: boom}
	c := cacheredis.New(f)

	if err := c.Bump(t.Context(), "users"); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want incr error", err)
	}
	if pubs := f.publishCalls(); len(pubs) != 0 {
		t.Fatalf("failed bump must not publish: %v", pubs)
	}
}

func TestWatchRejectsNilHandler(t *testing.T) {
	f := &fakeClient{}
	err := cacheredis.New(f).Watch(t.Context(), nil)
	if err == nil {
		t.Fatal("nil handler must fail")
	}
	if subs := f.subscriptions(); len(subs) != 0 {
		t.Fatalf("nil handler must not subscribe: %v", subs)
	}
}

func TestWatchNilClient(t *testing.T) {
	var c *cacheredis.Cache
	err := c.Watch(t.Context(), func(string) {})
	if err == nil {
		t.Fatal("nil cache must fail")
	}
}

func TestWatchSubscribeChannel(t *testing.T) {
	f := &fakeClient{}
	c := cacheredis.New(f, cacheredis.WithPrefix("app:"))

	// fakeClient возвращает nil-подписку: Watch обязан вернуть ошибку, а не
	// паниковать. Заодно проверяется имя канала.
	err := c.Watch(t.Context(), func(string) {})
	if err == nil {
		t.Fatal("nil subscription must fail")
	}
	if subs := f.subscriptions(); !slices.Equal(subs, []string{"app:invalidate"}) {
		t.Fatalf("subscribe channels = %v, want [app:invalidate]", subs)
	}
}

func TestWatchCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	f := &fakeClient{}
	err := cacheredis.New(f).Watch(ctx, func(string) {})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("watch on canceled ctx = %v, want context.Canceled", err)
	}
	if subs := f.subscriptions(); len(subs) != 0 {
		t.Fatalf("canceled watch must not subscribe: %v", subs)
	}
}

// ─── интеграционные тесты pub/sub (FLECTA_TEST_REDIS_ADDR) ─────────────

func TestIntegrationBumpWatch(t *testing.T) {
	c, client, prefix := integrationCache(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	tags := make(chan string, 4)
	watchErr := make(chan error, 1)
	go func() {
		watchErr <- c.Watch(ctx, func(tag string) { tags <- tag })
	}()

	// Client.Subscribe пишет команду, не дожидаясь ack, поэтому перед
	// публикацией убеждаемся, что Redis уже видит подписчика.
	channel := prefix + "invalidate"
	deadline := time.Now().Add(2 * time.Second)
	for {
		counts, err := client.PubSubNumSub(ctx, channel).Result()
		if err != nil {
			t.Fatalf("pubsub numsub: %v", err)
		}
		if counts[channel] > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("watch did not subscribe to %q", channel)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := c.Bump(ctx, "users", "posts"); err != nil {
		t.Fatalf("bump: %v", err)
	}

	got := make([]string, 0, 2)
	for len(got) < 2 {
		select {
		case tag := <-tags:
			got = append(got, tag)
		case err := <-watchErr:
			t.Fatalf("watch stopped before all tags: %v (got %v)", err, got)
		case <-time.After(2 * time.Second):
			t.Fatalf("tags = %v, want [users posts]", got)
		}
	}
	if !slices.Equal(got, []string{"users", "posts"}) {
		t.Fatalf("tags = %v, want [users posts]", got)
	}

	cancel()
	select {
	case err := <-watchErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("watch after cancel = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not stop after ctx cancellation")
	}
}
