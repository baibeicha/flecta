package web

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
)

var (
	ctxType = reflect.TypeFor[context.Context]()
	errType = reflect.TypeFor[error]()
)

// handlerSpec — проверенная сигнатура хендлера.
type handlerSpec struct {
	fn   reflect.Value
	in   reflect.Type // nil, если входной структуры нет
	out  reflect.Type // nil, если хендлер возвращает только error
	name string
}

// compileHandler принимает только четыре формы:
//
//	func(ctx) error
//	func(ctx, *In) error
//	func(ctx) (Out, error)
//	func(ctx, *In) (Out, error)
func compileHandler(h any) (*handlerSpec, error) {
	v := reflect.ValueOf(h)
	if !v.IsValid() || v.Kind() != reflect.Func {
		return nil, fmt.Errorf("handler must be a function, got %T", h)
	}
	t := v.Type()
	if t.IsVariadic() {
		return nil, fmt.Errorf("handler %s must not be variadic", t)
	}
	if t.NumIn() < 1 || t.NumIn() > 2 {
		return nil, fmt.Errorf("handler must be func(ctx[, *In]) ([Out,] error), got %s", t)
	}
	if t.In(0) != ctxType {
		return nil, fmt.Errorf("first handler parameter must be context.Context, got %s", t.In(0))
	}

	var in reflect.Type
	if t.NumIn() == 2 {
		in = t.In(1)
		if in.Kind() != reflect.Ptr || in.Elem().Kind() != reflect.Struct {
			return nil, fmt.Errorf("second handler parameter must be a pointer to struct, got %s", in)
		}
	}

	if t.NumOut() < 1 || t.NumOut() > 2 {
		return nil, fmt.Errorf("handler must return error or (Out, error), got %s", t)
	}
	if t.Out(t.NumOut()-1) != errType {
		return nil, fmt.Errorf("last handler result must be error, got %s", t.Out(t.NumOut()-1))
	}
	var out reflect.Type
	if t.NumOut() == 2 {
		out = t.Out(0)
	}

	name := "handler"
	if fn := runtime.FuncForPC(v.Pointer()); fn != nil {
		name = fn.Name()
	}
	return &handlerSpec{fn: v, in: in, out: out, name: name}, nil
}
