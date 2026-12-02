package web

import (
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"reflect"
	"strings"

	jsonv1 "encoding/json"
	jsonv2 "encoding/json/v2"

	"github.com/baibeicha/flecta/config"
)

var (
	uploadType    = reflect.TypeFor[Upload]()
	uploadPtrType = reflect.TypeFor[*Upload]()
)

// FieldError — ошибка привязки или валидации поля.
//
// Message предназначен для логов и диагностики: наружу в ответе поле
// описывается только именем и кодом "invalid" (см. writeFieldErrorsStatus),
// чтобы текст декодера не раскрывал схему запроса.
type FieldError struct {
	Field   string
	Message string
}

func (e FieldError) Error() string {
	if e.Field == "" {
		return e.Message
	}
	return e.Field + ": " + e.Message
}

// bindRequest заполняет In-структуру из path/query/header/cookie/body/file.
// Второй результат — HTTP-статус ошибки (0 → 400).
func bindRequest(req *http.Request, in reflect.Value, params Params, uploads UploadConfig) ([]FieldError, int) {
	var (
		errs   []FieldError
		status int
	)
	t := in.Type()

	if hasFileFields(t) {
		ct := req.Header.Get("Content-Type")
		if !strings.HasPrefix(ct, "multipart/form-data") {
			return []FieldError{{Field: "file", Message: "expected multipart/form-data"}}, http.StatusBadRequest
		}
		if err := req.ParseMultipartForm(8 << 20); err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				return []FieldError{{Message: "request body too large"}}, http.StatusRequestEntityTooLarge
			}
			return []FieldError{{Field: "file", Message: err.Error()}}, http.StatusBadRequest
		}
		if err := uploads.check(req.MultipartForm); err != nil {
			code := http.StatusBadRequest
			var ue *uploadError
			if errors.As(err, &ue) {
				code = ue.status
			}
			return []FieldError{{Field: "file", Message: err.Error()}}, code
		}
	}

	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		fv := in.Field(i)

		if _, ok := f.Tag.Lookup("body"); ok {
			err := bindBody(req, fv)
			if err != nil {
				var mbe *http.MaxBytesError
				if errors.As(err, &mbe) {
					errs = append(errs, FieldError{Field: f.Name, Message: "request body too large"})
					status = http.StatusRequestEntityTooLarge
					continue
				}
				errs = append(errs, FieldError{Field: f.Name, Message: err.Error()})
			}
			continue
		}

		if name := f.Tag.Get("file"); name != "" {
			if err := bindFiles(req, fv, name); err != nil {
				errs = append(errs, FieldError{Field: f.Name, Message: err.Error()})
			}
			continue
		}

		if name := f.Tag.Get("path"); name != "" {
			raw := params.Get(name)
			if raw == "" {
				errs = append(errs, FieldError{Field: f.Name, Message: "missing path parameter " + name})
				continue
			}
			if err := setScalar(fv, raw); err != nil {
				errs = append(errs, FieldError{Field: f.Name, Message: err.Error()})
			}
			continue
		}

		if name := f.Tag.Get("query"); name != "" {
			if err := bindQuery(fv, req.URL.Query()[name], f.Tag.Get("default")); err != nil {
				errs = append(errs, FieldError{Field: f.Name, Message: err.Error()})
			}
			continue
		}

		if name := f.Tag.Get("header"); name != "" {
			raw := req.Header.Get(name)
			if raw == "" {
				raw = f.Tag.Get("default")
			}
			if raw == "" {
				continue
			}
			if err := setScalar(fv, raw); err != nil {
				errs = append(errs, FieldError{Field: f.Name, Message: err.Error()})
			}
			continue
		}

		if name := f.Tag.Get("cookie"); name != "" {
			raw := ""
			if c, err := req.Cookie(name); err == nil {
				raw = c.Value
			}
			if raw == "" {
				raw = f.Tag.Get("default")
			}
			if raw == "" {
				continue
			}
			if err := setScalar(fv, raw); err != nil {
				errs = append(errs, FieldError{Field: f.Name, Message: err.Error()})
			}
		}
	}
	return errs, status
}

func hasFileFields(t reflect.Type) bool {
	for i := range t.NumField() {
		if _, ok := t.Field(i).Tag.Lookup("file"); ok {
			return true
		}
	}
	return false
}

func bindFiles(req *http.Request, fv reflect.Value, name string) error {
	var files []*multipart.FileHeader
	if req.MultipartForm != nil {
		files = req.MultipartForm.File[name]
	}

	switch {
	case fv.Type() == uploadPtrType:
		if len(files) == 0 {
			return nil
		}
		fv.Set(reflect.ValueOf(newUpload(files[0])))
		return nil

	case fv.Type() == uploadType:
		if len(files) == 0 {
			return nil
		}
		fv.Set(reflect.ValueOf(*newUpload(files[0])))
		return nil

	case fv.Kind() == reflect.Slice && fv.Type().Elem() == uploadPtrType:
		slice := reflect.MakeSlice(fv.Type(), 0, len(files))
		for _, h := range files {
			slice = reflect.Append(slice, reflect.ValueOf(newUpload(h)))
		}
		fv.Set(slice)
		return nil

	case fv.Kind() == reflect.Slice && fv.Type().Elem() == uploadType:
		slice := reflect.MakeSlice(fv.Type(), 0, len(files))
		for _, h := range files {
			slice = reflect.Append(slice, reflect.ValueOf(*newUpload(h)))
		}
		fv.Set(slice)
		return nil
	}
	return fmt.Errorf("unsupported upload field type %s", fv.Type())
}

