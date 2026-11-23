package jwt

import (
	"testing"
	"time"
)

func FuzzJWTVerify(f *testing.F) {
	signer, err := NewSigner(Key{Algorithm: HS256, Secret: []byte("fuzz-secret-fuzz-secret-fuzz-secret-32")})
	if err != nil {
		f.Fatal(err)
	}
	good, err := signer.Sign(Claims{Subject: "u1", ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(good)
	f.Add("eyJhbGciOiJub25lIn0.eyJzdWIiOiJ1In0.")
	f.Add("..")
	f.Fuzz(func(t *testing.T, token string) {
		claims, err := signer.Verify(token)
		if err != nil {
			return
		}
		if claims.Subject == "" && claims.ExpiresAt.IsZero() {
			t.Fatalf("accepted empty claims for token %q", token)
		}
	})
}
