package postgres

import (
	"strings"
	"testing"
)

func TestValidateDSN(t *testing.T) {
	tests := []struct {
		name          string
		dsn           string
		allowInsecure bool
		wantErr       string
	}{
		{
			name: "url verify-full",
			dsn:  "postgres://user:pass@db:5432/app?sslmode=verify-full",
		},
		{
			name: "url verify-ca",
			dsn:  "postgres://user:pass@db:5432/app?sslmode=verify-ca",
		},
		{
			name: "url require",
			dsn:  "postgres://user:pass@db:5432/app?sslmode=require",
		},
		{
			name: "url uppercase mode",
			dsn:  "postgres://user:pass@db:5432/app?sslmode=VERIFY-FULL",
		},
		{
			name:    "url disable",
			dsn:     "postgres://user:pass@db:5432/app?sslmode=disable",
			wantErr: "sslmode=\"disable\"",
		},
		{
			name:    "url prefer",
			dsn:     "postgres://user:pass@db:5432/app?sslmode=prefer",
			wantErr: "sslmode=\"prefer\"",
		},
		{
			name:    "url allow",
			dsn:     "postgres://user:pass@db:5432/app?sslmode=allow",
			wantErr: "sslmode=\"allow\"",
		},
		{
			name:    "url missing sslmode",
			dsn:     "postgres://user:pass@db:5432/app",
			wantErr: "sslmode is not set",
		},
		{
			name:    "key value disable",
			dsn:     "host=db user=app password=secret sslmode=disable",
			wantErr: "sslmode=\"disable\"",
		},
		{
			name: "key value verify-full",
			dsn:  "host=db user=app sslmode=verify-full",
		},
		{
			name: "key value quoted",
			dsn:  "host=db password='a b' sslmode='verify-full'",
		},
		{
			name:    "key value missing",
			dsn:     "host=db user=app",
			wantErr: "sslmode is not set",
		},
		{
			name:    "quoted value with escaped quote",
			dsn:     `host=db password='a\'b' sslmode=disable`,
			wantErr: "sslmode=\"disable\"",
		},
		{
			name:          "insecure allowed",
			dsn:           "postgres://user:pass@db:5432/app?sslmode=disable",
			allowInsecure: true,
		},
		{
			name:          "missing allowed",
			dsn:           "host=db",
			allowInsecure: true,
		},
		{
			name:          "garbage allowed",
			dsn:           "definitely not a dsn",
			allowInsecure: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateDSN(tt.dsn, tt.allowInsecure)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateDSN(%q) = %v, want nil", tt.dsn, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validateDSN(%q): want error containing %q", tt.dsn, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validateDSN(%q) = %v, want %q", tt.dsn, err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), "allow_insecure_dsn") {
				t.Fatalf("error must mention allow_insecure_dsn: %v", err)
			}
		})
	}
}

func TestParseKeyValueDSN(t *testing.T) {
	got := parseKeyValueDSN(`host=db port=5432 password='a b\'c' sslmode=verify-full`)
	want := map[string]string{
		"host":     "db",
		"port":     "5432",
		"password": `a b'c`,
		"sslmode":  "verify-full",
	}
	for key, value := range want {
		if got[key] != value {
			t.Fatalf("parseKeyValueDSN()[%q] = %q, want %q", key, got[key], value)
		}
	}
}
