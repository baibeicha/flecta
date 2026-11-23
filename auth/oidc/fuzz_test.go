package oidc

import (
	"encoding/json"
	"testing"
	"time"
)

func FuzzOIDCClaims(f *testing.F) {
	f.Add([]byte(`{"exp":2000000000,"aud":"client","typ":"Bearer"}`))
	f.Add([]byte(`{"exp":"never","aud":["a","b"],"typ":["at+jwt"]}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			return
		}
		_, _ = expiryFromClaims(claimMap(m), time.Unix(1_700_000_000, 0))
		_ = audienceMatches(m["aud"], "client")
		_ = tokenTypeError(claimMap(m), []string{"Bearer"}, "client")
	})
}
