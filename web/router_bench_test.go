package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

type nopWriter struct {
	h http.Header
}

func (w *nopWriter) Header() http.Header {
	if w.h == nil {
		w.h = http.Header{}
	}
	return w.h
}

func (w *nopWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *nopWriter) WriteHeader(int)             {}

func newBenchRouter(b *testing.B) *Router {
	b.Helper()
	r := NewRouter()
	r.GET("/users/{id}", func(context.Context) (map[string]string, error) {
		return map[string]string{"id": "1"}, nil
	})
	r.GET("/users/me", func(context.Context) (map[string]string, error) {
		return map[string]string{"me": "1"}, nil
	})
	r.GET("/files/{path...}", func(context.Context) error { return nil })
	if err := r.FreezeDefault(); err != nil {
		b.Fatal(err)
	}
	return r
}

func benchServe(b *testing.B, path string) {
	b.Helper()
	r := newBenchRouter(b)
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := &nopWriter{}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r.ServeHTTP(w, req)
	}
}

// BenchmarkRouterStatic — полный путь: матчинг, scope, вызов, JSON.
func BenchmarkRouterStatic(b *testing.B) { benchServe(b, "/users/me") }

// BenchmarkRouterParam — полный путь с параметром пути.
func BenchmarkRouterParam(b *testing.B) { benchServe(b, "/users/42") }

// BenchmarkMatchStatic — только матчинг статики.
func BenchmarkMatchStatic(b *testing.B) {
	r := newBenchRouter(b)
	segs := splitPath("/users/me")
	var params Params

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		params = params[:0]
		if r.match(http.MethodGet, segs, &params) == nil {
			b.Fatal("no match")
		}
	}
}

// BenchmarkMatchParam — только матчинг с параметром.
func BenchmarkMatchParam(b *testing.B) {
	r := newBenchRouter(b)
	segs := splitPath("/users/42")
	var params Params

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		params = params[:0]
		if r.match(http.MethodGet, segs, &params) == nil {
			b.Fatal("no match")
		}
	}
}

// BenchmarkMatchCatchAll — матчинг catch-all.
func BenchmarkMatchCatchAll(b *testing.B) {
	r := newBenchRouter(b)
	segs := splitPath("/files/a/b/c.txt")
	var params Params

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		params = params[:0]
		if r.match(http.MethodGet, segs, &params) == nil {
			b.Fatal("no match")
		}
	}
}