func bindQuery(fv reflect.Value, vals []string, def string) error {
	if len(vals) == 0 {
		if def == "" {
			return nil
		}
		vals = []string{def}
	}
	if fv.Kind() != reflect.Slice {
		return setScalar(fv, vals[0])
	}
	slice := reflect.MakeSlice(fv.Type(), 0, len(vals))
	for _, raw := range vals {
		for _, part := range strings.Split(raw, ",") {
			v, err := config.ConvertString(strings.TrimSpace(part), fv.Type().Elem())
			if err != nil {
				return err
			}
			slice = reflect.Append(slice, v)
		}
	}
	fv.Set(slice)
	return nil
}

func setScalar(fv reflect.Value, raw string) error {
	if fv.Kind() == reflect.String {
		fv.SetString(raw)
		return nil
	}
	if fv.Kind() == reflect.Slice {
		slice := reflect.MakeSlice(fv.Type(), 0, 2)
		for _, part := range strings.Split(raw, ",") {
			v, err := config.ConvertString(strings.TrimSpace(part), fv.Type().Elem())
			if err != nil {
				return err
			}
			slice = reflect.Append(slice, v)
		}
		fv.Set(slice)
		return nil
	}
	v, err := config.ConvertString(raw, fv.Type())
	if err != nil {
		return err
	}
	fv.Set(v)
	return nil
}

func bindBody(req *http.Request, fv reflect.Value) error {
	isPtr := fv.Kind() == reflect.Ptr

	if req.Body == nil || req.ContentLength == 0 {
		return nil
	}
	if ct := req.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		return errors.New("unsupported content type " + ct)
	}

	data, err := io.ReadAll(req.Body)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}

	dst := fv
	if isPtr {
		nv := reflect.New(fv.Type().Elem())
		fv.Set(nv)
		dst = nv.Elem()
	}

	opts := []jsonv2.Options{
		jsonv2.RejectUnknownMembers(true),
		jsonv1.FormatDurationAsNano(true),
	}
	if err := jsonv2.Unmarshal(data, dst.Addr().Interface(), opts...); err != nil {
		return err
	}
	return nil
}

// validateInput проверяет In-структуру тегами validate.
func validateInput(in reflect.Value) []FieldError {
	if err := config.ValidateStruct(in.Addr().Interface()); err != nil {
		return splitValidation(err)
	}
	return nil
}

func splitValidation(err error) []FieldError {
	var out []FieldError
	for _, line := range strings.Split(err.Error(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		field, msg, ok := strings.Cut(line, ": ")
		if !ok {
			out = append(out, FieldError{Message: line})
			continue
		}
		if i := strings.LastIndexByte(field, '.'); i >= 0 {
			field = field[i+1:]
		}
		out = append(out, FieldError{Field: field, Message: msg})
	}
	return out
}

// validateInputType проверяет теги In-структуры на этапе регистрации маршрута.
func validateInputType(t reflect.Type) error {
	var bodyCount, fileCount int

	for i := range t.NumField() {
		f := t.Field(i)
		_, hasBody := f.Tag.Lookup("body")
		fileTag, hasFile := f.Tag.Lookup("file")

		bound := 0
		for _, tag := range []string{"path", "query", "header", "cookie"} {
			if f.Tag.Get(tag) != "" {
				bound++
			}
		}
		if hasBody {
			bound++
			bodyCount++
		}
		if hasFile {
			bound++
			fileCount++
		}

		if !f.IsExported() {
			if bound > 0 {
				return errors.New("field " + f.Name + " must be exported to be bound")
			}
			continue
		}
		if bound > 1 {
			return errors.New("field " + f.Name + " has conflicting binding tags")
		}
		if hasBody {
			bt := f.Type
			if bt.Kind() == reflect.Ptr {
				bt = bt.Elem()
			}
			if bt.Kind() != reflect.Struct {
				return errors.New("body field " + f.Name + " must be a struct or a pointer to struct")
			}
		}
		if hasFile {
			if fileTag == "" {
				return errors.New("file field " + f.Name + " needs a form field name")
			}
			if err := validateUploadType(f.Type); err != nil {
				return errors.New("field " + f.Name + ": " + err.Error())
			}
		}
	}
	if bodyCount > 1 {
		return errors.New("input struct must have at most one body field")
	}
	if bodyCount > 0 && fileCount > 0 {
		return errors.New("input struct cannot mix body and file fields")
	}
	return nil
}

func validateUploadType(t reflect.Type) error {
	switch {
	case t == uploadPtrType || t == uploadType:
		return nil
	case t.Kind() == reflect.Slice && (t.Elem() == uploadPtrType || t.Elem() == uploadType):
		return nil
	}
	return errors.New("file field must be web.Upload, *web.Upload, []web.Upload or []*web.Upload")
}
