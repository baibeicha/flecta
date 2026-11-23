package vault_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/baibeicha/flecta/config/vault"
)

func TestWatchDeliversChanges(t *testing.T) {
	var (
		mu    sync.Mutex
		state = map[string]any{"version": "1"}
	)
	setState := func(v string) {
		mu.Lock()
		state["version"] = v
		mu.Unlock()
	}

	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		fields := make(map[string]any, len(state))
		for k, v := range state {
			fields[k] = v
		}
		mu.Unlock()
		writeKV2(w, fields)
	})
	c := newClient(t, srv, vault.WithWatchInterval(5*time.Millisecond))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	got := make(chan map[string]any, 8)
	done := make(chan error, 1)
	go func() {
		done <- c.Watch(ctx, "", func(m map[string]any) { got <- m })
	}()

	// Первое значение приходит сразу, без ожидания изменения.
	first := waitValue(t, got)
	if first["version"] != "1" {
		t.Fatalf("first delivery = %#v, want version 1", first)
	}

	setState("2")
	second := waitValue(t, got)
	if second["version"] != "2" {
		t.Fatalf("second delivery = %#v, want version 2", second)
	}

	// Несколько тиков без изменений не должны давать доставок.
	time.Sleep(30 * time.Millisecond)
	select {
	case v := <-got:
		t.Fatalf("watch delivered unchanged secret: %#v", v)
	default:
	}

	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("watch returned %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop after cancel")
	}
}

func TestWatchGetError(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusInternalServerError, `{"errors":["boom"]}`)
	})
	c := newClient(t, srv, vault.WithWatchInterval(time.Millisecond))

	err := c.Watch(t.Context(), "app", func(map[string]any) {})
	if err == nil {
		t.Fatal("want error")
	}
	var verr *vault.Error
	if !errors.As(err, &verr) || verr.StatusCode != http.StatusInternalServerError {
		t.Fatalf("want *vault.Error with status 500, got %v", err)
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error %q does not contain vault message", err)
	}
}

func TestWatchNilCallback(t *testing.T) {
	srv := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		writeKV2(w, map[string]any{"ok": "1"})
	})
	c := newClient(t, srv)

	err := c.Watch(t.Context(), "app", nil)
	if err == nil || !strings.Contains(err.Error(), "nil callback") {
		t.Fatalf("want nil callback error, got %v", err)
	}
}
