package mongo

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// ErrUnsafeFilter — фильтр/update содержит оператор, выполнение которого на
// сервере небезопасно (серверный JavaScript или вычисление выражений).
var ErrUnsafeFilter = errors.New("mongo: unsafe filter operator")

// blockedOperators — операторы, которые позволяют выполнить произвольный код
// или дорогое выражение на сервере. Любой ключ с `$` вне этого списка
// считается обычным оператором запроса ($eq, $gt, $in, $elemMatch, $set, ...).
var blockedOperators = map[string]bool{
	"$where":       true,
	"$function":    true,
	"$expr":        true,
	"$accumulator": true,
	"$map":         true,
}

// maxFilterDepth ограничивает рекурсию при разборе документа.
const maxFilterDepth = 64

// sanitizeFilter рекурсивно проверяет фильтр или update-документ и отвергает
// небезопасные операторы ($where, $function, $expr, $accumulator, $map), а
// также ключи, содержащие `$` не в виде допустимого оператора.
//
// Приложение может передавать сюда документ, собранный из пользовательского
// JSON; проверка не даёт превратить поле в оператор или внедрить серверный JS.
func sanitizeFilter(filter any) error {
	return sanitizeValue(reflect.ValueOf(filter), 0, true)
}

// sanitizeID проверяет значение _id для UpdateByID/DeleteByID: `$`-операторы
// в идентификаторе запрещены полностью, иначе bson.M{"$ne": nil} превратил бы
// точечное обновление/удаление в массовое.
func sanitizeID(id any) error {
	return sanitizeValue(reflect.ValueOf(id), 0, false)
}

func sanitizeValue(v reflect.Value, depth int, allowOperators bool) error {
	if !v.IsValid() {
		return nil
	}
	if depth > maxFilterDepth {
		return fmt.Errorf("%w: document is nested too deeply", ErrUnsafeFilter)
	}

	if v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		// Разыменование не увеличивает глубину: она считает вложенность
		// документов, а не interface-обёрток.
		return sanitizeValue(v.Elem(), depth, allowOperators)
	}

	// Бинарный документ разбираем, чтобы проверка не обходилась bson.Raw.
	if v.Type() == reflect.TypeFor[bson.Raw]() {
		var doc bson.D
		if err := bson.Unmarshal(v.Bytes(), &doc); err != nil {
			return fmt.Errorf("mongo: invalid filter document: %w", err)
		}
		return sanitizeValue(reflect.ValueOf(doc), depth+1, allowOperators)
	}

	switch v.Kind() {
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return nil
		}
		iter := v.MapRange()
		for iter.Next() {
			key := iter.Key().String()
			if err := checkFilterKey(key, allowOperators); err != nil {
				return err
			}
			if err := sanitizeValue(iter.Value(), depth+1, allowOperators); err != nil {
				return err
			}
		}
		return nil

	case reflect.Slice, reflect.Array:
		// []byte — скалярное значение (например, bson.Binary), не документ.
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return nil
		}
		for i := 0; i < v.Len(); i++ {
			if err := sanitizeValue(v.Index(i), depth+1, allowOperators); err != nil {
				return err
			}
		}
		return nil

	case reflect.Struct:
		// bson.E/bson.D приходят как struct/slice; остальные структуры —
		// типизированные документы приложения, их поля не могут быть
		// операторами (ключи задаёт тег/имя поля).
		if v.Type() == reflect.TypeFor[bson.E]() {
			if err := checkFilterKey(v.Field(0).String(), allowOperators); err != nil {
				return err
			}
			return sanitizeValue(v.Field(1), depth+1, allowOperators)
		}
		return nil

	default:
		return nil
	}
}

// checkFilterKey отвергает опасные `$`-операторы и ключи, где `$` не является
// началом допустимого оператора. При allowOperators=false любой `$`-ключ
// запрещён (идентификаторы).
func checkFilterKey(key string, allowOperators bool) error {
	if !strings.Contains(key, "$") {
		return nil
	}
	if allowOperators && strings.HasPrefix(key, "$") && !blockedOperators[strings.ToLower(key)] {
		return nil
	}
	return fmt.Errorf("%w: %q", ErrUnsafeFilter, key)
}
