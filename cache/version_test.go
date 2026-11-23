package cache

import (
	"context"
	"testing"
	"time"
)

func TestVersionCacheInvalidate(t *testing.T) {
	ctx := context.Background()
	base := newFakeCache()
	vc := NewVersionCache(base, time.Minute).(*VersionCache)

	// Прогреваем локальный кэш версий.
	if v, err := vc.Version(ctx, "users"); err != nil || v != 0 {
		t.Fatalf("initial version = %d, %v", v, err)
	}

	// Bump в обход обёртки: локально всё ещё закэширован 0.
	if err := base.Bump(ctx, "users"); err != nil {
		t.Fatalf("backend bump: %v", err)
	}
	if v, err := vc.Version(ctx, "users"); err != nil || v != 0 {
		t.Fatalf("cached version = %d, %v; want 0", v, err)
	}

	// Invalidate сбрасывает только локальную запись: следующее чтение
	// подтягивает версию из бэкенда.
	vc.Invalidate("users")
	if v, err := vc.Version(ctx, "users"); err != nil || v != 1 {
		t.Fatalf("version after invalidate = %d, %v; want 1", v, err)
	}

	// Неизвестный тег и nil-получатель не паникуют.
	vc.Invalidate("unknown")
	var nilVC *VersionCache
	nilVC.Invalidate("users")
}

func TestVersionCacheBumpInvalidatesLocally(t *testing.T) {
	ctx := context.Background()
	base := newFakeCache()
	vc := NewVersionCache(base, time.Minute).(*VersionCache)

	if _, err := vc.Version(ctx, "users"); err != nil {
		t.Fatalf("version: %v", err)
	}
	if err := vc.Bump(ctx, "users"); err != nil {
		t.Fatalf("bump: %v", err)
	}
	if v, err := vc.Version(ctx, "users"); err != nil || v != 1 {
		t.Fatalf("version after bump = %d, %v; want 1", v, err)
	}
}
