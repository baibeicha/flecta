package config

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// ValidateStruct проверяет теги validate и метод Validate() у структуры.
func ValidateStruct(v any) error {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Ptr {
		if rv.IsNil() {
			return errors.New("config: nil struct")
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return fmt.Errorf("config: ValidateStruct expects a struct, got %s", rv.Kind())
	}
	return errors.Join(validateStruct(rv)...)
}

// validateStruct возвращает ошибки тегов validate и пользовательского Validate().
func validateStruct(sv reflect.Value) []error { return validateValue(sv, "") }

func validateValue(sv reflect.Value, prefix string) []error {
	var errs []error
	t := sv.Type()

	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		fv := sv.Field(i)

		name := jsonFieldName(f)
		if name != "-" {
			full := name
			if prefix != "" {
				full = prefix + "." + name
			}

			if tag, ok := f.Tag.Lookup("validate"); ok && tag != "" {
				for _, rule := range strings.Split(tag, ",") {
					rule = strings.TrimSpace(rule)
					if rule == "" {
						continue
					}
					if err := checkRule(rule, fv); err != nil {
						errs = append(errs, fmt.Errorf("%s: %w", full, err))
						if ruleName, _, _ := strings.Cut(rule, "="); ruleName == "required" {
							break
						}
					}
				}
			}

			ft := f.Type
			if ft.Kind() == reflect.Ptr {
				if fv.IsNil() {
					continue
				}
				ft = ft.Elem()
				fv = fv.Elem()
			}
			if ft.Kind() == reflect.Struct && !isOpaque(ft) {
				errs = append(errs, validateValue(fv, full)...)
			}
		}
	}

	if sv.CanAddr() {
		if v, ok := sv.Addr().Interface().(interface{ Validate() error }); ok {
			if err := v.Validate(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errs
}

func checkRule(rule string, fv reflect.Value) error {
	name, arg, _ := strings.Cut(rule, "=")
	switch name {
	case "required":
		if fv.IsZero() {
			return errors.New("required")
		}
		return nil
	case "min", "max":
		return checkBound(arg, fv, name == "min")
	case "oneof":
		return checkOneOf(arg, fv)
	}
	return fmt.Errorf("unknown rule %q", name)
}

func checkBound(arg string, fv reflect.Value, isMin bool) error {
	bad := func(want, got any) error {
		if isMin {
			return fmt.Errorf("must be >= %v (got %v)", want, got)
		}
		return fmt.Errorf("must be <= %v (got %v)", want, got)
	}

	switch fv.Kind() {
	case reflect.String, reflect.Slice, reflect.Map, reflect.Array:
		want, err := strconv.Atoi(arg)
		if err != nil {
			return fmt.Errorf("invalid bound %q", arg)
		}
		got := fv.Len()
		if (isMin && got < want) || (!isMin && got > want) {
			return bad(want, got)
		}
		return nil

	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if fv.Type() == durationType {
			want, err := time.ParseDuration(arg)
			if err != nil {
				return fmt.Errorf("invalid duration bound %q", arg)
			}
			got := time.Duration(fv.Int())
			if (isMin && got < want) || (!isMin && got > want) {
				return bad(want, got)
			}
			return nil
		}
		want, err := strconv.ParseInt(arg, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid bound %q", arg)
		}
		got := fv.Int()
		if (isMin && got < want) || (!isMin && got > want) {
			return bad(want, got)
		}
		return nil

	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		want, err := strconv.ParseUint(arg, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid bound %q", arg)
		}
		got := fv.Uint()
		if (isMin && got < want) || (!isMin && got > want) {
			return bad(want, got)
		}
		return nil

	case reflect.Float32, reflect.Float64:
		want, err := strconv.ParseFloat(arg, 64)
		if err != nil {
			return fmt.Errorf("invalid bound %q", arg)
		}
		got := fv.Float()
		if (isMin && got < want) || (!isMin && got > want) {
			return bad(want, got)
		}
	}
	return nil
}

func checkOneOf(arg string, fv reflect.Value) error {
	if fv.Kind() != reflect.String {
		return fmt.Errorf("oneof is supported only for strings")
	}
	got := fv.String()
	for _, want := range strings.Fields(arg) {
		if got == want {
			return nil
		}
	}
	return fmt.Errorf("must be one of [%s] (got %q)", arg, got)
}
