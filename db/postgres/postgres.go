// Package postgres — драйвер PostgreSQL (jackc/pgx, database/sql) для flecta/db.
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/baibeicha/flecta/db"
)

var once sync.Once

// secureSSLMode — sslmode, которые шифруют соединение и (кроме require)
// проверяют сертификат сервера. Остальные режимы (disable, allow, prefer) и
// отсутствие sslmode (pgx по умолчанию prefer) небезопасны.
var secureSSLMode = map[string]bool{
	"verify-full": true,
	"verify-ca":   true,
	"require":     true,
}

// Enable регистрирует драйвер "postgres" в flecta/db.
//
// DSN: "postgres://user:pass@host:5432/db?sslmode=verify-full" или key=value
// ("host=db user=app sslmode=require"). При открытии проверяется TLS-режим:
// допускаются только verify-full, verify-ca и require. Для разработки
// небезопасный режим разрешается явно — Section.AllowInsecureDSN /
// Connection.AllowInsecureDSN (JSON: allow_insecure_dsn).
func Enable() {
	once.Do(func() {
		db.Register("postgres", func(_ context.Context, cfg *db.Connection) (*sql.DB, db.Dialect, error) {
			dsn := cfg.DSN.Reveal()
			if err := validateDSN(dsn, cfg.AllowInsecureDSN); err != nil {
				return nil, nil, err
			}
			handle, err := sql.Open("pgx", dsn)
			if err != nil {
				return nil, nil, err
			}
			return handle, db.DollarDialect("postgres"), nil
		})
	})
}

// validateDSN отвергает DSN без обязательного TLS, если allowInsecure не
// выставлен явно.
func validateDSN(dsn string, allowInsecure bool) error {
	if allowInsecure {
		return nil
	}
	mode, ok := sslMode(dsn)
	if ok && secureSSLMode[strings.ToLower(strings.TrimSpace(mode))] {
		return nil
	}
	if !ok {
		return errors.New("postgres: insecure DSN: sslmode is not set " +
			"(pgx defaults to prefer); use sslmode=verify-full (or verify-ca/require) " +
			"or set allow_insecure_dsn: true for development")
	}
	return fmt.Errorf("postgres: insecure DSN: sslmode=%q is not allowed; "+
		"use sslmode=verify-full (or verify-ca/require) "+
		"or set allow_insecure_dsn: true for development", mode)
}

// sslMode извлекает sslmode из URL- или key=value-DSN.
func sslMode(dsn string) (string, bool) {
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		if !q.Has("sslmode") {
			return "", false
		}
		return q.Get("sslmode"), true
	}
	mode, ok := parseKeyValueDSN(dsn)["sslmode"]
	return mode, ok
}

// parseKeyValueDSN разбирает libpq-строку "key=value key='quoted value'".
// Значения в одинарных кавычках поддерживают экранирование \' и \\.
func parseKeyValueDSN(dsn string) map[string]string {
	out := make(map[string]string)
	i := 0
	for i < len(dsn) {
		for i < len(dsn) && isSpace(dsn[i]) {
			i++
		}
		if i >= len(dsn) {
			break
		}
		start := i
		for i < len(dsn) && dsn[i] != '=' && !isSpace(dsn[i]) {
			i++
		}
		key := dsn[start:i]
		for i < len(dsn) && isSpace(dsn[i]) {
			i++
		}
		if i >= len(dsn) || dsn[i] != '=' {
			// Токен без '=' пропускаем.
			for i < len(dsn) && !isSpace(dsn[i]) {
				i++
			}
			continue
		}
		i++ // '='
		for i < len(dsn) && isSpace(dsn[i]) {
			i++
		}

		var value strings.Builder
		if i < len(dsn) && dsn[i] == '\'' {
			i++
		quoted:
			for i < len(dsn) {
				switch {
				case dsn[i] == '\\' && i+1 < len(dsn):
					value.WriteByte(dsn[i+1])
					i += 2
				case dsn[i] == '\'':
					i++
					break quoted
				default:
					value.WriteByte(dsn[i])
					i++
				}
			}
		} else {
			for i < len(dsn) && !isSpace(dsn[i]) {
				value.WriteByte(dsn[i])
				i++
			}
		}
		if key != "" {
			out[strings.ToLower(key)] = value.String()
		}
	}
	return out
}

func isSpace(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\f', '\v':
		return true
	default:
		return false
	}
}
