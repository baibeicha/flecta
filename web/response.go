package web

import (
	"errors"
	"net/http"
)

// ResponseBody — кастомный успешный ответ: статус, тело, заголовки.
type ResponseBody struct {
	Status  int
	Body    any
	Headers http.Header
}

// JSON создаёт ответ с заданным статусом.
func JSON(status int, body any) ResponseBody { return ResponseBody{Status: status, Body: body} }

// Created создаёт 201 с заголовком Location.
func Created(location string, body any) ResponseBody {
	h := http.Header{}
	if location != "" {
		h.Set("Location", location)
	}
	return ResponseBody{Status: http.StatusCreated, Body: body, Headers: h}
}

// NoContent создаёт 204 без тела.
func NoContent() ResponseBody { return ResponseBody{Status: http.StatusNoContent} }

// Message создаёт ответ вида {"message": "..."}.
func Message(status int, text string) ResponseBody {
	return ResponseBody{Status: status, Body: map[string]string{"message": text}}
}

// Result — полностью кастомный ответ.
type Result interface {
	Write(w http.ResponseWriter, req *http.Request) error
}

// Error — типизированная HTTP-ошибка.
type Error struct {
	Status  int
	Message string
	Fields  map[string]string
	Err     error
}

func (e *Error) Error() string {
	if e.Message == "" {
		return http.StatusText(e.Status)
	}
	return e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// WithField добавляет ошибку поля (для 400).
func (e *Error) WithField(name, message string) *Error {
	if e.Fields == nil {
		e.Fields = map[string]string{}
	}
	e.Fields[name] = message
	return e
}

// NewError создаёт HTTP-ошибку.
func NewError(status int, message string) *Error {
	return &Error{Status: status, Message: message}
}

// StatusError — ошибка с произвольным статусом.
func StatusError(status int, message string) *Error { return NewError(status, message) }

// BadRequest — 400.
func BadRequest(message string) *Error { return NewError(http.StatusBadRequest, message) }

// Unauthorized — 401.
func Unauthorized(message string) *Error { return NewError(http.StatusUnauthorized, message) }

// Forbidden — 403.
func Forbidden(message string) *Error { return NewError(http.StatusForbidden, message) }

// NotFound — 404.
func NotFound(message string) *Error { return NewError(http.StatusNotFound, message) }

// Conflict — 409.
func Conflict(message string) *Error { return NewError(http.StatusConflict, message) }

// WriteError пишет *Error как JSON-ответ.
func WriteError(w http.ResponseWriter, _ *http.Request, e *Error) {
	if e == nil {
		e = &Error{Status: http.StatusInternalServerError, Message: "internal error"}
	}
	if e.Status == 0 {
		e.Status = http.StatusInternalServerError
	}
	if e.Message == "" {
		e.Message = http.StatusText(e.Status)
	}
	payload := map[string]any{"error": e.Message}
	if len(e.Fields) > 0 {
		payload["fields"] = e.Fields
	}
	writeJSON(w, e.Status, payload)
}

// ErrorMapper превращает ошибку хендлера в HTTP-ответ.
type ErrorMapper func(req *http.Request, err error) *Error

// DefaultErrorMapper: *web.Error отдаётся как есть, остальное — 500.
func DefaultErrorMapper(_ *http.Request, err error) *Error {
	var we *Error
	if errors.As(err, &we) {
		return we
	}
	return &Error{Status: http.StatusInternalServerError, Message: "internal error", Err: err}
}
