package component_test

import (
	"bytes"
	"context"
	"math"
	"strings"
	"testing"

	component "github.com/wago-org/component-model"
	"github.com/wago-org/component-model/internal/abi"
)

func TestSimpleFuncWithoutContextOrError(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	var notified uint32
	imports := component.NewImports()
	imports.HostFunc("adjust", "", func(v int8) int8 { return v + 10 })
	imports.HostFunc("transform", "", func(data []byte) []byte { return append(data, 99) })
	imports.HostFunc("notify", "", func(v uint32) { notified = v })

	comp, err := rt.Compile(ctx, typedHostComponent, component.WithImports(imports))
	if err != nil {
		t.Fatal(err)
	}
	defer comp.Close()

	got, err := component.Call[int32](ctx, comp, "adjust", int32(5))
	if err != nil || got != 15 {
		t.Fatalf("adjust(5) = %d, %v, want 15", got, err)
	}
	out, err := component.Call[[]byte](ctx, comp, "transform", []component.Value{uint32(1), uint32(2)})
	if err != nil || !bytes.Equal(out, []byte{1, 2, 99}) {
		t.Fatalf("transform = %v, %v, want [1 2 99]", out, err)
	}
	if _, err := comp.Call(ctx, "notify", uint32(77)); err != nil {
		t.Fatal(err)
	}
	if notified != 77 {
		t.Fatalf("notified = %d, want 77", notified)
	}
}

func TestStrictHostImportsEnabledByDefault(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	// Missing required host imports should fail closed by default.
	err = rt.WithInstance(ctx, declaredHostImport, func(*component.Instance) error {
		t.Fatal("instantiated component with missing imports under default strict mode")
		return nil
	})
	if err == nil {
		t.Fatal("expected error for missing host imports by default")
	}

	// Explicit opt-out allows instantiation when unused imports are omitted.
	err = rt.WithInstance(ctx, declaredHostImport, func(*component.Instance) error {
		return nil
	}, component.WithAllowUnboundImports())
	if err != nil {
		t.Fatalf("AllowUnboundImports failed: %v", err)
	}
}

func TestFuncRejectsInvalidSignaturesWithoutPanicking(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	for _, tc := range []struct {
		name string
		fn   any
		want string
	}{
		{"not a func", 123, "non-nil function"},
		{"unsupported param", func(chan int) {}, "unsupported parameter"},
		{"unsupported return", func() chan int { return nil }, "unsupported return"},
		{"too many returns", func() (int32, int32, error) { return 0, 0, nil }, "at most (result, error)"},
		{"non-error second return", func() (int32, int32) { return 0, 0 }, "second return type must be error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := rt.WithInstance(ctx, typedHostComponent, func(*component.Instance) error {
				return nil
			}, component.WithHostFunc("adjust", "", tc.fn))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestMaxHandlesAndNilSafety(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	// Nil options are ignored safely; MaxHandles(0) blocks handle allocation.
	err = rt.WithInstance(ctx, declaredHostImport, func(in *component.Instance) error {
		if _, err := in.Resources().TryNewOwn(1, 1); err == nil {
			t.Fatal("expected handle allocation to fail with MaxHandles(0)")
		}
		if _, err := in.Call(nil, "run"); err == nil {
			t.Fatal("expected nil context error")
		}
		return nil
	}, nil, component.WithMaxHandles(0), component.WithHostFunc("host", "score", func(context.Context, []component.Value) ([]component.Value, error) {
		return []component.Value{uint32(1)}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}

	// Nil receivers do not panic.
	var nilRT *component.Runtime
	if err := nilRT.Close(); err != nil {
		t.Fatalf("nil runtime Close: %v", err)
	}
	var nilComp *component.Component
	if err := nilComp.Close(); err != nil {
		t.Fatalf("nil component Close: %v", err)
	}
	if err := nilComp.WithInstance(ctx, func(*component.Instance) error { return nil }); err == nil {
		t.Fatal("expected error on nil component WithInstance")
	}
}

func TestLoadBudgetReserveValuesOverflow(t *testing.T) {
	budget := abi.NewTransferLoadBudget()
	if err := budget.ReserveValues(math.MaxUint64); err == nil {
		t.Fatal("expected overflow error from ReserveValues(MaxUint64)")
	}
}
