// Package password — кодирование паролей: PBKDF2-SHA256, bcrypt, argon2id.
//
// Реализации с общим интерфейсом Encoder; формат хэша содержит все параметры,
// поэтому их можно менять без миграции старых записей.
package password

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

var (
	// ErrMismatch — пароль не подошёл.
	ErrMismatch = errors.New("password: mismatch")
	// ErrMalformed — хэш имеет неверный формат или недопустимые параметры.
	ErrMalformed = errors.New("password: malformed hash")
	// ErrTooLong — пароль длиннее 72 байт (ограничение bcrypt).
	ErrTooLong = errors.New("password: too long for bcrypt (max 72 bytes)")
	// ErrPasswordTooLong — пароль/вход длиннее MaxPasswordBytes.
	ErrPasswordTooLong = errors.New("password: password is too long")
)

// MaxPasswordBytes — предельная длина пароля (в байтах) для всех энкодеров.
// Более длинный вход отклоняется до хэширования: мегабайтный «пароль» — это
// бесплатная работа для атакующего, а не секрет.
const MaxPasswordBytes = 128

// Границы параметров, которые допускаются при чтении хэша.
// Параметры приходят извне (импорт хэшей, повреждённое хранилище), поэтому
// верхние границы защищают от многогигабайтных аллокаций и минут вычислений
// на одну проверку пароля.
const (
	// maxArgon2Memory — верхняя граница памяти argon2id, KiB (1 GiB).
	maxArgon2Memory = 1 << 20
	// maxArgon2Time — верхняя граница числа итераций argon2id.
	maxArgon2Time = 10
	// maxArgon2Threads — верхняя граница parallelism argon2id.
	maxArgon2Threads = 8
	// minHashKeyLen и maxHashKeyLen — допустимая длина ключа argon2id/pbkdf2.
	minHashKeyLen = 16
	maxHashKeyLen = 128
	// maxPBKDF2Iter — верхняя граница числа итераций PBKDF2.
	maxPBKDF2Iter = 10_000_000
)

// Encoder кодирует и проверяет пароли.
type Encoder interface {
	Encode(password string) (string, error)
	Verify(password, encoded string) (bool, error)
}

// ─── PBKDF2 ────────────────────────────────────────────────────────────────

type pbkdf2Encoder struct {
	iter    int
	keyLen  int
	saltLen int
}

// PBKDF2 возвращает энкодер PBKDF2-HMAC-SHA256. По умолчанию 600000 итераций.
// Значения больше maxPBKDF2Iter клампятся: хэш с такими параметрами Verify
// всё равно отклонил бы.
func PBKDF2(iterations int) Encoder {
	if iterations <= 0 {
		iterations = 600_000
	}
	if iterations > maxPBKDF2Iter {
		iterations = maxPBKDF2Iter
	}
	return &pbkdf2Encoder{iter: iterations, keyLen: 32, saltLen: 16}
}

