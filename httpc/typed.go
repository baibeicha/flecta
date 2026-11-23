package httpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
)

// Get выполняет GET и декодирует JSON-ответ в T.
func Get[T any](ctx context.Context, c *Client, path string) (T, error) {
	var out T
	err := doTyped(ctx, c, http.MethodGet, path, nil, &out)
	return out, err
}

// Post выполняет POST с JSON-телом in и декодирует ответ в Out.
func Post[In, Out any](ctx context.Context, c *Client, path string, in In) (Out, error) {
	var out Out
	err := doTyped(ctx, c, http.MethodPost, path, in, &out)
	return out, err
}

// Put выполняет PUT с JSON-телом in и декодирует ответ в Out.
func Put[In, Out any](ctx context.Context, c *Client, path string, in In) (Out, error) {
	var out Out
	err := doTyped(ctx, c, http.MethodPut, path, in, &out)
	return out, err
}

// Patch выполняет PATCH с JSON-телом in и декодирует ответ в Out.
func Patch[In, Out any](ctx context.Context, c *Client, path string, in In) (Out, error) {
	var out Out
	err := doTyped(ctx, c, http.MethodPatch, path, in, &out)
	return out, err
}

// Delete выполняет DELETE и декодирует JSON-ответ в T.
func Delete[T any](ctx context.Context, c *Client, path string) (T, error) {
	var out T
	err := doTyped(ctx, c, http.MethodDelete, path, nil, &out)
	return out, err
}

// doTyped собирает JSON-запрос и передаёт его в Do.
func doTyped(ctx context.Context, c *Client, method, path string, in, out any) error {
	if c == nil {
		return errors.New("httpc: nil client")
	}
	req, err := newRequest(ctx, method, path, in)
	if err != nil {
		return err
	}
	_, err = c.Do(ctx, req, out)
	return err
}

// newRequest создаёт запрос с JSON-телом (если in не nil).
func newRequest(ctx context.Context, method, path string, in any) (*http.Request, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	var body []byte
	if !isNil(in) {
		encoded, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("httpc: encode request body: %w", err)
		}
		body = encoded
	}

	var reader io.Reader
	if body != nil {
		// bytes.Reader даёт http.NewRequest готовый GetBody для ретраев.
		reader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, path, reader)
	if err != nil {
		return nil, fmt.Errorf("httpc: %s %q: %w", method, path, err)
	}
	return req, nil
}

// isNil сообщает, пустое ли значение (nil-интерфейс, указатель, map, slice).
func isNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}
