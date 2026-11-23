package password_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/baibeicha/flecta/auth/password"
)

func roundTrip(t *testing.T, enc password.Encoder, plain string) {
	t.Helper()
	hash, err := enc.Encode(plain)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if hash == plain {
		t.Fatal("hash equals plaintext")
	}
	ok, err := enc.Verify(plain, hash)
	if err != nil || !ok {
		t.Fatalf("verify: ok=%v err=%v hash=%q", ok, err, hash)
	}
	ok, err = enc.Verify("wrong", hash)
	if err != nil {
		t.Fatalf("wrong password error: %v", err)
	}
	if ok {
		t.Fatal("wrong password accepted")
	}
}

func TestPBKDF2(t *testing.T) {
	roundTrip(t, password.PBKDF2(1000), "s3cret")
}

func TestBcrypt(t *testing.T) {
	roundTrip(t, password.Bcrypt(4), "s3cret")
}

func TestArgon2ID(t *testing.T) {
	roundTrip(t, password.Argon2ID(password.Argon2Params{Memory: 1024, Time: 1, Threads: 1}), "s3cret")
}

func TestHashesAreSalted(t *testing.T) {
	for name, enc := range map[string]password.Encoder{
		"pbkdf2": password.PBKDF2(100),
		"bcrypt": password.Bcrypt(4),
		"argon2": password.Argon2ID(password.Argon2Params{Memory: 1024, Time: 1, Threads: 1}),
	} {
		a, err := enc.Encode("same")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, err := enc.Encode("same")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if a == b {
			t.Fatalf("%s: hash is not salted", name)
		}
	}
}

func TestFormats(t *testing.T) {
	p, _ := password.PBKDF2(100).Encode("x")
	if !strings.HasPrefix(p, "pbkdf2-sha256$100$") {
		t.Fatalf("pbkdf2 format: %q", p)
	}

	a, _ := password.Argon2ID(password.DefaultArgon2()).Encode("x")
	if !strings.HasPrefix(a, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("argon2 format: %q", a)
	}

	b, _ := password.Bcrypt(4).Encode("x")
	if !strings.HasPrefix(b, "$2") {
		t.Fatalf("bcrypt format: %q", b)
	}
}

func TestMalformed(t *testing.T) {
	for name, enc := range map[string]password.Encoder{
		"pbkdf2": password.PBKDF2(100),
		"bcrypt": password.Bcrypt(4),
		"argon2": password.Argon2ID(password.DefaultArgon2()),
	} {
		ok, err := enc.Verify("x", "not-a-hash")
		if ok {
			t.Fatalf("%s: malformed hash accepted", name)
		}
		if err == nil {
			t.Fatalf("%s: want malformed error", name)
		}
	}
}

func TestBcryptLengthLimit(t *testing.T) {
	enc := password.Bcrypt(4)
	long := strings.Repeat("a", 73)
	if _, err := enc.Encode(long); !errors.Is(err, password.ErrTooLong) {
		t.Fatalf("want ErrTooLong, got %v", err)
	}
	hash, _ := enc.Encode("short")
	if _, err := enc.Verify(long, hash); !errors.Is(err, password.ErrTooLong) {
		t.Fatalf("verify: want ErrTooLong, got %v", err)
	}
}

func TestPBKDF2ParametersFromHash(t *testing.T) {
	enc := password.PBKDF2(500)
	hash, _ := enc.Encode("x")

	// Верификация не зависит от текущих настроек энкодера.
	other := password.PBKDF2(600_000)
	ok, err := other.Verify("x", hash)
	if err != nil || !ok {
		t.Fatalf("verify with other params: ok=%v err=%v", ok, err)
	}
}

// testB64 кодирует байты в формате хэшей password (RawStdEncoding).
func testB64(b []byte) string { return base64.RawStdEncoding.EncodeToString(b) }

// argon2TestHash собирает argon2id-хэш с произвольными параметрами. Ключ не
// обязан быть верным: тесты проверяют отказ до вычисления.
func argon2TestHash(memory, timeCost uint32, threads uint8, key []byte) string {
	salt := bytes.Repeat([]byte{0x2a}, 16)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		memory, timeCost, threads, testB64(salt), testB64(key))
}

// TestArgon2RejectsOversizedParameters — P-01: параметры argon2id из хэша не
// доверенные. m=4294967295 раньше паниковал в runtime (makeslice на 4 TiB),
// t=10^9 работал минутами; теперь оба случая — ErrMalformed до argon2.IDKey.
func TestArgon2RejectsOversizedParameters(t *testing.T) {
	enc := password.Argon2ID(password.Argon2Params{Memory: 1024, Time: 1, Threads: 1})
	key := bytes.Repeat([]byte{1}, 32)

	tests := []struct {
		name     string
		memory   uint32
		timeCost uint32
		threads  uint8
		keyLen   int
	}{
		{"memory max uint32", math.MaxUint32, 1, 1, 32},
		{"memory above 1 GiB", 1<<20 + 1, 1, 1, 32},
		{"memory zero", 0, 1, 1, 32},
		{"iterations 10^9", 1024, 1_000_000_000, 1, 32},
		{"iterations above 10", 1024, 11, 1, 32},
		{"iterations zero", 1024, 0, 1, 32},
		{"threads above 8", 1024, 1, 9, 32},
		{"threads zero", 1024, 1, 0, 32},
		{"key too short", 1024, 1, 1, 8},
		{"key too long", 1024, 1, 1, 129},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			k := key
			if tc.keyLen != len(key) {
				k = bytes.Repeat([]byte{1}, tc.keyLen)
			}
			ok, err := enc.Verify("secret", argon2TestHash(tc.memory, tc.timeCost, tc.threads, k))
			if ok {
				t.Fatal("hash with unsafe parameters was accepted")
			}
			if !errors.Is(err, password.ErrMalformed) {
				t.Fatalf("err = %v, want ErrMalformed", err)
			}
		})
	}
}

