package component_test

import (
	"context"
	_ "embed"
	"fmt"
	"reflect"
	"strings"
	"testing"

	component "github.com/wago-org/component-model"
	"github.com/wago-org/component-model/internal/binary"
)

//go:embed testdata/declared-host-import.wasm
var declaredHostImport []byte

//go:embed testdata/declared-host-unnamed-value.wasm
var declaredHostUnnamedValue []byte

//go:embed testdata/declared-host-resource.wasm
var declaredHostResource []byte

//go:embed testdata/declared-host-captured-resource.wasm
var declaredHostCapturedResource []byte

//go:embed testdata/declared-host-nested-resource.wasm
var declaredHostNestedResource []byte

//go:embed testdata/declared-host-enclosing-resource.wasm
var declaredHostEnclosingResource []byte

func TestDeclaredHostImportPreservesOuterTypeVisibility(t *testing.T) {
	_, err := binary.DecodeBytes(declaredHostUnnamedValue)
	if err == nil || !strings.Contains(err.Error(), "has no externally-visible name") {
		t.Fatalf("decode captured private record = %v, want visibility error", err)
	}
}

func TestDeclaredHostImportResolvesOuterComposite(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	score := component.WithDeclaredImport("host", "score", func(_ context.Context, args []component.Value) ([]component.Value, error) {
		want := []component.Value{[]component.Value{[]component.Value{uint32(5), uint32(7)}, uint32(30)}}
		if !reflect.DeepEqual(args, want) {
			return nil, fmt.Errorf("score arguments = %#v, want %#v", args, want)
		}
		return []component.Value{uint32(42)}, nil
	})
	err = rt.WithInstance(ctx, declaredHostImport, func(in *component.Instance) error {
		result, err := in.Invoke(ctx, "run")
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(result, []component.Value{uint32(42)}) {
			return fmt.Errorf("run result = %v, want [42]", result)
		}
		return nil
	}, component.WithStrictHostImports(), score)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPreparedComponentKeepsOwnedCompileCache(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	closed := component.NewCompileCache()
	if err := closed.Close(ctx); err != nil {
		t.Fatal(err)
	}
	score := component.WithDeclaredImport("host", "score", func(context.Context, []component.Value) ([]component.Value, error) {
		return []component.Value{uint32(42)}, nil
	})
	source := append([]byte(nil), declaredHostImport...)
	prepared, err := rt.Prepare(ctx, source, score)
	clear(source)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()

	replace := component.WithCompileCache(closed)
	for _, test := range []struct {
		name string
		opt  component.Option
	}{
		{"per call", replace},
		{"interface factory", component.WithInterfaceOptions("host", func() []component.Option {
			return []component.Option{replace}
		})},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := prepared.WithInstance(ctx, func(in *component.Instance) error {
				got, err := in.Invoke(ctx, "run")
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(got, []component.Value{uint32(42)}) {
					return fmt.Errorf("run returned %v, want [42]", got)
				}
				return nil
			}, test.opt)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDeclaredHostImportUsesRegisteredResource(t *testing.T) {
	checkDeclaredHostResource(t, declaredHostResource, "host", "host")
}

func TestDeclaredHostImportUsesCapturedResource(t *testing.T) {
	checkDeclaredHostResource(t, declaredHostCapturedResource, "store", "ops")
}

func TestDeclaredHostImportUsesNestedCapturedResource(t *testing.T) {
	checkDeclaredHostResource(t, declaredHostNestedResource, "store", "ops#nested")
}

func TestNestedResourceAliasRejectsDifferentTag(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, declaredHostNestedResource, func(*component.Instance) error {
		t.Error("component with mismatched resource tags was instantiated")
		return nil
	}, component.WithResourceTag("store", "item", 1001),
		component.WithResourceTag("ops#nested", "item", 1002))
	if err == nil || !strings.Contains(err.Error(), "mismatched resource types") {
		t.Fatalf("conflicting resource tags: %v", err)
	}
}

func TestDeclaredHostImportUsesEnclosingInterfaceResource(t *testing.T) {
	for _, iface := range []string{"host", "example:host/outer@1.0.0", "example:host/outer@1.2.3"} {
		t.Run(iface, func(t *testing.T) {
			checkDeclaredHostResource(t, declaredHostEnclosingResource, iface, iface+"#nested")
		})
	}
}

func checkDeclaredHostResource(t *testing.T, wasm []byte, store, ops string) {
	t.Helper()
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	const tag, rep = 1001, uint32(77)
	type stateKey struct{}
	key := stateKey{}
	var borrowed, dropped []uint32
	options := []component.Option{
		component.WithStrictHostImports(),
		component.WithHostState(key, rep),
		component.WithResourceTag(store, "item", tag),
		component.WithHostResourceDtor(tag, func(_ context.Context, value uint32) error {
			dropped = append(dropped, value)
			return nil
		}),
		component.WithDeclaredInstanceImport(store, "make", func(call component.HostCall, _ []component.Value) ([]component.Value, error) {
			value, ok := call.Instance.HostState(key).(uint32)
			if !ok {
				return nil, fmt.Errorf("missing resource representation in host state")
			}
			return []component.Value{value}, nil
		}),
		component.WithDeclaredImport(ops, "check", func(_ context.Context, args []component.Value) ([]component.Value, error) {
			borrowed = append(borrowed, args[0].(uint32))
			return nil, nil
		}),
	}
	err = rt.WithInstance(ctx, wasm, func(in *component.Instance) error {
		_, err := in.Invoke(ctx, "run")
		return err
	}, options...)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(borrowed, []uint32{rep}) || !reflect.DeepEqual(dropped, []uint32{rep}) {
		t.Fatalf("resource reps borrowed = %v, dropped = %v, want [%d] in both", borrowed, dropped, rep)
	}
}
