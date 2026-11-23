package qb

import (
	"strings"
	"testing"
)

func FuzzValidIdentifier(f *testing.F) {
	for _, seed := range []string{"id", "users.id", "public.users", "a b", "id; DROP TABLE x", "1abc", "a-b", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		ok := ValidIdentifier(s)
		if ok {
			if strings.ContainsAny(s, ";'\"` \\") || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") {
				t.Fatalf("unsafe identifier accepted: %q", s)
			}
			_ = Select(s).From("users")
		} else if ValidateIdentifier(s) == nil {
			t.Fatalf("ValidateIdentifier(%q) = nil, want error", s)
		}
	})
}
