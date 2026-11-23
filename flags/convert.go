package flags

import (
	"math"
	"reflect"
	"strconv"
	"strings"
)

// parseBool разбирает true/false/1/0 без учёта регистра и внешних пробелов.
// ok == false, если строка не распознана.
func parseBool(s string) (value, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1":
		return true, true
	case "false", "0":
		return false, true
	}
	return false, false
}

// toBool приводит сырое значение источника к bool.
//
// Поддерживаются bool, строки true/false/1/0 и целые числа в строке (без
// учёта регистра) и числа: ненулевое — true. Всё остальное, включая nil и
// NaN, — def.
func toBool(v any, def bool) bool {
	if v == nil {
		return def
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		if b, ok := parseBool(x); ok {
			return b
		}
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n != 0
		}
		return def
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() != 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return rv.Uint() != 0
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		return !math.IsNaN(f) && f != 0
	}
	return def
}

// toString приводит сырое значение источника к строке.
//
// Поддерживаются string, []byte, bool и числа; остальное — def. fmt.Stringer
// намеренно не используется: маскирующие String() типы (например
// config.Secret) иначе попадали бы во флаги в искажённом виде.
func toString(v any, def string) string {
	if v == nil {
		return def
	}
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Bool:
		return strconv.FormatBool(rv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(rv.Uint(), 10)
	case reflect.Float32:
		return strconv.FormatFloat(rv.Float(), 'g', -1, 32)
	case reflect.Float64:
		return strconv.FormatFloat(rv.Float(), 'g', -1, 64)
	}
	return def
}

// toInt приводит сырое значение источника к int.
//
// Поддерживаются целые числа (с проверкой диапазона int), строки по
// strconv.Atoi и float32/float64 без дробной части — так JSON-число 3.0 из
// конфига становится 3. Дробные значения, NaN/Inf и переполнение — def.
func toInt(v any, def int) int {
	if v == nil {
		return def
	}
	if s, ok := v.(string); ok {
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			return def
		}
		return n
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n := rv.Int()
		if n < math.MinInt || n > math.MaxInt {
			return def
		}
		return int(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		n := rv.Uint()
		if n > uint64(math.MaxInt) {
			return def
		}
		return int(n)
	case reflect.Float32, reflect.Float64:
		return intFromFloat(rv.Float(), def)
	}
	return def
}

// intFromFloat принимает только целые конечные float, помещающиеся в int:
// ParseInt с bitSize 0 проверяет диапазон и не зависит от разрядности.
func intFromFloat(f float64, def int) int {
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return def
	}
	n, err := strconv.ParseInt(strconv.FormatFloat(f, 'f', -1, 64), 10, 0)
	if err != nil {
		return def
	}
	return int(n)
}
