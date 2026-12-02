package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type durationBody struct {
	Delay time.Duration `json:"delay"`
}

type durationInput struct {
	Body durationBody `body:"json"`
}

func TestDurationJSONRoundTrip(t *testing.T) {
	r := NewRouter()
	r.POST("/echo", func(_ context.Context, in *durationInput) (durationBody, error) {
		return durationBody{Delay: in.Body.Delay * 2}, nil
	})
	if err := r.FreezeDefault(); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/echo", bytes.NewBufferString(`{"delay":25000000}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got durationBody
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal response: %v (%s)", err, rec.Body.String())
	}
	if got.Delay != 50*time.Millisecond {
		t.Fatalf("Delay=%v, want 50ms", got.Delay)
	}
}
