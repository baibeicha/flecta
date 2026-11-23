package redis

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/redis/go-redis/v9"
)

func TestWatchMessages(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch := make(chan *redis.Message, 3)
	ch <- nil // nil-сообщения пропускаются
	ch <- &redis.Message{Payload: "users"}
	ch <- &redis.Message{Payload: "posts"}

	var got []string
	err := watchMessages(ctx, ch, func(tag string) {
		got = append(got, tag)
		if len(got) == 2 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("watchMessages after cancel = %v, want context.Canceled", err)
	}
	if !slices.Equal(got, []string{"users", "posts"}) {
		t.Fatalf("tags = %v, want [users posts]", got)
	}
}

func TestWatchMessagesClosedSubscription(t *testing.T) {
	ch := make(chan *redis.Message)
	close(ch)

	err := watchMessages(context.Background(), ch, func(string) {})
	if err == nil {
		t.Fatal("closed subscription must fail")
	}
}

func TestWatchMessagesCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := watchMessages(ctx, make(chan *redis.Message), func(string) {
		t.Error("handler must not be called after ctx cancellation")
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx = %v, want context.Canceled", err)
	}
}
