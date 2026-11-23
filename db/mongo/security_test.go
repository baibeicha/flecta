package mongo

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestSanitizeFilterAllowsQueryOperators(t *testing.T) {
	allowed := []any{
		nil,
		bson.M{},
		bson.M{"name": "ann"},
		bson.M{"qty": bson.M{"$gte": 1, "$lt": 10}},
		bson.M{"$or": bson.A{bson.M{"a": 1}, bson.M{"b": bson.M{"$in": []any{1, 2}}}}},
		bson.M{"$and": []any{bson.M{"$eq": 1}}},
		bson.M{"tags": bson.M{"$elemMatch": bson.M{"$eq": "x"}}},
		bson.M{"$set": bson.M{"name": "ann"}, "$inc": bson.M{"qty": 1}},
		bson.D{{Key: "name", Value: "ann"}, {Key: "qty", Value: bson.M{"$gt": 0}}},
		bson.A{bson.M{"$ne": nil}, bson.M{"x": 1}},
		map[string]any{"a": map[string]any{"$exists": true}},
		// Неизвестный $-оператор не блокируется: список запрещённых точечный.
		bson.M{"field": bson.M{"$customOp": 1}},
	}
	for i, filter := range allowed {
		if err := sanitizeFilter(filter); err != nil {
			t.Fatalf("allowed[%d] %#v: %v", i, filter, err)
		}
	}
}

func TestSanitizeFilterRejectsUnsafeOperators(t *testing.T) {
	tests := []struct {
		name   string
		filter any
		key    string
	}{
		{name: "where", filter: bson.M{"$where": "this.a == 1"}, key: "$where"},
		{name: "function", filter: bson.M{"$function": bson.M{"body": "1"}}, key: "$function"},
		{name: "expr", filter: bson.M{"$expr": bson.M{"$gt": []any{"$a", 1}}}, key: "$expr"},
		{name: "accumulator", filter: bson.M{"$accumulator": "x"}, key: "$accumulator"},
		{name: "map", filter: bson.M{"$map": bson.M{}}, key: "$map"},
		{name: "uppercase where", filter: bson.M{"$WHERE": "1"}, key: "$WHERE"},
		{name: "nested in or", filter: bson.M{"$or": bson.A{
			bson.M{"name": "ann"},
			bson.M{"$where": "1"},
		}}, key: "$where"},
		{name: "nested in elemMatch", filter: bson.M{"items": bson.M{"$elemMatch": bson.M{"$expr": true}}}, key: "$expr"},
		{name: "bson D", filter: bson.D{{Key: "qty", Value: 1}, {Key: "$where", Value: "1"}}, key: "$where"},
		{name: "dollar not at start", filter: bson.M{"name$where": 1}, key: "name$where"},
		{name: "update operator", filter: bson.M{"$set": bson.M{"$expr": "x"}}, key: "$expr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := sanitizeFilter(tt.filter)
			if err == nil {
				t.Fatalf("filter %#v must be rejected", tt.filter)
			}
			if !errors.Is(err, ErrUnsafeFilter) {
				t.Fatalf("want ErrUnsafeFilter, got %v", err)
			}
			if !strings.Contains(err.Error(), tt.key) {
				t.Fatalf("error must name %q: %v", tt.key, err)
			}
		})
	}
}

