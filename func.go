package component

import (
	"context"
	"fmt"
	"reflect"

	"github.com/wago-org/component-model/internal/instance"
)

// Char is a WIT char in a typed host callback. Use rune for char arguments and
// results in component calls, such as Call[rune].
type Char rune

// Caller is implemented by *Component and *Instance.
type Caller interface {
	Call(ctx context.Context, export string, args ...Value) ([]Value, error)
}

// Call invokes export on c and unwraps its single result as R.
// Use the Canonical ABI Go type for R, such as uint32 for WIT u32 or rune for
// WIT char. Use Value for option results that may be nil.
func Call[R any](ctx context.Context, c Caller, export string, args ...Value) (R, error) {
	var zero R
	if c == nil {
		return zero, fmt.Errorf("component: nil caller")
	}
	results, err := c.Call(ctx, export, args...)
	if err != nil {
		return zero, err
	}
	if len(results) != 1 {
		return zero, fmt.Errorf("component: call %q returned %d results, want 1", export, len(results))
	}
	if results[0] == nil && any(zero) == nil {
		return zero, nil
	}
	result, ok := results[0].(R)
	if !ok {
		return zero, fmt.Errorf("component: call %q returned %T, want %v", export, results[0], reflect.TypeOf((*R)(nil)).Elem())
	}
	return result, nil
}

// WithHostFunc registers a Go function as the host implementation of iface/name
// using the signature declared in the component. For a standalone function
// import, pass its import name as iface and "" as name.
//
// WithHostFunc accepts:
//   - Ordinary Go functions with optional leading context.Context, any number
//     of supported parameters (bool, int8..64, uint8..64, float32, float64,
//     Char, string, []byte), and (), error, R, or (R, error) returns.
//   - HostFunc: func(context.Context, []Value) ([]Value, error)
//   - InstanceHostFunc: func(HostCall, []Value) ([]Value, error)
//   - AsyncHostFunc: func(context.Context, []Value, *AsyncCall) error
//
// Typed Go functions also serve async-lowered imports: they run concurrently
// and should honor context cancellation when accepting context.Context.
func WithHostFunc(iface, name string, fn any) Option {
	if fn == nil {
		return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q requires a non-nil function", iface, name))
	}
	switch f := fn.(type) {
	case HostFunc:
		if f == nil {
			return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q requires a non-nil function", iface, name))
		}
		return instance.WithDeclaredImport(iface, name, f)
	case func(context.Context, []Value) ([]Value, error):
		if f == nil {
			return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q requires a non-nil function", iface, name))
		}
		return instance.WithDeclaredImport(iface, name, f)
	case InstanceHostFunc:
		if f == nil {
			return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q requires a non-nil function", iface, name))
		}
		return instance.WithDeclaredInstanceImport(iface, name, f)
	case func(HostCall, []Value) ([]Value, error):
		if f == nil {
			return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q requires a non-nil function", iface, name))
		}
		return instance.WithDeclaredInstanceImport(iface, name, f)
	case AsyncHostFunc:
		if f == nil {
			return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q requires a non-nil function", iface, name))
		}
		return instance.WithDeclaredAsyncImport(iface, name, f)
	case func(context.Context, []Value, *AsyncCall) error:
		if f == nil {
			return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q requires a non-nil function", iface, name))
		}
		return instance.WithDeclaredAsyncImport(iface, name, f)
	}
	return buildTypedFuncOption(iface, name, fn)
}

var (
	contextType = reflect.TypeOf((*context.Context)(nil)).Elem()
	errorType   = reflect.TypeOf((*error)(nil)).Elem()
	byteSliceT  = reflect.TypeOf([]byte(nil))
	charType    = reflect.TypeOf(Char(0))
)

