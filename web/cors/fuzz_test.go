package cors

import (
	"strings"
	"testing"
)

func FuzzParseOrigin(f *testing.F) {
	for _, seed := range []string{"https://example.com", "https://*.example.com", "*", "null", " https://a.b ", "ftp://x", "https://u:p@example.com"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		origin, ok := parseOrigin(raw)
		if !ok {
			return
		}
		if origin == "" {
			t.Fatalf("ok origin is empty for %q", raw)
		}
		if origin != "*" && !containsScheme(origin) {
			t.Fatalf("origin without scheme accepted: %q -> %q", raw, origin)
		}
	})
}

func containsScheme(s string) bool {
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}