func TestSanitizeFilterRaw(t *testing.T) {
	raw, err := bson.Marshal(bson.M{"$where": "1"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := sanitizeFilter(bson.Raw(raw)); !errors.Is(err, ErrUnsafeFilter) {
		t.Fatalf("bson.Raw with $where must be rejected, got %v", err)
	}
	okRaw, err := bson.Marshal(bson.M{"name": "ann", "qty": bson.M{"$gt": 1}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := sanitizeFilter(bson.Raw(okRaw)); err != nil {
		t.Fatalf("safe bson.Raw rejected: %v", err)
	}
}

func TestSanitizeFilterDepthLimit(t *testing.T) {
	var filter any = bson.M{"$where": "1"}
	for i := 0; i < maxFilterDepth+2; i++ {
		filter = bson.M{"nested": filter}
	}
	if err := sanitizeFilter(filter); !errors.Is(err, ErrUnsafeFilter) {
		t.Fatalf("too deep document must be rejected, got %v", err)
	}
}

func TestValidateURI(t *testing.T) {
	tests := []struct {
		name          string
		uri           string
		allowInsecure bool
		wantErr       string
	}{
		{name: "localhost", uri: "mongodb://localhost:27017"},
		{name: "loopback ipv4", uri: "mongodb://127.0.0.1:27017"},
		{name: "loopback ipv6", uri: "mongodb://[::1]:27017"},
		{name: "loopback subdomain", uri: "mongodb://db.localhost:27017"},
		{name: "non-loopback with tls", uri: "mongodb://db.example.com:27017/?tls=true"},
		{name: "non-loopback with ssl", uri: "mongodb://db.example.com:27017/?ssl=true"},
		{name: "srv", uri: "mongodb+srv://cluster.example.com/app"},
		{name: "mixed loopback and remote", uri: "mongodb://localhost:27017,db.example.com:27017", wantErr: "requires TLS"},
		{name: "non-loopback without tls", uri: "mongodb://db.example.com:27017", wantErr: "requires TLS"},
		{name: "non-loopback tls false", uri: "mongodb://db.example.com:27017/?tls=false", wantErr: "requires TLS"},
		{name: "srv tls false", uri: "mongodb+srv://cluster.example.com/?tls=false", wantErr: "requires TLS"},
		{name: "unsupported scheme", uri: "https://db.example.com", wantErr: "unsupported uri scheme"},
		{
			name:          "insecure allowed",
			uri:           "mongodb://db.example.com:27017",
			allowInsecure: true,
		},
		{
			name:          "unsupported scheme not bypassed by allow",
			uri:           "https://db.example.com",
			allowInsecure: true,
			wantErr:       "unsupported uri scheme",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateURI(tt.uri, tt.allowInsecure)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("validateURI(%q) = %v, want nil", tt.uri, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("validateURI(%q) = %v, want %q", tt.uri, err, tt.wantErr)
			}
		})
	}
}

func TestMaxTimeDefault(t *testing.T) {
	tests := []struct {
		in   time.Duration
		want time.Duration
	}{
		{in: 0, want: 30 * time.Second},
		{in: -1, want: 30 * time.Second},
		{in: 5 * time.Second, want: 5 * time.Second},
	}
	for _, tt := range tests {
		if got := maxTimeOrDefault(tt.in); got != tt.want {
			t.Fatalf("maxTimeOrDefault(%v) = %v, want %v", tt.in, got, tt.want)
		}
	}
	if DefaultMaxTime != 30*time.Second {
		t.Fatalf("DefaultMaxTime = %v, want 30s", DefaultMaxTime)
	}
}

func TestCollectionWithMaxTime(t *testing.T) {
	t.Run("default deadline", func(t *testing.T) {
		c := &Collection[struct{}]{maxTime: 0}
		ctx, cancel := c.withMaxTime(context.Background())
		defer cancel()
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("default max time must set a deadline")
		}
		if remaining := time.Until(deadline); remaining <= 0 || remaining > DefaultMaxTime {
			t.Fatalf("deadline in %v, want within (0, %v]", remaining, DefaultMaxTime)
		}
	})

	t.Run("custom deadline", func(t *testing.T) {
		c := &Collection[struct{}]{maxTime: time.Minute}
		ctx, cancel := c.withMaxTime(context.Background())
		defer cancel()
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("custom max time must set a deadline")
		}
		if remaining := time.Until(deadline); remaining <= 30*time.Second {
			t.Fatalf("deadline in %v, want ~1m", remaining)
		}
	})

	t.Run("parent deadline kept", func(t *testing.T) {
		parent, parentCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer parentCancel()
		parentDeadline, _ := parent.Deadline()

		c := &Collection[struct{}]{maxTime: time.Hour}
		ctx, cancel := c.withMaxTime(parent)
		defer cancel()
		deadline, ok := ctx.Deadline()
		if !ok || !deadline.Equal(parentDeadline) {
			t.Fatalf("deadline = %v, want parent %v", deadline, parentDeadline)
		}
	})
}

func TestSanitizeID(t *testing.T) {
	allowed := []any{
		"id",
		int64(1),
		bson.NewObjectID(),
		bson.M{"tenant": "a", "id": 1},
		bson.D{{Key: "tenant", Value: "a"}, {Key: "id", Value: 1}},
	}
	for _, id := range allowed {
		if err := sanitizeID(id); err != nil {
			t.Fatalf("id %#v must be allowed: %v", id, err)
		}
	}

	rejected := []any{
		bson.M{"$ne": nil},
		bson.M{"$gt": 0},
		bson.D{{Key: "$where", Value: "1"}},
		bson.M{"nested": bson.M{"$in": []any{1, 2}}},
	}
	for _, id := range rejected {
		if err := sanitizeID(id); !errors.Is(err, ErrUnsafeFilter) {
			t.Fatalf("id %#v must be rejected, got %v", id, err)
		}
	}
}

func TestSanitizeFilterDeepNestingAllowed(t *testing.T) {
	var filter any = bson.M{"name": "ann"}
	for i := 0; i < maxFilterDepth-2; i++ {
		filter = bson.M{"level": filter}
	}
	if err := sanitizeFilter(filter); err != nil {
		t.Fatalf("non-blocked deep nesting must be allowed: %v", err)
	}
}

func TestCollectionRejectsUnsafeFilterBeforeDriver(t *testing.T) {
	// coll == nil: если проверка не сработает раньше драйвера, тест упадёт с
	// паникой — это и есть контроль порядка проверок.
	c := &Collection[struct{}]{name: "users"}
	ctx := context.Background()

	if _, err := c.Find(ctx, bson.M{"$where": "1"}); !errors.Is(err, ErrUnsafeFilter) {
		t.Fatalf("Find: want ErrUnsafeFilter, got %v", err)
	}
	if _, err := c.FindOne(ctx, bson.M{"$expr": true}); !errors.Is(err, ErrUnsafeFilter) {
		t.Fatalf("FindOne: want ErrUnsafeFilter, got %v", err)
	}
	if _, err := c.Count(ctx, bson.M{"$function": "x"}); !errors.Is(err, ErrUnsafeFilter) {
		t.Fatalf("Count: want ErrUnsafeFilter, got %v", err)
	}
	if _, err := c.UpdateByID(ctx, bson.M{"$ne": nil}, bson.M{"$set": bson.M{"a": 1}}); !errors.Is(err, ErrUnsafeFilter) {
		t.Fatalf("UpdateByID (id): want ErrUnsafeFilter, got %v", err)
	}
	if _, err := c.UpdateByID(ctx, "id", bson.M{"$where": "1"}); !errors.Is(err, ErrUnsafeFilter) {
		t.Fatalf("UpdateByID (update): want ErrUnsafeFilter, got %v", err)
	}
	if _, err := c.DeleteByID(ctx, bson.M{"$ne": nil}); !errors.Is(err, ErrUnsafeFilter) {
		t.Fatalf("DeleteByID: want ErrUnsafeFilter, got %v", err)
	}
}

func TestUnsafeFilterErrorMessage(t *testing.T) {
	err := sanitizeFilter(bson.M{"$where": "1"})
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), fmt.Sprint("$where")) {
		t.Fatalf("error must contain the operator: %v", err)
	}
}
