package component

import (
	"context"
	"fmt"
	"reflect"

	"github.com/wago-org/component-model/internal/instance"
)

// Char is a WIT char in a typed host callback. Use rune for char arguments and
// results in component calls, such as Instance.Invoke and OneResult.
type Char rune

// HostValue is a Go type supported by WithHostFunction and WithHostProcedure.
// Integer widths and signedness match WIT exactly. A []byte maps to list<u8>.
type HostValue interface {
	bool | int8 | int16 | int32 | int64 | uint8 | uint16 | uint32 | uint64 | float32 | float64 | Char | string | []byte
}

// WithHostFunction binds a typed Go function to a WIT import with one
// parameter and one result. Linking checks their types against the component
// declaration. For async lowers, the function follows HostFunc.Async:
// it may run concurrently and must honor cancellation. Use an empty name
// for a standalone import.
func WithHostFunction[A, R HostValue](iface, name string, fn func(context.Context, A) (R, error)) Option {
	var adapter HostFunc
	if fn != nil {
		adapter = func(ctx context.Context, args []Value) ([]Value, error) {
			if err := checkHostArity(args, 1); err != nil {
				return nil, err
			}
			arg, err := readHostValue[A](args[0])
			if err != nil {
				return nil, err
			}
			value, err := fn(ctx, arg)
			if err != nil {
				return nil, err
			}
			return []Value{storeHostValue(value)}, nil
		}
	}
	return instance.WithTypedDeclaredImport(iface, name, []string{hostValueType[A]()}, hostValueType[R](), adapter)
}

// WithHostProcedure binds a typed Go function to a WIT import with one
// parameter and no result. It uses the same calling conventions as
// WithHostFunction. Returning an error aborts the guest call.
// Use an empty name for a standalone import.
func WithHostProcedure[A HostValue](iface, name string, fn func(context.Context, A) error) Option {
	var adapter HostFunc
	if fn != nil {
		adapter = func(ctx context.Context, args []Value) ([]Value, error) {
			if err := checkHostArity(args, 1); err != nil {
				return nil, err
			}
			arg, err := readHostValue[A](args[0])
			if err != nil {
				return nil, err
			}
			return nil, fn(ctx, arg)
		}
	}
	return instance.WithTypedDeclaredImport(iface, name, []string{hostValueType[A]()}, "", adapter)
}

// WithHostFunction0 is WithHostFunction for a WIT import with no parameters.
func WithHostFunction0[R HostValue](iface, name string, fn func(context.Context) (R, error)) Option {
	var adapter HostFunc
	if fn != nil {
		adapter = func(ctx context.Context, args []Value) ([]Value, error) {
			if err := checkHostArity(args, 0); err != nil {
				return nil, err
			}
			value, err := fn(ctx)
			if err != nil {
				return nil, err
			}
			return []Value{storeHostValue(value)}, nil
		}
	}
	return instance.WithTypedDeclaredImport(iface, name, nil, hostValueType[R](), adapter)
}

// WithHostProcedure0 is WithHostProcedure for a WIT import with no parameters.
func WithHostProcedure0(iface, name string, fn func(context.Context) error) Option {
	var adapter HostFunc
	if fn != nil {
		adapter = func(ctx context.Context, args []Value) ([]Value, error) {
			if err := checkHostArity(args, 0); err != nil {
				return nil, err
			}
			return nil, fn(ctx)
		}
	}
	return instance.WithTypedDeclaredImport(iface, name, nil, "", adapter)
}

// WithHostFunction2 is WithHostFunction for a WIT import with two parameters.
func WithHostFunction2[A, B, R HostValue](iface, name string, fn func(context.Context, A, B) (R, error)) Option {
	var adapter HostFunc
	if fn != nil {
		adapter = func(ctx context.Context, args []Value) ([]Value, error) {
			first, second, err := readHostPair[A, B](args)
			if err != nil {
				return nil, err
			}
			value, err := fn(ctx, first, second)
			if err != nil {
				return nil, err
			}
			return []Value{storeHostValue(value)}, nil
		}
	}
	return instance.WithTypedDeclaredImport(iface, name, []string{hostValueType[A](), hostValueType[B]()}, hostValueType[R](), adapter)
}

// WithHostProcedure2 is WithHostProcedure for a WIT import with two parameters.
func WithHostProcedure2[A, B HostValue](iface, name string, fn func(context.Context, A, B) error) Option {
	var adapter HostFunc
	if fn != nil {
		adapter = func(ctx context.Context, args []Value) ([]Value, error) {
			first, second, err := readHostPair[A, B](args)
			if err != nil {
				return nil, err
			}
			return nil, fn(ctx, first, second)
		}
	}
	return instance.WithTypedDeclaredImport(iface, name, []string{hostValueType[A](), hostValueType[B]()}, "", adapter)
}

func readHostPair[A, B HostValue](args []Value) (A, B, error) {
	var first A
	var second B
	if err := checkHostArity(args, 2); err != nil {
		return first, second, err
	}
	first, err := readHostValue[A](args[0])
	if err != nil {
		return first, second, err
	}
	second, err = readHostValue[B](args[1])
	return first, second, err
}

func hostValueType[T HostValue]() string {
	var zero T
	switch any(zero).(type) {
	case bool:
		return "bool"
	case int8:
		return "s8"
	case int16:
		return "s16"
	case int32:
		return "s32"
	case int64:
		return "s64"
	case uint8:
		return "u8"
	case uint16:
		return "u16"
	case uint32:
		return "u32"
	case uint64:
		return "u64"
	case float32:
		return "f32"
	case float64:
		return "f64"
	case Char:
		return "char"
	case string:
		return "string"
	case []byte:
		return "list<u8>"
	default:
		panic("component: unsupported host value type")
	}
}

func checkHostArity(args []Value, want int) error {
	if len(args) != want {
		return fmt.Errorf("component: typed host function received %d arguments, want %d", len(args), want)
	}
	return nil
}

func readHostValue[T HostValue](value Value) (T, error) {
	var zero T
	if arg, ok := value.(T); ok {
		return arg, nil
	}
	// The canonical ABI represents narrow integers and char as 32-bit Go values.
	switch v := value.(type) {
	case uint32:
		switch any(zero).(type) {
		case uint8:
			return any(uint8(v)).(T), nil
		case uint16:
			return any(uint16(v)).(T), nil
		}
	case int32:
		switch any(zero).(type) {
		case int8:
			return any(int8(v)).(T), nil
		case int16:
			return any(int16(v)).(T), nil
		case Char:
			return any(Char(v)).(T), nil
		}
	}
	return zero, fmt.Errorf("component: typed host function received %T, want %s", value, hostValueType[T]())
}

func storeHostValue[T HostValue](value T) Value {
	switch v := any(value).(type) {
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

// OneResult returns the only result of a successful component call as T.
// Use the Canonical ABI Go type for T, such as uint32 for WIT u32.
// Use Value for option results that may contain nil.
func OneResult[T any](results []Value, err error) (T, error) {
	var zero T
	if err != nil {
		return zero, err
	}
	if len(results) != 1 {
		return zero, fmt.Errorf("component: call returned %d results, want 1", len(results))
	}
	if results[0] == nil && any(zero) == nil {
		return zero, nil
	}
	result, ok := results[0].(T)
	if !ok {
		return zero, fmt.Errorf("component: call returned %T, want %v", results[0], reflect.TypeOf((*T)(nil)).Elem())
	}
	return result, nil
}
