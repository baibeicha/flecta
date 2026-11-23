package config

import (
	"encoding"
	"fmt"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	jsonv2 "encoding/json/v2"
)

var (
	durationType = reflect.TypeFor[time.Duration]()
	timeType     = reflect.TypeFor[time.Time]()
	urlType      = reflect.TypeFor[url.URL]()
	addrType     = reflect.TypeFor[netip.Addr]()
	secretType   = reflect.TypeFor[Secret]()
	textType     = reflect.TypeFor[encoding.TextUnmarshaler]()
)

func newUnmarshalers() *jsonv2.Unmarshalers {
	return jsonv2.JoinUnmarshalers(
		jsonv2.UnmarshalFunc(decodeDuration),
		jsonv2.UnmarshalFunc(decodeURL),
	)
}

func decodeDuration(b []byte, d *time.Duration) error {
	s := strings.TrimSpace(string(b))
	if strings.HasPrefix(s, `"`) {
		var raw string
		if err := jsonv2.Unmarshal(b, &raw); err != nil {
			return err
		}
		v, err := time.ParseDuration(raw)
		if err != nil {
			return err
		}
		*d = v
		return nil
	}
	var n int64
	if err := jsonv2.Unmarshal(b, &n); err != nil {
		return err
	}
	*d = time.Duration(n)
	return nil
}

func decodeURL(b []byte, u *url.URL) error {
	var raw string
	if err := jsonv2.Unmarshal(b, &raw); err != nil {
		return err
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	*u = *parsed
	return nil
}

func newMarshalers() *jsonv2.Marshalers {
	return jsonv2.JoinMarshalers(
		jsonv2.MarshalFunc(func(d time.Duration) ([]byte, error) { return jsonv2.Marshal(d.String()) }),
		jsonv2.MarshalFunc(func(u url.URL) ([]byte, error) { return jsonv2.Marshal(u.String()) }),
	)
}

// decodeInto декодирует generic-дерево в dst через json/v2 с реестром кодеков.
func decodeInto(data any, dst any, strict bool) error {
	raw, err := jsonv2.Marshal(data, jsonv2.WithMarshalers(newMarshalers()))
	if err != nil {
		return err
	}
	opts := []jsonv2.Options{
		jsonv2.WithUnmarshalers(newUnmarshalers()),
		jsonv2.WithMarshalers(newMarshalers()),
	}
	if strict {
		opts = append(opts, jsonv2.RejectUnknownMembers(true))
	}
	return jsonv2.Unmarshal(raw, dst, opts...)
}

// ConvertString декодирует строку в типизированное значение по общему кодеку.
// Используется конфигом и web-слоем (query/path/header/cookie).
func ConvertString(s string, t reflect.Type) (reflect.Value, error) {
	return convertString(s, t)
}

// convertString конвертирует строку в типизированное значение.
func convertString(s string, t reflect.Type) (reflect.Value, error) {
	if t.Kind() == reflect.Ptr {
		v, err := convertString(s, t.Elem())
		if err != nil {
			return reflect.Value{}, err
		}
		p := reflect.New(t.Elem())
		p.Elem().Set(v)
		return p, nil
	}

	switch t {
	case durationType:
		d, err := time.ParseDuration(strings.TrimSpace(s))
		if err != nil {
			return reflect.Value{}, fmt.Errorf("invalid duration %q: %w", s, err)
		}
		return reflect.ValueOf(d), nil
	case timeType:
		tm, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
		if err != nil {
			return reflect.Value{}, fmt.Errorf("invalid time %q: %w", s, err)
		}
		return reflect.ValueOf(tm), nil
	case urlType:
		u, err := url.Parse(strings.TrimSpace(s))
		if err != nil {
			return reflect.Value{}, fmt.Errorf("invalid url %q: %w", s, err)
		}
		return reflect.ValueOf(*u), nil
	case addrType:
		a, err := netip.ParseAddr(strings.TrimSpace(s))
		if err != nil {
			return reflect.Value{}, fmt.Errorf("invalid address %q: %w", s, err)
		}
		return reflect.ValueOf(a), nil
	case secretType:
		return reflect.ValueOf(Secret(s)), nil
	}

	if t.Kind() == reflect.String {
		return reflect.ValueOf(s).Convert(t), nil
	}

	if t.Kind() == reflect.Slice {
		return parseList(s, t)
	}
	if t.Kind() == reflect.Map {
		return jsonValue(s, t)
	}

	if t.Implements(textType) || reflect.PointerTo(t).Implements(textType) {
		v := reflect.New(t)
		u, ok := v.Interface().(encoding.TextUnmarshaler)
		if !ok {
			if u2, ok := v.Elem().Addr().Interface().(encoding.TextUnmarshaler); ok {
				u = u2
			}
		}
		if u != nil {
			if err := u.UnmarshalText([]byte(s)); err != nil {
				return reflect.Value{}, fmt.Errorf("invalid %s: %w", t, err)
			}
			return v.Elem(), nil
		}
	}

	switch t.Kind() {
	case reflect.Bool:
		b, err := strconv.ParseBool(strings.TrimSpace(s))
		if err != nil {
			return reflect.Value{}, fmt.Errorf("invalid bool %q", s)
		}
		return reflect.ValueOf(b).Convert(t), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("invalid int %q", s)
		}
		return reflect.ValueOf(n).Convert(t), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("invalid uint %q", s)
		}
		return reflect.ValueOf(n).Convert(t), nil
	case reflect.Float32, reflect.Float64:
		f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return reflect.Value{}, fmt.Errorf("invalid float %q", s)
		}
		return reflect.ValueOf(f).Convert(t), nil
	case reflect.Struct:
		return jsonValue(s, t)
	}
	return reflect.Value{}, fmt.Errorf("cannot convert string to %s", t)
}

