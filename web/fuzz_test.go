package web

import (
	"strings"
	"testing"
)

func FuzzParsePattern(f *testing.F) {
	for _, seed := range []string{"/", "/users/42", "/users/{id}", "/files/{path...}", "/a/b/c"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, p string) {
		segs, err := parsePattern(p)
		if err != nil {
			return
		}
		if !strings.HasPrefix(p, "/") {
			t.Fatalf("parsePattern accepted pattern without leading slash: %q", p)
		}
		for i, s := range segs {
			if s.wild && i != len(segs)-1 {
				t.Fatalf("catch-all not last in %q", p)
			}
			if !s.wild && s.param == "" && s.lit == "" {
				t.Fatalf("empty segment in %q index %d", p, i)
			}
		}
	})
}

func FuzzSanitizeFilename(f *testing.F) {
	for _, seed := range []string{"report.pdf", "../../etc/passwd", "a/b\\c.txt", "..", "", "имя.txt"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		got := sanitizeFilename(name)
		if strings.ContainsAny(got, "/\\\x00\r\n") || got == ".." || got == "." {
			t.Fatalf("unsafe sanitized name %q from %q", got, name)
		}
		if len(got) > 255 {
			t.Fatalf("sanitized name too long: %d", len(got))
		}
		if sanitizeFilename(got) != got {
			t.Fatalf("sanitizeFilename is not idempotent: %q -> %q", got, sanitizeFilename(got))
		}
	})
}

func FuzzTrustedHosts(f *testing.F) {
	for _, seed := range []string{"example.com", "a.example.com", "example.com:443", "", "*.example.com"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, host string) {
		list := newHostList([]string{"*.example.com"})
		normalized := normalizeHost(host)
		got := list.allows(normalized)
		if normalized == "example.com" && got {
			t.Fatalf("wildcard must not match apex: %q", host)
		}
		if got {
			if normalized == "example.com" || !strings.HasSuffix(normalized, ".example.com") {
				t.Fatalf("wildcard matched wrong host %q", host)
			}
		}
	})
}
