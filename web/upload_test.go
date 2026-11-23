package web

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"unicode/utf8"
)

// formPart — одна часть multipart-формы для тестов загрузки.
type formPart struct {
	field       string
	filename    string
	contentType string
	body        string
}

// multipartForm собирает тело multipart/form-data из заданных частей.
func multipartForm(t *testing.T, parts ...formPart) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, part := range parts {
		h := make(textproto.MIMEHeader)
		disposition := `form-data; name="` + part.field + `"`
		if part.filename != "" {
			disposition += `; filename="` + part.filename + `"`
		}
		h.Set("Content-Disposition", disposition)
		if part.contentType != "" {
			h.Set("Content-Type", part.contentType)
		}
		w, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(part.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

// doUpload прогоняет multipart-запрос через роутер.
func doUpload(t *testing.T, h http.Handler, parts ...formPart) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := multipartForm(t, parts...)
	req := httptest.NewRequest(http.MethodPost, "/upload", body)
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSanitizeFilename(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "plain", in: "avatar.txt", want: "avatar.txt"},
		{name: "unix traversal", in: "../avatar.txt", want: "avatar.txt"},
		{name: "deep traversal", in: "../../etc/passwd", want: "passwd"},
		{name: "windows separators", in: `..\..\windows\system32\cmd.exe`, want: "cmd.exe"},
		{name: "control characters", in: "av\x00atar\x1b\r\n.txt", want: "avatar.txt"},
		{name: "dot", in: ".", want: ""},
		{name: "dotdot", in: "..", want: ""},
		{name: "slash", in: "/", want: ""},
		{name: "empty", in: "", want: ""},
		{name: "too long ascii", in: strings.Repeat("a", 300), want: strings.Repeat("a", maxUploadNameLen)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeFilename(tc.in); got != tc.want {
				t.Fatalf("sanitizeFilename(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// Длинное UTF-8-имя обрезается по границе руны и остаётся валидным.
	long := strings.Repeat("файл", 100)
	got := sanitizeFilename(long)
	if len(got) > maxUploadNameLen {
		t.Fatalf("length = %d, want <= %d", len(got), maxUploadNameLen)
	}
	if got == "" || !utf8.ValidString(got) {
		t.Fatalf("truncated name is not valid UTF-8: %q", got)
	}
}

func TestUploadSafeName(t *testing.T) {
	// Значение, созданное вручную, тоже очищается.
	u := &Upload{Filename: "../../etc/passwd"}
	if got := u.SafeName(); got != "passwd" {
		t.Fatalf("SafeName() = %q, want %q", got, "passwd")
	}
	if got := (*Upload)(nil).SafeName(); got != "" {
		t.Fatalf("nil SafeName() = %q", got)
	}
}

func TestUploadFilenameSanitized(t *testing.T) {
	var got uploadIn
	r := uploadRouter(t, &got)

	rec := doUpload(t, r, formPart{
		field:       "avatar",
		filename:    "../../etc/passwd",
		contentType: "text/plain",
		body:        "hello",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status: %d (%s)", rec.Code, rec.Body.String())
	}
	if got.Avatar == nil {
		t.Fatal("avatar is nil")
	}
	if got.Avatar.Filename != "passwd" {
		t.Fatalf("Filename = %q, want %q", got.Avatar.Filename, "passwd")
	}
	if got.Avatar.SafeName() != "passwd" {
		t.Fatalf("SafeName = %q, want %q", got.Avatar.SafeName(), "passwd")
	}
	// Исходное имя из формы остаётся доступным.
	if h := got.Avatar.Header(); h == nil || h.Filename != "passwd" {
		t.Fatalf("Header().Filename = %v", h)
	}
}

func TestUploadMaxBytes(t *testing.T) {
	const limit int64 = 16

	var got uploadIn
	r := uploadRouter(t, &got, UploadConfig{MaxBytes: limit})

	// Ровно лимит — принимается.
	rec := doUpload(t, r, formPart{
		field: "avatar", filename: "a.txt", contentType: "text/plain",
		body: strings.Repeat("x", int(limit)),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("at limit: %d (%s)", rec.Code, rec.Body.String())
	}

	// Больше лимита — 413.
	var over uploadIn
	r = uploadRouter(t, &over, UploadConfig{MaxBytes: limit})
	rec = doUpload(t, r, formPart{
		field: "avatar", filename: "a.txt", contentType: "text/plain",
		body: strings.Repeat("x", int(limit)+1),
	})
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over limit: %d (%s), want 413", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"field":"file"`) || strings.Contains(rec.Body.String(), "too large") {
		t.Fatalf("body: %s", rec.Body.String())
	}
}

func TestUploadAllowedTypes(t *testing.T) {
	cfg := UploadConfig{AllowedTypes: []string{"image/png", "application/pdf; charset=binary"}}

	var got uploadIn
	r := uploadRouter(t, &got, cfg)

	rec := doUpload(t, r, formPart{
		field: "avatar", filename: "a.png", contentType: "image/png", body: "png",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("allowed type: %d (%s)", rec.Code, rec.Body.String())
	}

	var wrong uploadIn
	r = uploadRouter(t, &wrong, cfg)
	rec = doUpload(t, r, formPart{
		field: "avatar", filename: "a.txt", contentType: "text/plain", body: "text",
	})
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("forbidden type: %d (%s), want 415", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"field":"file"`) || strings.Contains(rec.Body.String(), "unsupported") {
		t.Fatalf("body: %s", rec.Body.String())
	}

	// Любой тип при пустом списке.
	var any uploadIn
	r = uploadRouter(t, &any)
	rec = doUpload(t, r, formPart{
		field: "avatar", filename: "a.bin", contentType: "application/octet-stream", body: "bin",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("type without whitelist: %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestUploadMaxFiles(t *testing.T) {
	file := func(field, name string) formPart {
		return formPart{field: field, filename: name, contentType: "text/plain", body: "x"}
	}

	// Превышение MaxFiles — 400, детали не уходят в ответ.
	var got uploadIn
	r := uploadRouter(t, &got, UploadConfig{MaxFiles: 2})
	rec := doUpload(t, r,
		file("avatar", "a.txt"),
		file("docs", "d1.txt"),
		file("docs", "d2.txt"),
	)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("too many files: %d (%s), want 400", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"field":"file"`) || !strings.Contains(body, `"code":"invalid"`) {
		t.Fatalf("body = %s, want field/file code/invalid", body)
	}
	if strings.Contains(body, "too many") {
		t.Fatalf("internal message leaked: %s", body)
	}

	// Ровно лимит — принимается.
	var ok uploadIn
	r = uploadRouter(t, &ok, UploadConfig{MaxFiles: 2})
	rec = doUpload(t, r, file("avatar", "a.txt"), file("docs", "d1.txt"))
	if rec.Code != http.StatusOK {
		t.Fatalf("at limit: %d (%s)", rec.Code, rec.Body.String())
	}

	// Лимит по умолчанию — 10 файлов.
	var over uploadIn
	r = uploadRouter(t, &over)
	parts := make([]formPart, 0, DefaultMaxUploadFiles+1)
	for i := 0; i <= DefaultMaxUploadFiles; i++ {
		parts = append(parts, file("docs", "d.txt"))
	}
	if rec := doUpload(t, r, parts...); rec.Code != http.StatusBadRequest {
		t.Fatalf("default limit: %d, want 400", rec.Code)
	}
}

func TestUploadDefaults(t *testing.T) {
	r := NewRouter()
	if r.upload.MaxBytes != DefaultMaxUploadBytes {
		t.Fatalf("default MaxBytes = %d, want %d", r.upload.MaxBytes, DefaultMaxUploadBytes)
	}
	if r.upload.MaxFiles != DefaultMaxUploadFiles {
		t.Fatalf("default MaxFiles = %d, want %d", r.upload.MaxFiles, DefaultMaxUploadFiles)
	}
	if len(r.upload.AllowedTypes) != 0 {
		t.Fatalf("default AllowedTypes = %v, want empty", r.upload.AllowedTypes)
	}

	// Сервер передаёт лимиты из HTTPSection в роутер.
	srv := NewServer(nil, &HTTPSection{
		MaxUploadBytes:     1024,
		MaxUploadFiles:     3,
		AllowedUploadTypes: []string{"image/png"},
	}, discardLogger())
	if srv.Router().upload.MaxBytes != 1024 {
		t.Fatalf("server MaxBytes = %d, want 1024", srv.Router().upload.MaxBytes)
	}
	if srv.Router().upload.MaxFiles != 3 {
		t.Fatalf("server MaxFiles = %d, want 3", srv.Router().upload.MaxFiles)
	}
	if got := srv.Router().upload.AllowedTypes; len(got) != 1 || got[0] != "image/png" {
		t.Fatalf("server AllowedTypes = %v", got)
	}

	// Нулевое значение в секции заменяется безопасным дефолтом.
	def := NewServer(nil, &HTTPSection{}, discardLogger())
	if def.Router().upload.MaxBytes != DefaultMaxUploadBytes {
		t.Fatalf("default server MaxBytes = %d, want %d", def.Router().upload.MaxBytes, DefaultMaxUploadBytes)
	}
	if def.Router().upload.MaxFiles != DefaultMaxUploadFiles {
		t.Fatalf("default server MaxFiles = %d, want %d", def.Router().upload.MaxFiles, DefaultMaxUploadFiles)
	}
}
