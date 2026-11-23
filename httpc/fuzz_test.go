package httpc

import (
	"log/slog"
	"net/url"
	"testing"
)

func FuzzResolveURL(f *testing.F) {
	for _, seed := range []string{"/users", "../admin", "https://api.example.com/api/x", "ftp://x", "/a/../b"} {
		f.Add(seed)
	}
	c, err := newClient("fuzz", ClientConfig{BaseURL: "https://api.example.com/api"}, slog.Default())
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		ref, err := url.Parse(raw)
		if err != nil {
			return
		}
		target, _, err := c.resolveURL(ref)
		if err != nil {
			return
		}
		if target == nil || target.Host == "" {
			t.Fatalf("resolved URL without host: %q", raw)
		}
		if target.Scheme != "http" && target.Scheme != "https" {
			t.Fatalf("unexpected scheme %q", target.Scheme)
		}
	})
}