func (e *pbkdf2Encoder) Encode(password string) (string, error) {
	if len(password) > MaxPasswordBytes {
		return "", ErrPasswordTooLong
	}
	salt := make([]byte, e.saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, e.iter, e.keyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", e.iter, b64(salt), b64(key)), nil
}

func (e *pbkdf2Encoder) Verify(password, encoded string) (bool, error) {
	if len(password) > MaxPasswordBytes {
		return false, ErrPasswordTooLong
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false, ErrMalformed
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter <= 0 {
		return false, ErrMalformed
	}
	// Итерации — параметр из хэша: без верхней границы чужой хэш заставляет
	// одну проверку пароля работать минутами (CPU-DoS на горячем пути).
	if iter > maxPBKDF2Iter {
		return false, ErrMalformed
	}
	salt, err := rawB64(parts[2])
	if err != nil {
		return false, ErrMalformed
	}
	want, err := rawB64(parts[3])
	if err != nil || len(want) < minHashKeyLen || len(want) > maxHashKeyLen {
		return false, ErrMalformed
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false, ErrMalformed
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// ─── bcrypt ────────────────────────────────────────────────────────────────

type bcryptEncoder struct {
	cost int
}

// Bcrypt возвращает энкодер bcrypt. По умолчанию cost 12.
func Bcrypt(cost int) Encoder {
	if cost < bcrypt.MinCost || cost > bcrypt.MaxCost {
		cost = 12
	}
	return &bcryptEncoder{cost: cost}
}

func (e *bcryptEncoder) Encode(password string) (string, error) {
	if len(password) > MaxPasswordBytes {
		return "", ErrPasswordTooLong
	}
	if len(password) > 72 {
		return "", ErrTooLong
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), e.cost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

func (e *bcryptEncoder) Verify(password, encoded string) (bool, error) {
	if len(password) > MaxPasswordBytes {
		return false, ErrPasswordTooLong
	}
	if len(password) > 72 {
		return false, ErrTooLong
	}
	if err := bcrypt.CompareHashAndPassword([]byte(encoded), []byte(password)); err != nil {
		if errors.Is(err, bcrypt.ErrMismatchedHashAndPassword) {
			return false, nil
		}
		return false, ErrMalformed
	}
	return true, nil
}

// ─── argon2id ──────────────────────────────────────────────────────────────

// Argon2Params — параметры argon2id.
type Argon2Params struct {
	Memory  uint32 // KiB
	Time    uint32 // итерации
	Threads uint8
	KeyLen  uint32
	SaltLen uint32
}

// DefaultArgon2 возвращает рекомендованные параметры.
func DefaultArgon2() Argon2Params {
	return Argon2Params{Memory: 64 * 1024, Time: 3, Threads: 2, KeyLen: 32, SaltLen: 16}
}

type argon2Encoder struct {
	p Argon2Params
}

// Argon2ID возвращает энкодер argon2id. Параметры вне допустимых границ
// (Memory > 1 GiB, Time > 10, Threads > 8, KeyLen вне 16..128) заменяются
// значениями по умолчанию: энкодер не должен создавать хэш, который Verify
// отклонит как небезопасный.
func Argon2ID(p Argon2Params) Encoder {
	if p.Memory == 0 || p.Memory > maxArgon2Memory {
		p.Memory = 64 * 1024
	}
	if p.Time == 0 || p.Time > maxArgon2Time {
		p.Time = 3
	}
	if p.Threads == 0 || p.Threads > maxArgon2Threads {
		p.Threads = 2
	}
	if p.KeyLen < minHashKeyLen || p.KeyLen > maxHashKeyLen {
		p.KeyLen = 32
	}
	if p.SaltLen == 0 {
		p.SaltLen = 16
	}
	return &argon2Encoder{p: p}
}

func (e *argon2Encoder) Encode(password string) (string, error) {
	if len(password) > MaxPasswordBytes {
		return "", ErrPasswordTooLong
	}
	salt := make([]byte, e.p.SaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, e.p.Time, e.p.Memory, e.p.Threads, e.p.KeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, e.p.Memory, e.p.Time, e.p.Threads, b64(salt), b64(key)), nil
}

func (e *argon2Encoder) Verify(password, encoded string) (bool, error) {
	if len(password) > MaxPasswordBytes {
		return false, ErrPasswordTooLong
	}
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, ErrMalformed
	}
	var memory, timeCost uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &timeCost, &threads); err != nil {
		return false, ErrMalformed
	}
	// Параметры из хэша не доверенные: m=4294967295 — это аллокация на 4 TiB
	// (паника/OOM-kill), t=10^9 — вычисления на минуты, p=0 — паника argon2.
	// Недопустимые значения — ErrMalformed, а не клампинг: такой хэш нельзя
	// проверить безопасно, и тихая подмена параметров скрыла бы это.
	if memory == 0 || memory > maxArgon2Memory ||
		timeCost == 0 || timeCost > maxArgon2Time ||
		threads == 0 || threads > maxArgon2Threads {
		return false, ErrMalformed
	}
	salt, err := rawB64(parts[4])
	if err != nil {
		return false, ErrMalformed
	}
	want, err := rawB64(parts[5])
	if err != nil || len(want) < minHashKeyLen || len(want) > maxHashKeyLen {
		return false, ErrMalformed
	}
	got := argon2.IDKey([]byte(password), salt, timeCost, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// ─── helpers ───────────────────────────────────────────────────────────────

func b64(b []byte) string { return base64.RawStdEncoding.EncodeToString(b) }

func rawB64(s string) ([]byte, error) { return base64.RawStdEncoding.DecodeString(s) }
