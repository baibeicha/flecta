package mysql

import (
	"crypto/tls"
	"strings"
	"testing"

	gomysql "github.com/go-sql-driver/mysql"
)

func TestValidateDSN(t *testing.T) {
	if err := gomysql.RegisterTLSConfig("flecta-test", &tls.Config{MinVersion: tls.VersionTLS12}); err != nil {
		t.Fatalf("register TLS config: %v", err)
	}

	tests := []struct {
		name          string
		dsn           string
		allowInsecure bool
		wantErr       string
	}{
		{
			name: "tls true",
			dsn:  "user:pass@tcp(db:3306)/app?parseTime=true&tls=true",
		},
		{
			name: "custom tls config",
			dsn:  "user:pass@tcp(db:3306)/app?tls=flecta-test",
		},
		{
			name: "uppercase true",
			dsn:  "user:pass@tcp(db:3306)/app?tls=TRUE",
		},
		{
			name:    "tls false",
			dsn:     "user:pass@tcp(db:3306)/app?tls=false",
			wantErr: "insecure DSN",
		},
		{
			name:    "tls skip-verify",
			dsn:     "user:pass@tcp(db:3306)/app?tls=skip-verify",
			wantErr: "insecure DSN",
		},
		{
			name:    "tls preferred",
			dsn:     "user:pass@tcp(db:3306)/app?tls=preferred",
			wantErr: "insecure DSN",
		},
		{
			name:    "no tls",
			dsn:     "user:pass@tcp(db:3306)/app?parseTime=true",
			wantErr: "insecure DSN",
		},
		{
			name:    "garbage",
			dsn:     "definitely not a dsn",
			wantErr: "invalid DSN",
		},
		{
			name:          "insecure allowed",
			dsn:           "user:pass@tcp(db:3306)/app?tls=false",
			allowInsecure: true,
		},
		{
			name:          "no tls allowed",
			dsn:           "user:pass@tcp(db:3306)/app",
			allowInsecure: true,
		},
		{
			name:          "garbage is still rejected with allow",
			dsn:           "definitely not a dsn",
			allowInsecure: true,
			wantErr:       "invalid DSN",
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
			if tt.wantErr == "insecure DSN" && !strings.Contains(err.Error(), "allow_insecure_dsn") {
				t.Fatalf("error must mention allow_insecure_dsn: %v", err)
			}
		})
	}
}
