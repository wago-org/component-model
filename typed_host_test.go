package component_test

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	component "github.com/wago-org/component-model"
)

//go:embed testdata/typed-host.wasm
var typedHostComponent []byte

//go:embed testdata/typed-host-char.wasm
var typedHostCharComponent []byte

func TestTypedHostChar(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	mapChar := component.WithHostFunction("map-char", "", func(_ context.Context, value component.Char) (component.Char, error) {
		switch value {
		case 'é':
			return '🦦', nil
		case '!':
			return 0xd800, nil
		default:
			return 0, fmt.Errorf("unexpected char %U", value)
		}
	})
	for _, export := range []string{"through-guest", "direct"} {
		t.Run(export, func(t *testing.T) {
			prepared, err := rt.Prepare(ctx, typedHostCharComponent, mapChar)
			if err != nil {
				t.Fatal(err)
			}
			defer prepared.Close()
			got, err := component.OneResult[rune](prepared.Call(ctx, export, 'é'))
			if err != nil || got != '🦦' {
				t.Fatalf("call = %U, %v, want U+1F9A6", got, err)
			}
			if _, err := prepared.Call(ctx, export, '!'); err == nil || !strings.Contains(err.Error(), "surrogate") {
				t.Fatalf("call with invalid host result = %v, want a surrogate error", err)
			}
			if _, err := prepared.Call(ctx, export, rune(0x110000)); err == nil || !strings.Contains(err.Error(), "out of range") {
				t.Fatalf("call with invalid argument = %v, want an out-of-range error", err)
			}
		})
	}
	s32 := component.WithHostFunction("map-char", "", func(_ context.Context, value int32) (int32, error) {
		return value, nil
	})
	err = rt.WithInstance(ctx, typedHostCharComponent, func(*component.Instance) error {
		t.Error("linked an s32 callback to a char import")
		return nil
	}, s32)
	if err == nil || !strings.Contains(err.Error(), "typed host callback uses s32, component declares char") {
		t.Fatalf("s32 binding = %v, want a char signature error", err)
	}
}

func TestTypedHostFunctions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	adjust := component.WithHostFunction("adjust", "", func(_ context.Context, value int8) (int8, error) {
		return value + 1, nil
	})
	transform := component.WithHostFunction("transform", "", func(_ context.Context, data []byte) ([]byte, error) {
		data[0]++
		return data, nil
	})
	notifications := make(chan uint32, 1)
	notify := component.WithHostProcedure("notify", "", func(_ context.Context, value uint32) error {
		notifications <- value
		return nil
	})
	err = rt.WithInstance(ctx, typedHostComponent, func(in *component.Instance) error {
		adjusted, err := component.OneResult[int32](in.Invoke(ctx, "adjust", int32(-3)))
		if adjusted != -2 || err != nil {
			return fmt.Errorf("adjust = %d, %v, want -2", adjusted, err)
		}
		input := []component.Value{uint32(3), uint32(8)}
		transformed, err := component.OneResult[[]byte](in.Invoke(ctx, "transform", input))
		if err != nil || !bytes.Equal(transformed, []byte{4, 8}) || input[0] != uint32(3) {
			return fmt.Errorf("transform = %v, %v, input = %v", transformed, err, input)
		}
		results, err := in.Invoke(ctx, "notify", uint32(42))
		if err != nil || len(results) != 0 {
			return fmt.Errorf("notify = %v, %v, want no results", results, err)
		}
		select {
		case value := <-notifications:
			if value != 42 {
				return fmt.Errorf("notified %d, want 42", value)
			}
			return nil
		default:
			return errors.New("notify returned before invoking its callback")
		}
	}, component.WithStrictHostImports(), adjust, transform, notify)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPreparedCallWithOptions(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	adjust := func(offset int8) component.Option {
		return component.WithHostFunction("adjust", "", func(_ context.Context, value int8) (int8, error) {
			return value + offset, nil
		})
	}
	transform := component.WithHostFunction("transform", "", func(_ context.Context, data []byte) ([]byte, error) {
		return append(data, 42), nil
	})
	notify := component.WithHostProcedure("notify", "", func(context.Context, uint32) error { return nil })
	prepared, err := rt.Prepare(ctx, typedHostComponent, component.WithStrictHostImports(), transform, notify)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()

	for _, offset := range []int8{2, 3} {
		got, err := component.OneResult[int32](
			prepared.CallWithOptions(ctx, "adjust", []component.Value{int32(10)}, adjust(offset)),
		)
		if want := 10 + int32(offset); err != nil || got != want {
			t.Fatalf("CallWithOptions = %d, %v, want %d", got, err, want)
		}
	}
	if _, err := prepared.Call(ctx, "adjust", int32(10)); err == nil || !strings.Contains(err.Error(), "adjust") {
		t.Fatalf("Call without the request binding = %v, want a missing adjust import error", err)
	}
	got, err := component.OneResult[[]byte](
		prepared.CallWithOptions(ctx, "transform", []component.Value{[]component.Value{uint32(10)}}, adjust(4)),
	)
	if err != nil || !bytes.Equal(got, []byte{10, 42}) {
		t.Fatalf("Call with shared binding = %v, %v, want [10 42]", got, err)
	}
}

