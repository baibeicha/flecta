package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func testRouter(t *testing.T, setup func(r *Router)) *Router {
	t.Helper()
	r := NewRouter()
	if setup != nil {
		setup(r)
	}
	if err := r.Freeze(func(rt *Route) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Route", rt.Pattern)
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprint(w, rt.Pattern)
		})
	}); err != nil {
		t.Fatalf("freeze: %v", err)
	}
	return r
}

func do(r http.Handler, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestMatchStaticAndParams(t *testing.T) {
	r := testRouter(t, func(r *Router) {
		r.GET("/users", func(context.Context) error { return nil })
		r.GET("/users/{id}", func(context.Context, *struct {
			ID string `path:"id"`
		}) error {
			return nil
		})
	})

	if rec := do(r, http.MethodGet, "/users"); rec.Code != 200 || rec.Header().Get("X-Route") != "/users" {
		t.Fatalf("static: %d %q", rec.Code, rec.Header().Get("X-Route"))
	}
	if rec := do(r, http.MethodGet, "/users/42"); rec.Code != 200 || rec.Header().Get("X-Route") != "/users/{id}" {
		t.Fatalf("param: %d %q", rec.Code, rec.Header().Get("X-Route"))
	}
	if rec := do(r, http.MethodGet, "/users/42/extra"); rec.Code != 404 {
		t.Fatalf("want 404, got %d", rec.Code)
	}
}

func TestStaticBeatsParam(t *testing.T) {
	r := testRouter(t, func(r *Router) {
		r.GET("/users/{id}", func(context.Context) error { return nil })
		r.GET("/users/me", func(context.Context) error { return nil })
	})
	rec := do(r, http.MethodGet, "/users/me")
	if got := rec.Header().Get("X-Route"); got != "/users/me" {
		t.Fatalf("static must win: %q", got)
	}
}

func TestBacktracking(t *testing.T) {
	r := testRouter(t, func(r *Router) {
		r.GET("/a/b/d", func(context.Context) error { return nil })
		r.GET("/a/{x}/c", func(context.Context) error { return nil })
	})
	rec := do(r, http.MethodGet, "/a/b/c")
	if rec.Code != 200 || rec.Header().Get("X-Route") != "/a/{x}/c" {
		t.Fatalf("backtracking failed: %d %q", rec.Code, rec.Header().Get("X-Route"))
	}
}

func TestCatchAll(t *testing.T) {
	r := testRouter(t, func(r *Router) {
		r.GET("/files/{path...}", func(context.Context) error { return nil })
	})
	rec := do(r, http.MethodGet, "/files/a/b/c.txt")
	if rec.Code != 200 || rec.Header().Get("X-Route") != "/files/{path...}" {
		t.Fatalf("catch-all: %d", rec.Code)
	}
}

func TestParamsFromContext(t *testing.T) {
	var got Params
	r := NewRouter()
	r.GET("/users/{id}/posts/{postID}", func(ctx context.Context) error {
		got = ParamsFrom(ctx)
		return nil
	})
	if err := r.Freeze(func(rt *Route) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			out := rt.spec.fn.Call([]reflect.Value{reflect.ValueOf(req.Context())})
			if e, ok := out[0].Interface().(error); ok && e != nil {
				t.Errorf("handler: %v", e)
			}
		})
	}); err != nil {
		t.Fatal(err)
	}
	_ = do(r, http.MethodGet, "/users/7/posts/9")
	if got.Get("id") != "7" || got.Get("postID") != "9" {
		t.Fatalf("params: %v", got)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	r := testRouter(t, func(r *Router) {
		r.GET("/users", func(context.Context) error { return nil })
	})
	rec := do(r, http.MethodPost, "/users")
	if rec.Code != 405 {
		t.Fatalf("want 405, got %d", rec.Code)
	}
	allow := rec.Header().Get("Allow")
	if !strings.Contains(allow, "GET") || !strings.Contains(allow, "HEAD") {
		t.Fatalf("Allow: %q", allow)
	}
}

func TestHeadFallsBackToGet(t *testing.T) {
	r := testRouter(t, func(r *Router) {
		r.GET("/ping", func(context.Context) error { return nil })
	})
	if rec := do(r, http.MethodHead, "/ping"); rec.Code != 200 {
		t.Fatalf("HEAD: %d", rec.Code)
	}
}

func TestTrailingSlash(t *testing.T) {
	r := testRouter(t, func(r *Router) {
		r.GET("/users", func(context.Context) error { return nil })
	})
	if rec := do(r, http.MethodGet, "/users/"); rec.Code != 200 {
		t.Fatalf("trailing slash: %d", rec.Code)
	}
}