// TestArgon2ParamsClamped — параметры энкодера вне границ заменяются
// безопасными значениями по умолчанию: Encode не создаёт хэш, который Verify
// отклонит, и не пытается выделить 4 TiB.
func TestArgon2ParamsClamped(t *testing.T) {
	enc := password.Argon2ID(password.Argon2Params{
		Memory:  math.MaxUint32,
		Time:    1_000_000_000,
		Threads: 255,
		KeyLen:  1 << 20,
	})
	hash, err := enc.Encode("x")
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("hash = %q, want default argon2 params", hash)
	}
	if ok, err := enc.Verify("x", hash); err != nil || !ok {
		t.Fatalf("verify: ok=%v err=%v", ok, err)
	}
}

// TestPBKDF2RejectsExcessiveIterations — P-02: iter=10^9 из хэша не должен
// запускать вычисления; отказ — ErrMalformed.
func TestPBKDF2RejectsExcessiveIterations(t *testing.T) {
	enc := password.PBKDF2(1000)
	key := bytes.Repeat([]byte{7}, 32)
	salt := bytes.Repeat([]byte{9}, 16)
	for _, iter := range []int64{10_000_001, 1_000_000_000} {
		hash := fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", iter, testB64(salt), testB64(key))
		ok, err := enc.Verify("x", hash)
		if ok {
			t.Fatalf("iter=%d accepted", iter)
		}
		if !errors.Is(err, password.ErrMalformed) {
			t.Fatalf("iter=%d err = %v, want ErrMalformed", iter, err)
		}
	}
}

// TestPasswordLengthLimit — P-03: вход длиннее MaxPasswordBytes отклоняется до
// хэширования всеми энкодерами (1 МиБ не должен обрабатываться на попытку).
func TestPasswordLengthLimit(t *testing.T) {
	huge := strings.Repeat("a", 1<<20)
	encoders := map[string]password.Encoder{
		"pbkdf2": password.PBKDF2(100),
		"bcrypt": password.Bcrypt(4),
		"argon2": password.Argon2ID(password.Argon2Params{Memory: 1024, Time: 1, Threads: 1}),
	}
	for name, enc := range encoders {
		if _, err := enc.Encode(huge); !errors.Is(err, password.ErrPasswordTooLong) {
			t.Fatalf("%s: encode 1 MiB err = %v, want ErrPasswordTooLong", name, err)
		}
		hash, err := enc.Encode("short")
		if err != nil {
			t.Fatalf("%s: encode short: %v", name, err)
		}
		if _, err := enc.Verify(huge, hash); !errors.Is(err, password.ErrPasswordTooLong) {
			t.Fatalf("%s: verify 1 MiB err = %v, want ErrPasswordTooLong", name, err)
		}
	}

	// Граница: 128 байт принимаются pbkdf2/argon2, 129 — уже ошибка.
	pw128 := strings.Repeat("b", password.MaxPasswordBytes)
	pw129 := pw128 + "b"
	for name, enc := range map[string]password.Encoder{
		"pbkdf2": password.PBKDF2(100),
		"argon2": password.Argon2ID(password.Argon2Params{Memory: 1024, Time: 1, Threads: 1}),
	} {
		hash, err := enc.Encode(pw128)
		if err != nil {
			t.Fatalf("%s: encode 128 bytes: %v", name, err)
		}
		if ok, err := enc.Verify(pw128, hash); err != nil || !ok {
			t.Fatalf("%s: verify 128 bytes: ok=%v err=%v", name, ok, err)
		}
		if _, err := enc.Encode(pw129); !errors.Is(err, password.ErrPasswordTooLong) {
			t.Fatalf("%s: encode 129 bytes err = %v", name, err)
		}
		if _, err := enc.Verify(pw129, hash); !errors.Is(err, password.ErrPasswordTooLong) {
			t.Fatalf("%s: verify 129 bytes err = %v", name, err)
		}
	}

	// bcrypt сохраняет своё ограничение 72 байта, но вход >128 байт
	// отклоняется общим лимитом.
	bc := password.Bcrypt(4)
	if _, err := bc.Encode(strings.Repeat("c", 73)); !errors.Is(err, password.ErrTooLong) {
		t.Fatalf("bcrypt 73 bytes err = %v, want ErrTooLong", err)
	}
	bcHash, err := bc.Encode(strings.Repeat("c", 72))
	if err != nil {
		t.Fatalf("bcrypt encode 72 bytes: %v", err)
	}
	if _, err := bc.Verify(strings.Repeat("c", 129), bcHash); !errors.Is(err, password.ErrPasswordTooLong) {
		t.Fatalf("bcrypt verify 129 bytes err = %v, want ErrPasswordTooLong", err)
	}
}
