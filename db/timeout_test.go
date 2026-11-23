package db

import (
	"context"
	"testing"
	"time"
)

func TestApplyQueryTimeout(t *testing.T) {
	base := context.Background()

	t.Run("no timeout", func(t *testing.T) {
		d := &DB{}
		ctx, cancel := d.applyQueryTimeout(base)
		defer cancel()
		if _, ok := ctx.Deadline(); ok {
			t.Fatal("no deadline expected when query timeout is disabled")
		}
	})

	t.Run("timeout applied", func(t *testing.T) {
		const timeout = 50 * time.Millisecond
		d := &DB{queryTimeout: timeout}
		before := time.Now()
		ctx, cancel := d.applyQueryTimeout(base)
		defer cancel()

		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("deadline expected")
		}
		if deadline.Before(before) || deadline.After(before.Add(timeout+time.Second)) {
			t.Fatalf("deadline %v is outside [%v, %v]", deadline, before, before.Add(timeout+time.Second))
		}
	})

	t.Run("existing deadline kept", func(t *testing.T) {
		parent, parentCancel := context.WithTimeout(base, time.Hour)
		defer parentCancel()
		parentDeadline, _ := parent.Deadline()

		d := &DB{queryTimeout: 10 * time.Millisecond}
		ctx, cancel := d.applyQueryTimeout(parent)
		defer cancel()

		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("parent deadline expected")
		}
		if !deadline.Equal(parentDeadline) {
			t.Fatalf("deadline = %v, want parent deadline %v", deadline, parentDeadline)
		}
	})

	t.Run("nil DB", func(t *testing.T) {
		var d *DB
		ctx, cancel := d.applyQueryTimeout(base)
		defer cancel()
		if _, ok := ctx.Deadline(); ok {
			t.Fatal("no deadline expected for nil DB")
		}
	})
}

func TestQueryTimeoutOf(t *testing.T) {
	cfg := &Section{QueryTimeout: 5 * time.Second}

	if got := queryTimeoutOf(cfg, options{}); got != 5*time.Second {
		t.Fatalf("section timeout = %v, want 5s", got)
	}
	if got := queryTimeoutOf(cfg, options{queryTimeout: time.Second, queryTimeoutSet: true}); got != time.Second {
		t.Fatalf("option must override section: %v, want 1s", got)
	}
	if got := queryTimeoutOf(cfg, options{queryTimeoutSet: true}); got != 0 {
		t.Fatalf("explicit zero option must disable timeout: %v", got)
	}
	if got := queryTimeoutOf(nil, options{}); got != DefaultQueryTimeout {
		t.Fatalf("nil section timeout = %v, want %v", got, DefaultQueryTimeout)
	}
	if got := queryTimeoutOf(&Section{}, options{}); got != DefaultQueryTimeout {
		t.Fatalf("zero section timeout = %v, want default %v", got, DefaultQueryTimeout)
	}
	if got := queryTimeoutOf(&Section{QueryTimeout: -1}, options{}); got != 0 {
		t.Fatalf("negative section timeout must disable the limit: %v, want 0", got)
	}
	if got := queryTimeoutOf(nil, options{queryTimeout: -1, queryTimeoutSet: true}); got != -1 {
		t.Fatalf("explicit option must be returned as is: %v, want -1", got)
	}
}

func TestDefaultQueryTimeout(t *testing.T) {
	if DefaultQueryTimeout != 30*time.Second {
		t.Fatalf("DefaultQueryTimeout = %v, want 30s", DefaultQueryTimeout)
	}
}

// TestApplyQueryTimeoutDefault проверяет, что DB с таймаутом по умолчанию
// (после openConnection/queryTimeoutOf) действительно ставит дедлайн.
func TestApplyQueryTimeoutDefault(t *testing.T) {
	d := &DB{queryTimeout: queryTimeoutOf(&Section{}, options{})}
	ctx, cancel := d.applyQueryTimeout(context.Background())
	defer cancel()

	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("default query timeout must set a deadline")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || remaining > DefaultQueryTimeout {
		t.Fatalf("deadline in %v, want within (0, %v]", remaining, DefaultQueryTimeout)
	}
}

func TestWithQueryTimeoutOption(t *testing.T) {
	o := buildOptions([]Option{WithQueryTimeout(2 * time.Second)})
	if !o.queryTimeoutSet {
		t.Fatal("queryTimeoutSet must be true")
	}
	if o.queryTimeout != 2*time.Second {
		t.Fatalf("queryTimeout = %v, want 2s", o.queryTimeout)
	}
}