func TestRouteErrors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(r *Router)
		want  string
	}{
		{"duplicate", func(r *Router) {
			h := func(context.Context) error { return nil }
			r.GET("/x", h)
			r.GET("/x", h)
		}, "duplicate"},
		{"param conflict", func(r *Router) {
			h := func(context.Context) error { return nil }
			r.GET("/users/{id}", h)
			r.GET("/users/{userID}", h)
		}, "conflicts"},
		{"catch-all not last", func(r *Router) {
			r.GET("/files/{path...}/x", func(context.Context) error { return nil })
		}, "catch-all"},
		{"bad handler", func(r *Router) {
			r.GET("/x", func() {})
		}, "handler"},
		{"variadic handler", func(r *Router) {
			r.GET("/x", func(context.Context, ...int) error { return nil })
		}, "variadic"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := NewRouter()
			tc.setup(r)
			err := r.Freeze(func(*Route) http.Handler { return http.NotFoundHandler() })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func TestGroupPrefixAndMiddleware(t *testing.T) {
	var order []string
	mw := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, req)
			})
		}
	}

	r := NewRouter()
	r.Use(mw("global"))
	g := r.Group("/api", mw("group"))
	g.GET("/users", func(context.Context) error { return nil }, mw("route"))
	if err := r.Freeze(func(rt *Route) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			order = append(order, "handler")
		})
	}); err != nil {
		t.Fatal(err)
	}

	if rec := do(r, http.MethodGet, "/api/users"); rec.Code != 200 {
		t.Fatalf("group route: %d", rec.Code)
	}
	got := strings.Join(order, ",")
	if got != "global,group,route,handler" {
		t.Fatalf("order: %s", got)
	}
}

func TestMiddlewareOrderingByID(t *testing.T) {
	var order []string
	mw := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, req)
			})
		}
	}

	r := NewRouter()
	r.RegisterMiddleware(MWRecover, mw("recover"))
	r.RegisterMiddleware(MWScope, mw("scope"))
	r.Use(mw("a"), mw("b"))
	r.UseAfter(MWRecover, mw("after-recover"))
	r.UseBefore(MWScope, mw("before-scope"))
	r.GET("/x", func(context.Context) error { return nil })
	if err := r.Freeze(func(*Route) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			order = append(order, "handler")
		})
	}); err != nil {
		t.Fatal(err)
	}
	_ = do(r, http.MethodGet, "/x")

	want := "recover,after-recover,before-scope,scope,a,b,handler"
	if got := strings.Join(order, ","); got != want {
		t.Fatalf("order:\n got %s\nwant %s", got, want)
	}
}

func TestMiddlewaresList(t *testing.T) {
	r := NewRouter()
	r.Use(func(next http.Handler) http.Handler { return next })
	if got := r.Middlewares(); len(got) != 1 || got[0] != "user-0" {
		t.Fatalf("ids: %v", got)
	}
}

