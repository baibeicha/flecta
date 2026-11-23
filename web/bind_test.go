package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type queryIn struct {
	Page  int      `query:"page" default:"1" validate:"min=1"`
	Limit int      `query:"limit" default:"20" validate:"max=100"`
	Tags  []string `query:"tag"`
	Sort  string   `query:"sort" default:"id" validate:"oneof=id name"`
}

func TestBindQueryDefaultsAndTypes(t *testing.T) {
	var got queryIn
	r := NewRouter()
	r.GET("/list", func(_ context.Context, in *queryIn) error {
		got = *in
		return nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := do(r, http.MethodGet, "/list")
	if rec.Code != 204 {
		t.Fatalf("status: %d (%s)", rec.Code, rec.Body.String())
	}
	if got.Page != 1 || got.Limit != 20 || got.Sort != "id" {
		t.Fatalf("defaults: %+v", got)
	}

	rec = do(r, http.MethodGet, "/list?page=3&limit=50&tag=a&tag=b&sort=name")
	if rec.Code != 204 {
		t.Fatalf("status: %d (%s)", rec.Code, rec.Body.String())
	}
	if got.Page != 3 || got.Limit != 50 || got.Sort != "name" || len(got.Tags) != 2 {
		t.Fatalf("bound: %+v", got)
	}
}

type pathIn struct {
	ID  int    `path:"id"`
	Sub string `path:"sub"`
}

func TestBindPathConversion(t *testing.T) {
	var got pathIn
	r := NewRouter()
	r.GET("/items/{id}/{sub}", func(_ context.Context, in *pathIn) error {
		got = *in
		return nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	if rec := do(r, http.MethodGet, "/items/42/x"); rec.Code != 204 {
		t.Fatalf("status: %d (%s)", rec.Code, rec.Body.String())
	}
	if got.ID != 42 || got.Sub != "x" {
		t.Fatalf("path: %+v", got)
	}
}

type headerIn struct {
	Auth string `header:"Authorization"`
	Lang string `header:"Accept-Language" default:"en"`
}

func TestBindHeadersAndCookie(t *testing.T) {
	var got headerIn
	r := NewRouter()
	r.GET("/me", func(_ context.Context, in *headerIn) error {
		got = *in
		return nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer x")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if got.Auth != "Bearer x" || got.Lang != "en" {
		t.Fatalf("headers: %+v", got)
	}
}

type createIn struct {
	Body struct {
		Name string `json:"name" validate:"required"`
		Age  int    `json:"age" validate:"min=18"`
	} `body:""`
}

func TestBindBodyValidation(t *testing.T) {
	r := NewRouter()
	r.POST("/users", func(_ context.Context, in *createIn) (map[string]any, error) {
		return map[string]any{"name": in.Body.Name, "age": in.Body.Age}, nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{"name":"Ann","age":30}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status: %d (%s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"Ann"`) {
		t.Fatalf("body: %s", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{"age":10}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("want 400, got %d (%s)", rec.Code, rec.Body.String())
	}
	for _, want := range []string{`"field":"name"`, `"field":"age"`, `"code":"invalid"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("missing %q: %s", want, rec.Body.String())
		}
	}
}

func TestBindBodyUnknownField(t *testing.T) {
	r := NewRouter()
	r.POST("/users", func(_ context.Context, in *createIn) error { return nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/users", strings.NewReader(`{"name":"A","typo":1}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("want 400, got %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// Наружу — только имя поля и код: текст декодера не раскрывает схему.
	if !strings.Contains(body, `"field":"Body"`) || !strings.Contains(body, `"code":"invalid"`) {
		t.Fatalf("body = %s, want field Body and code invalid", body)
	}
	for _, leak := range []string{"typo", "unknown", "json"} {
		if strings.Contains(strings.ToLower(body), leak) {
			t.Fatalf("decoder detail %q leaked: %s", leak, body)
		}
	}
}

func TestBindInputTypeErrors(t *testing.T) {
	type twoBodies struct {
		A struct{} `body:""`
		B struct{} `body:""`
	}
	type badBody struct {
		A string `body:""`
	}
	type conflicting struct {
		A string `path:"a" query:"a"`
	}

	for name, h := range map[string]any{
		"two bodies": func(context.Context, *twoBodies) error { return nil },
		"bad body":   func(context.Context, *badBody) error { return nil },
		"conflict":   func(context.Context, *conflicting) error { return nil },
	} {
		r := NewRouter()
		r.POST("/x", h)
		if err := r.FreezeDefault(); err == nil {
			t.Fatalf("%s: want registration error", name)
		}
	}
}

func TestJSONResponse(t *testing.T) {
	r := NewRouter()
	r.GET("/user", func(context.Context) (map[string]string, error) {
		return map[string]string{"name": "Ann"}, nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := do(r, http.MethodGet, "/user")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["name"] != "Ann" {
		t.Fatalf("body: %s (%v)", rec.Body.String(), err)
	}
}

func TestCreatedAndNoContent(t *testing.T) {
	r := NewRouter()
	r.POST("/users", func(context.Context) (ResponseBody, error) {
		return Created("/users/1", map[string]string{"id": "1"}), nil
	})
	r.DELETE("/users/{id}", func(context.Context) error { return nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := do(r, http.MethodPost, "/users")
	if rec.Code != 201 || rec.Header().Get("Location") != "/users/1" {
		t.Fatalf("created: %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	rec = do(r, http.MethodDelete, "/users/1")
	if rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
}

func TestErrorMessage(t *testing.T) {
	r := NewRouter()
	r.GET("/missing", func(context.Context) (any, error) {
		return nil, NotFound("user not found")
	})
	r.GET("/boom", func(context.Context) error {
		return errors.New("secret internal detail")
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	rec := do(r, http.MethodGet, "/missing")
	if rec.Code != 404 || !strings.Contains(rec.Body.String(), "user not found") {
		t.Fatalf("404: %d %s", rec.Code, rec.Body.String())
	}

	rec = do(r, http.MethodGet, "/boom")
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("500 leak: %d %s", rec.Code, rec.Body.String())
	}
}

type customResult struct{}

func (customResult) Write(w http.ResponseWriter, _ *http.Request) error {
	w.Header().Set("X-Custom", "1")
	w.WriteHeader(http.StatusTeapot)
	return nil
}

func TestCustomResult(t *testing.T) {
	r := NewRouter()
	r.GET("/teapot", func(context.Context) (Result, error) { return customResult{}, nil })
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	rec := do(r, http.MethodGet, "/teapot")
	if rec.Code != http.StatusTeapot || rec.Header().Get("X-Custom") != "1" {
		t.Fatalf("result: %d %q", rec.Code, rec.Header().Get("X-Custom"))
	}
}

type uploadIn struct {
	Avatar *Upload   `file:"avatar" validate:"required"`
	Docs   []*Upload `file:"docs"`
}

func multipartBody(t *testing.T, files map[string]string) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for field, content := range files {
		fw, err := mw.CreateFormFile(field, field+".txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, mw.FormDataContentType()
}

func uploadRouter(t *testing.T, got *uploadIn, cfg ...UploadConfig) http.Handler {
	t.Helper()
	r := NewRouter()
	if len(cfg) > 0 {
		r.SetUploadConfig(cfg[0])
	}
	r.POST("/upload", func(_ context.Context, in *uploadIn) (map[string]any, error) {
		*got = *in
		if in.Avatar != nil {
			if _, err := in.Avatar.ReadAll(); err != nil {
				return nil, err
			}
		}
		return map[string]any{"ok": true}, nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestUploadBinding(t *testing.T) {
	body, contentType := multipartBody(t, map[string]string{"avatar": "hello", "docs": "doc"})

	var got uploadIn
	r := uploadRouter(t, &got)

	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status: %d (%s)", rec.Code, rec.Body.String())
	}
	if got.Avatar == nil || got.Avatar.Filename != "avatar.txt" || got.Avatar.Size != 5 {
		t.Fatalf("avatar: %+v", got.Avatar)
	}
	data, err := got.Avatar.ReadAll()
	if err != nil || string(data) != "hello" {
		t.Fatalf("avatar content: %q %v", data, err)
	}
	if len(got.Docs) != 1 || got.Docs[0].Filename != "docs.txt" {
		t.Fatalf("docs: %+v", got.Docs)
	}
}

func TestUploadRequired(t *testing.T) {
	body, contentType := multipartBody(t, map[string]string{"docs": "doc"})

	var got uploadIn
	r := uploadRouter(t, &got)

	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"field":"Avatar"`) || !strings.Contains(rec.Body.String(), `"code":"invalid"`) {
		t.Fatalf("want 400 about Avatar, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestUploadWrongContentType(t *testing.T) {
	var got uploadIn
	r := uploadRouter(t, &got)

	req := httptest.NewRequest(http.MethodPost, "/upload", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"field":"file"`) || strings.Contains(rec.Body.String(), "multipart") {
		t.Fatalf("want 400 about file without protocol text, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestUploadTooLarge(t *testing.T) {
	body, contentType := multipartBody(t, map[string]string{"avatar": strings.Repeat("x", 4096)})

	var got uploadIn
	r := uploadRouter(t, &got)

	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	req.Body = http.MaxBytesReader(rec, req.Body, 64)
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("want 413, got %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"code":"invalid"`) || strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("413 body leaks details: %s", rec.Body.String())
	}
}
