package web

import (
	jsonv1 "encoding/json"
	jsonv2 "encoding/json/v2"
	"log/slog"
	"net/http"
	"reflect"
)

// dispatchRoute собирает хендлер маршрута: биндинг, вызов, ответ.
func dispatchRoute(rt *Route, mapper ErrorMapper, uploads UploadConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		rw := &responseWriter{ResponseWriter: w}
		w = rw
		ctx := WithRequest(req.Context(), req)
		ctx = WithResponse(ctx, rw)
		args := make([]reflect.Value, 0, 2)
		args = append(args, reflect.ValueOf(ctx))

		if rt.spec.in != nil {
			inPtr := reflect.New(rt.spec.in.Elem())
			errs, status := bindRequest(req, inPtr.Elem(), ParamsFrom(ctx), uploads)
			if len(errs) > 0 {
				writeFieldErrorsStatus(w, req, errs, status)
				return
			}
			if verrs := validateInput(inPtr.Elem()); len(verrs) > 0 {
				writeFieldErrorsStatus(w, req, verrs, 0)
				return
			}
			args = append(args, inPtr)
		}

		out := rt.spec.fn.Call(args)
		if len(out) == 0 {
			if !rw.committed {
				w.WriteHeader(http.StatusNoContent)
			}
			return
		}
		if errVal := out[len(out)-1]; !errVal.IsNil() {
			if !rw.committed {
				writeError(w, req, errVal.Interface().(error), mapper)
			}
			return
		}
		if rw.committed {
			return
		}
		if rt.spec.out == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeResult(w, req, out[0].Interface(), mapper)
	})
}

// responseWriter отслеживает, начат ли уже ответ (SSE, raw-хендлеры).
type responseWriter struct {
	http.ResponseWriter
	status    int
	committed bool
}

func (w *responseWriter) WriteHeader(code int) {
	if w.committed {
		return
	}
	w.committed = true
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriter) Write(p []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// Flush прокидывает flush для SSE.
func (w *responseWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap возвращает исходный writer.
func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func writeResult(w http.ResponseWriter, req *http.Request, v any, mapper ErrorMapper) {
	if r, ok := v.(Result); ok {
		if err := r.Write(w, req); err != nil {
			writeError(w, req, err, mapper)
		}
		return
	}
	switch body := v.(type) {
	case ResponseBody:
		writeBody(w, body)
	case *ResponseBody:
		if body == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeBody(w, *body)
	default:
		writeJSON(w, http.StatusOK, v)
	}
}

func writeBody(w http.ResponseWriter, rb ResponseBody) {
	for key, values := range rb.Headers {
		for _, v := range values {
			w.Header().Add(key, v)
		}
	}
	status := rb.Status
	if rb.Body == nil {
		if status == 0 {
			status = http.StatusNoContent
		}
		w.WriteHeader(status)
		return
	}
	if status == 0 {
		status = http.StatusOK
	}
	writeJSON(w, status, rb.Body)
}

func writeError(w http.ResponseWriter, req *http.Request, err error, mapper ErrorMapper) {
	if mapper == nil {
		mapper = DefaultErrorMapper
	}
	e := mapper(req, err)
	if e == nil {
		e = &Error{Status: http.StatusInternalServerError, Message: "internal error", Err: err}
	}
	if e.Status == 0 {
		e.Status = http.StatusInternalServerError
	}
	payload := map[string]any{"error": e.Message}
	if len(e.Fields) > 0 {
		payload["fields"] = e.Fields
	}
	writeJSON(w, e.Status, payload)
}

func writeFieldErrors(w http.ResponseWriter, errs []FieldError) {
	writeFieldErrorsStatus(w, nil, errs, 0)
}

// fieldErrorBody — элемент ответа об ошибке привязки. Наружу отдаются только
// имя поля и фиксированный код: текст декодера (jsonv2/ConvertString) может
// раскрывать структуру схемы и помогает фаззингу, поэтому он попадает только
// в лог вместе с request_id.
type fieldErrorBody struct {
	Field string `json:"field"`
	Code  string `json:"code"`
}

// writeFieldErrorsStatus пишет 400/413/415 с массивом {field, code:"invalid"}.
// Детали каждой ошибки логируются уровнем warn с идентификатором запроса.
func writeFieldErrorsStatus(w http.ResponseWriter, req *http.Request, errs []FieldError, status int) {
	if status == 0 {
		status = http.StatusBadRequest
	}
	fields := make([]fieldErrorBody, 0, len(errs))
	var requestID string
	if req != nil {
		requestID = RequestIDFrom(req.Context())
	}
	for _, e := range errs {
		name := e.Field
		if name == "" {
			name = "body"
		}
		fields = append(fields, fieldErrorBody{Field: name, Code: "invalid"})
		slog.Warn("web: request binding failed",
			"request_id", requestID,
			"field", name,
			"status", status,
			"err", e.Message,
		)
	}
	writeJSON(w, status, map[string]any{
		"error":  "validation failed",
		"fields": fields,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	data, err := jsonv2.Marshal(v, jsonv1.FormatDurationAsNano(true))
	if err != nil {
		http.Error(w, "web: cannot encode response", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}