func parseList(s string, t reflect.Type) (reflect.Value, error) {
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "[") {
		v := reflect.New(t)
		if err := jsonValueInto(trimmed, v.Interface()); err != nil {
			return reflect.Value{}, err
		}
		return v.Elem(), nil
	}
	out := reflect.MakeSlice(t, 0, 4)
	if trimmed == "" {
		return out, nil
	}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		elem, err := convertString(part, t.Elem())
		if err != nil {
			return reflect.Value{}, err
		}
		out = reflect.Append(out, elem)
	}
	return out, nil
}

func jsonValue(s string, t reflect.Type) (reflect.Value, error) {
	out := reflect.New(t)
	if err := jsonValueInto(s, out.Interface()); err != nil {
		return reflect.Value{}, err
	}
	return out.Elem(), nil
}

func jsonValueInto(s string, dst any) error {
	opts := []jsonv2.Options{jsonv2.WithUnmarshalers(newUnmarshalers())}
	return jsonv2.Unmarshal([]byte(s), dst, opts...)
}

// coerce приводит строки дерева к целевым типам перед финальным декодом.
func coerce(v any, t reflect.Type) (any, error) {
	if v == nil {
		return nil, nil
	}
	if t.Kind() == reflect.Ptr {
		return coerce(v, t.Elem())
	}
	if s, ok := v.(string); ok {
		if t.Kind() == reflect.String {
			return s, nil
		}
		rv, err := convertString(s, t)
		if err != nil {
			return nil, err
		}
		if !rv.IsValid() {
			return v, nil
		}
		return rv.Interface(), nil
	}

	switch t.Kind() {
	case reflect.Struct:
		if isOpaque(t) {
			return v, nil
		}
		m, ok := v.(map[string]any)
		if !ok {
			return v, nil
		}
		fields := structFieldTypes(t)
		out := make(map[string]any, len(m))
		for k, vv := range m {
			ft, ok := fields[strings.ToLower(k)]
			if !ok {
				out[k] = vv
				continue
			}
			cv, err := coerce(vv, ft)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			out[k] = cv
		}
		return out, nil

	case reflect.Slice:
		arr, ok := v.([]any)
		if !ok {
			return v, nil
		}
		out := make([]any, len(arr))
		for i, vv := range arr {
			cv, err := coerce(vv, t.Elem())
			if err != nil {
				return nil, fmt.Errorf("[%d]: %w", i, err)
			}
			out[i] = cv
		}
		return out, nil

	case reflect.Map:
		m, ok := v.(map[string]any)
		if !ok {
			return v, nil
		}
		out := make(map[string]any, len(m))
		for k, vv := range m {
			cv, err := coerce(vv, t.Elem())
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			out[k] = cv
		}
		return out, nil
	}
	return v, nil
}

func structFieldTypes(t reflect.Type) map[string]reflect.Type {
	out := make(map[string]reflect.Type, t.NumField())
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := jsonFieldName(f)
		if name == "-" {
			continue
		}
		out[strings.ToLower(name)] = f.Type
	}
	return out
}

func isOpaque(t reflect.Type) bool {
	switch t {
	case durationType, timeType, urlType, addrType, secretType:
		return true
	}
	return t.Kind() == reflect.Struct && t.NumField() == 0
}

// convertAny конвертирует произвольное значение дерева в типизированное.
func convertAny(v any, t reflect.Type) (reflect.Value, error) {
	if v == nil {
		return reflect.Zero(t), nil
	}
	if t.Kind() == reflect.Interface {
		rv := reflect.ValueOf(v)
		if !rv.Type().AssignableTo(t) {
			return reflect.Value{}, fmt.Errorf("%s is not assignable to %s", rv.Type(), t)
		}
		return rv, nil
	}
	if s, ok := v.(string); ok {
		return convertString(s, t)
	}
	out := reflect.New(t)
	if err := decodeInto(v, out.Interface(), false); err != nil {
		return reflect.Value{}, err
	}
	return out.Elem(), nil
}

// applyDefaults заполняет поля из тега default (с резолвом плейсхолдеров).
func applyDefaults(sv reflect.Value, res *resolver) error {
	t := sv.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		fv := sv.Field(i)
		if def, ok := f.Tag.Lookup("default"); ok && def != "" {
			var (
				rv  reflect.Value
				err error
			)
			if res != nil && strings.Contains(def, "${") {
				rv, err = res.expandValue(def, f.Type)
			} else {
				rv, err = convertString(def, f.Type)
			}
			if err != nil {
				return fmt.Errorf("field %s: %w", f.Name, err)
			}
			fv.Set(rv)
			continue
		}
		if isOpaque(f.Type) {
			continue
		}
		if f.Type.Kind() == reflect.Struct {
			if err := applyDefaults(fv, res); err != nil {
				return err
			}
			continue
		}
		if f.Type.Kind() == reflect.Ptr && f.Type.Elem().Kind() == reflect.Struct && hasDefaults(f.Type.Elem(), 0) {
			nv := reflect.New(f.Type.Elem())
			fv.Set(nv)
			if err := applyDefaults(nv.Elem(), res); err != nil {
				return err
			}
		}
	}
	return nil
}

func hasDefaults(t reflect.Type, depth int) bool {
	if depth > 8 || isOpaque(t) || t.Kind() != reflect.Struct {
		return false
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if _, ok := f.Tag.Lookup("default"); ok {
			return true
		}
		ft := f.Type
		if ft.Kind() == reflect.Ptr {
			ft = ft.Elem()
		}
		if hasDefaults(ft, depth+1) {
			return true
		}
	}
	return false
}
