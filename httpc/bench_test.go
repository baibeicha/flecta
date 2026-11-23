package httpc_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/baibeicha/flecta/httpc"
)

// benchUser — тело ответа бенчмарка; отдельный тип, чтобы не пересекаться
// с фикстурами юнит-тестов пакета.
type benchUser struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// BenchmarkTypedGet — типизированный GET к локальному httptest-серверу:
// сборка запроса, поход по HTTP (keep-alive), декодирование JSON в T.
func BenchmarkTypedGet(b *testing.B) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":7,"name":"ann"}`)
	}))
	b.Cleanup(srv.Close)

	m, err := httpc.NewManager(&httpc.Section{Clients: map[string]httpc.ClientConfig{
		httpc.DefaultClientName: {BaseURL: srv.URL},
	}}, discardLogger())
	if err != nil {
		b.Fatalf("new manager: %v", err)
	}
	client, err := m.Default()
	if err != nil {
		b.Fatalf("default client: %v", err)
	}

	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		got, err := httpc.Get[benchUser](ctx, client, "/users/7")
		if err != nil {
			b.Fatalf("get: %v", err)
		}
		if got.ID != 7 || got.Name != "ann" {
			b.Fatalf("got %+v", got)
		}
	}
}