func TestTypedHostRegistrationChecksDeclaredTypes(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	transform := component.WithHostFunction("transform", "", func(_ context.Context, data []byte) ([]byte, error) { return data, nil })
	notify := component.WithHostProcedure("notify", "", func(context.Context, uint32) error { return nil })
	for _, testcase := range []struct {
		name      string
		wasm      []byte
		binding   component.Option
		wantError string
	}{
		{"lowered argument", declaredHostImport, component.WithHostFunction("host", "score", func(context.Context, uint32) (uint32, error) { return 0, nil }), "typed host callback uses u32, component declares record"},
		{"re-exported result", typedHostComponent, component.WithHostFunction("adjust", "", func(context.Context, int8) (int32, error) { return 0, nil }), "typed host callback uses s32, component declares s8"},
		{"procedure arity", typedHostComponent, component.WithHostProcedure("adjust", "", func(context.Context, int8) error { return nil }), "typed host callback returns no results"},
		{"nil callback", typedHostComponent, component.WithHostProcedure[int8]("adjust", "", nil), "has a nil callback"},
	} {
		t.Run(testcase.name, func(t *testing.T) {
			err := rt.WithInstance(ctx, testcase.wasm, func(*component.Instance) error {
				t.Fatal("invalid typed import linked")
				return nil
			}, testcase.binding, transform, notify)
			if err == nil || !strings.Contains(err.Error(), testcase.wantError) {
				t.Fatalf("link error = %v, want %q", err, testcase.wantError)
			}
		})
	}
}

func TestOneResult(t *testing.T) {
	sentinel := errors.New("guest failed")
	if _, err := component.OneResult[uint32](nil, sentinel); err != sentinel {
		t.Fatalf("call error = %v, want sentinel", err)
	}
	if _, err := component.OneResult[uint32]([]component.Value{int32(1)}, nil); err == nil || !strings.Contains(err.Error(), "want uint32") {
		t.Fatalf("type error = %v", err)
	}
	if _, err := component.OneResult[uint32](nil, nil); err == nil {
		t.Fatal("accepted zero results")
	}
	if result, err := component.OneResult[component.Value]([]component.Value{nil}, nil); result != nil || err != nil {
		t.Fatalf("option::none = %v, %v, want nil", result, err)
	}
}

//go:embed testdata/typed-host-arities.wasm
var typedHostAritiesComponent []byte

func TestTypedHostFunctionArities(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	flushed := make(chan struct{}, 1)
	now := component.WithHostFunction0("now", "", func(context.Context) (uint64, error) {
		return 123, nil
	})
	flush := component.WithHostProcedure0("flush", "", func(context.Context) error {
		flushed <- struct{}{}
		return nil
	})
	adjust := component.WithHostFunction2("adjust", "", func(_ context.Context, data []byte, offset int16) (int16, error) {
		return int16(data[0]) + offset, nil
	})
	written := uint32(0)
	write := component.WithHostProcedure2("write", "", func(_ context.Context, channel uint32, data []byte) error {
		if !bytes.Equal(data, []byte{5, 7}) {
			return fmt.Errorf("write data = %v", data)
		}
		written = channel
		return nil
	})
	err = rt.WithInstance(ctx, typedHostAritiesComponent, func(in *component.Instance) error {
		value, err := component.OneResult[uint64](in.Invoke(ctx, "now"))
		if err != nil || value != 123 {
			return fmt.Errorf("now = %d, %v, want 123", value, err)
		}
		if _, err := in.Invoke(ctx, "flush"); err != nil {
			return err
		}
		select {
		case <-flushed:
		default:
			return errors.New("flush returned before invoking its callback")
		}
		data := []component.Value{uint32(5), uint32(7)}
		result, err := component.OneResult[int32](in.Invoke(ctx, "adjust", data, int32(-11)))
		if err != nil || result != -6 {
			return fmt.Errorf("adjust = %d, %v, want -6", result, err)
		}
		if _, err := in.Invoke(ctx, "write", uint32(42), data); err != nil {
			return err
		}
		if written != 42 {
			return fmt.Errorf("write channel = %d, want 42", written)
		}
		return nil
	}, component.WithStrictHostImports(), now, flush, adjust, write)
	if err != nil {
		t.Fatal(err)
	}

	wrongArity := component.WithHostProcedure("flush", "", func(context.Context, uint32) error { return nil })
	wrongOffset := component.WithHostFunction2("adjust", "", func(context.Context, []byte, uint32) (int16, error) {
		return 0, nil
	})
	for _, test := range []struct {
		name    string
		options []component.Option
		want    string
	}{
		{
			name:    "wrong arity",
			options: []component.Option{now, wrongArity, adjust, write},
			want:    "takes 1 parameter, component declares 0",
		},
		{
			name:    "wrong second parameter type",
			options: []component.Option{now, flush, wrongOffset, write},
			want:    `parameter "offset": typed host callback uses u32, component declares s16`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := rt.WithInstance(ctx, typedHostAritiesComponent, func(*component.Instance) error {
				t.Fatal("invalid typed import linked")
				return nil
			}, test.options...)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("link error = %v, want %q", err, test.want)
			}
		})
	}
}