func buildTypedFuncOption(iface, name string, fn any) Option {
	rv := reflect.ValueOf(fn)
	rt := rv.Type()
	if rt.Kind() != reflect.Func || rv.IsNil() {
		return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q expects a non-nil function, got %T", iface, name, fn))
	}

	paramOffset := 0
	hasCtx := false
	if rt.NumIn() > 0 && rt.In(0) == contextType {
		hasCtx = true
		paramOffset = 1
	}

	paramCount := rt.NumIn() - paramOffset
	paramTypes := make([]reflect.Type, paramCount)
	witParams := make([]string, paramCount)
	for i := 0; i < paramCount; i++ {
		pt := rt.In(paramOffset + i)
		wit, ok := goTypeToWIT(pt)
		if !ok {
			return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q: unsupported parameter %d type %v", iface, name, i, pt))
		}
		paramTypes[i] = pt
		witParams[i] = wit
	}

	var (
		hasResult bool
		hasError  bool
		witResult string
	)
	switch rt.NumOut() {
	case 0:
	case 1:
		if rt.Out(0) == errorType {
			hasError = true
		} else {
			wit, ok := goTypeToWIT(rt.Out(0))
			if !ok {
				return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q: unsupported return type %v", iface, name, rt.Out(0)))
			}
			hasResult = true
			witResult = wit
		}
	case 2:
		if rt.Out(1) != errorType {
			return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q: second return type must be error, got %v", iface, name, rt.Out(1)))
		}
		wit, ok := goTypeToWIT(rt.Out(0))
		if !ok {
			return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q: unsupported return type %v", iface, name, rt.Out(0)))
		}
		hasResult = true
		hasError = true
		witResult = wit
	default:
		return instance.WithRegistrationError(fmt.Errorf("component: Func %q %q: functions may return at most (result, error), got %d returns", iface, name, rt.NumOut()))
	}

	adapter := func(ctx context.Context, args []Value) ([]Value, error) {
		if len(args) != paramCount {
			return nil, fmt.Errorf("component: typed host function received %d arguments, want %d", len(args), paramCount)
		}
		in := make([]reflect.Value, rt.NumIn())
		if hasCtx {
			in[0] = reflect.ValueOf(ctx)
		}
		for i := 0; i < paramCount; i++ {
			v, err := coerceABIArg(args[i], paramTypes[i], witParams[i])
			if err != nil {
				return nil, err
			}
			in[paramOffset+i] = v
		}
		out := rv.Call(in)
		if hasError {
			errIdx := 0
			if hasResult {
				errIdx = 1
			}
			if !out[errIdx].IsNil() {
				return nil, out[errIdx].Interface().(error)
			}
		}
		if !hasResult {
			return nil, nil
		}
		return []Value{storeReflectResult(out[0].Interface())}, nil
	}

	return instance.WithTypedDeclaredImport(iface, name, witParams, witResult, adapter)
}

func goTypeToWIT(t reflect.Type) (string, bool) {
	if t == charType {
		return "char", true
	}
	if t == byteSliceT {
		return "list<u8>", true
	}
	switch t.Kind() {
	case reflect.Bool:
		if t.PkgPath() != "" {
			return "", false
		}
		return "bool", true
	case reflect.Int8:
		if t.PkgPath() != "" {
			return "", false
		}
		return "s8", true
	case reflect.Int16:
		if t.PkgPath() != "" {
			return "", false
		}
		return "s16", true
	case reflect.Int32:
		if t.PkgPath() != "" {
			return "", false
		}
		return "s32", true
	case reflect.Int64:
		if t.PkgPath() != "" {
			return "", false
		}
		return "s64", true
	case reflect.Uint8:
		if t.PkgPath() != "" {
			return "", false
		}
		return "u8", true
	case reflect.Uint16:
		if t.PkgPath() != "" {
			return "", false
		}
		return "u16", true
	case reflect.Uint32:
		if t.PkgPath() != "" {
			return "", false
		}
		return "u32", true
	case reflect.Uint64:
		if t.PkgPath() != "" {
			return "", false
		}
		return "u64", true
	case reflect.Float32:
		if t.PkgPath() != "" {
			return "", false
		}
		return "f32", true
	case reflect.Float64:
		if t.PkgPath() != "" {
			return "", false
		}
		return "f64", true
	case reflect.String:
		if t.PkgPath() != "" {
			return "", false
		}
		return "string", true
	default:
		return "", false
	}
}

func coerceABIArg(value Value, target reflect.Type, wit string) (reflect.Value, error) {
	if value != nil {
		rv := reflect.ValueOf(value)
		if rv.Type() == target {
			return rv, nil
		}
	}
	// The canonical ABI represents narrow integers and char as 32-bit Go values.
	switch v := value.(type) {
	case uint32:
		switch target.Kind() {
		case reflect.Uint8:
			return reflect.ValueOf(uint8(v)), nil
		case reflect.Uint16:
			return reflect.ValueOf(uint16(v)), nil
		}
	case int32:
		if target == charType {
			return reflect.ValueOf(Char(v)), nil
		}
		switch target.Kind() {
		case reflect.Int8:
			return reflect.ValueOf(int8(v)), nil
		case reflect.Int16:
			return reflect.ValueOf(int16(v)), nil
		}
	case nil:
		if target == byteSliceT {
			return reflect.Zero(target), nil
		}
	}
	return reflect.Value{}, fmt.Errorf("component: typed host function received %T, want %s", value, wit)
}

func storeReflectResult(value any) Value {
	switch v := value.(type) {
	case uint8:
		return uint32(v)
	case uint16:
		return uint32(v)
	case int8:
		return int32(v)
	case int16:
		return int32(v)
	case Char:
		return rune(v)
	default:
		return value
	}
}