func TestGlobalMiddlewareSeesNotFound(t *testing.T) {
	r := NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Global", "1")
			next.ServeHTTP(w, req)
		})
	})
	r.GET("/exists", func(context.Context) error { return nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := do(r, http.MethodGet, "/missing")
	if rec.Code != 404 || rec.Header().Get("X-Global") != "1" {
		t.Fatalf("404 chain: %d %q", rec.Code, rec.Header().Get("X-Global"))
	}
}

func TestGlobalMiddlewareSeesMethodNotAllowed(t *testing.T) {
	r := NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	r.GET("/users", func(context.Context) error { return nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := do(r, http.MethodOptions, "/users")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight through 405 chain: %d", rec.Code)
	}
}

func TestStatic(t *testing.T) {
	root := t.TempDir()
	public := filepath.Join(root, "public")
	if err := os.MkdirAll(filepath.Join(public, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(public, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("hello.txt", "hello static")
	writeFile(filepath.Join("sub", "nested.txt"), "nested")
	// Файл рядом с корнем раздачи: запрос с ".." не должен до него добраться.
	if err := os.WriteFile(filepath.Join(root, "secret.txt"), []byte("TOP SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}

	r := NewRouter()
	r.Static("/assets", public)
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	if rec := do(r, http.MethodGet, "/assets/hello.txt"); rec.Code != 200 || rec.Body.String() != "hello static" {
		t.Fatalf("file: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(r, http.MethodGet, "/assets/sub/nested.txt"); rec.Code != 200 || rec.Body.String() != "nested" {
		t.Fatalf("nested file: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(r, http.MethodGet, "/assets/missing.txt"); rec.Code != http.StatusNotFound {
		t.Fatalf("missing file: %d, want 404", rec.Code)
	}
	if rec := do(r, http.MethodGet, "/assets"); rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/assets/" {
		t.Fatalf("prefix redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	for _, path := range []string{
		"/assets/../secret.txt",
		"/assets/%2e%2e/secret.txt",
		"/assets/..%2fsecret.txt",
		"/assets/sub/../../secret.txt",
	} {
		rec := do(r, http.MethodGet, path)
		if strings.Contains(rec.Body.String(), "TOP SECRET") {
			t.Fatalf("%s escaped %s: %d %q", path, public, rec.Code, rec.Body.String())
		}
	}
}

func TestStaticNoDirectoryListing(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>root</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "nested.txt"), []byte("nested"), 0o600); err != nil {
		t.Fatal(err)
	}

	r := NewRouter()
	r.Static("/assets", dir)
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	// index.html отдаётся для корня раздачи и получает защитные заголовки.
	rec := do(r, http.MethodGet, "/assets/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "root") {
		t.Fatalf("index: %d %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	// Листинг каталога выключен: каталог без index.html — 404, а не HTML-список.
	rec = do(r, http.MethodGet, "/assets/sub/")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("directory listing: %d (%q), want 404", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "nested.txt") {
		t.Fatalf("directory listing leaked entries: %q", rec.Body.String())
	}

	// Файл в таком каталоге по-прежнему доступен.
	if rec := do(r, http.MethodGet, "/assets/sub/nested.txt"); rec.Code != http.StatusOK || rec.Body.String() != "nested" {
		t.Fatalf("file in directory: %d %q", rec.Code, rec.Body.String())
	}
}

func TestStaticAtRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.txt"), []byte("root index"), 0o600); err != nil {
		t.Fatal(err)
	}

	r := NewRouter()
	r.Static("/", dir)
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	if rec := do(r, http.MethodGet, "/index.txt"); rec.Code != 200 || rec.Body.String() != "root index" {
		t.Fatalf("root file: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(r, http.MethodGet, "/missing.txt"); rec.Code != http.StatusNotFound {
		t.Fatalf("root 404: %d", rec.Code)
	}
}

func TestStaticNoSymlinks(t *testing.T) {
	root := t.TempDir()
	public := filepath.Join(root, "public")
	if err := os.MkdirAll(public, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(public, "hello.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret.txt")
	if err := os.WriteFile(secret, []byte("TOP SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Симлинк на файл снаружи каталога раздачи.
	if err := os.Symlink(secret, filepath.Join(public, "link.txt")); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	// Симлинк на каталог снаружи: ".." и промежуточные компоненты тоже запрещены.
	if err := os.Symlink(root, filepath.Join(public, "out")); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}
	// Симлинк внутри каталога раздачи не отдаётся: правило единое.
	if err := os.Symlink(filepath.Join(public, "hello.txt"), filepath.Join(public, "alias.txt")); err != nil {
		t.Skipf("symlinks are unavailable: %v", err)
	}

	r := NewRouter()
	r.Static("/assets", public)
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	// Обычный файл по-прежнему отдаётся.
	if rec := do(r, http.MethodGet, "/assets/hello.txt"); rec.Code != 200 || rec.Body.String() != "hello" {
		t.Fatalf("regular file: %d %q", rec.Code, rec.Body.String())
	}

	for _, path := range []string{
		"/assets/link.txt",
		"/assets/alias.txt",
		"/assets/out/secret.txt",
		"/assets/out/../secret.txt",
	} {
		rec := do(r, http.MethodGet, path)
		if strings.Contains(rec.Body.String(), "TOP SECRET") || strings.Contains(rec.Body.String(), "hello") {
			t.Fatalf("%s followed a symlink: %d %q", path, rec.Code, rec.Body.String())
		}
		want := http.StatusNotFound
		if strings.Contains(path, "..") {
			want = http.StatusBadRequest
		}
		if rec.Code != want {
			t.Fatalf("%s: status %d, want %d", path, rec.Code, want)
		}
	}
}

func TestStaticEDirValidation(t *testing.T) {
	r := NewRouter()
	if err := r.StaticE("/static", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing dir must be an error")
	}

	file := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.StaticE("/static", file); err == nil {
		t.Fatal("file instead of dir must be an error")
	}

	dir := t.TempDir()
	if err := r.StaticE("/static", dir); err != nil {
		t.Fatalf("existing dir: %v", err)
	}

	t.Run("Static panics on missing dir", func(t *testing.T) {
		defer func() {
			if recover() == nil {
				t.Fatal("Static must panic on missing dir")
			}
		}()
		NewRouter().Static("/static", filepath.Join(t.TempDir(), "absent"))
	})
}

func TestRouterRejectsDotDotSegments(t *testing.T) {
	r := testRouter(t, func(r *Router) {
		r.GET("/{file...}", func(context.Context) error { return nil })
	})
	for _, path := range []string{"/%2e%2e/secret", "/a/../b"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400", path, rec.Code)
		}
	}
	rec := do(r, http.MethodGet, "/ok/file.txt")
	if rec.Code != http.StatusOK {
		t.Fatalf("normal path: %d", rec.Code)
	}
}
