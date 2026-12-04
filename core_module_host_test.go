package component_test

import (
	"context"
	_ "embed"
	"strings"
	"testing"

	component "github.com/wago-org/component-model"
)

//go:embed testdata/conformance/wasmtime/generated/modules__0012__L99.wasm
var importedCoreModuleComponent []byte

//go:embed testdata/direct-core-module-import.wasm
var directCoreModuleComponent []byte

//go:embed testdata/conformance/wasmtime/generated/modules__0000__L4.wasm
var coreModuleProviderComponent []byte

//go:embed testdata/conformance/wasmtime/generated/modules__0001__L9.wasm
var coreModuleConsumerComponent []byte

//go:embed testdata/component-argument-core-module.wasm
var componentArgumentCoreModule []byte

var coreModuleExportingFunc = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
	0x01, 0x04, 0x01, 0x60, 0x00, 0x00,
	0x03, 0x02, 0x01, 0x00,
	0x07, 0x05, 0x01, 0x01, 'f', 0x00, 0x00,
	0x0a, 0x04, 0x01, 0x02, 0x00, 0x0b,
}

var coreModuleExportingGlobal = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
	0x06, 0x06, 0x01, 0x7f, 0x00, 0x41, 0x00, 0x0b,
	0x07, 0x05, 0x01, 0x01, 'f', 0x03, 0x00,
}

func TestWithCoreModuleValidatesImportedInstanceModule(t *testing.T) {
	ctx := context.Background()
	runtime, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()

	instantiate := func(opts ...component.Option) error {
		return runtime.WithInstance(ctx, importedCoreModuleComponent, func(*component.Instance) error { return nil }, opts...)
	}

	if err := instantiate(); err == nil || !strings.Contains(err.Error(), `no host core module registered for "foo" "a-module"`) {
		t.Fatalf("missing module error = %v", err)
	}
	if err := instantiate(component.WithCoreModule("foo", "a-module", coreModuleExportingFunc)); err == nil || !strings.Contains(err.Error(), `type mismatch in export `+"`f`") {
		t.Fatalf("wrong module error = %v", err)
	}
	if err := instantiate(component.WithCoreModule("foo", "a-module", coreModuleExportingGlobal)); err != nil {
		t.Fatalf("matching module: %v", err)
	}
}

func TestWithCoreModuleValidatesDirectModule(t *testing.T) {
	ctx := context.Background()
	runtime, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	entered := false
	invoke := func(in *component.Instance) error {
		entered = true
		_, err := in.Invoke(ctx, "run")
		return err
	}
	if err := runtime.WithInstance(ctx, directCoreModuleComponent, invoke); err == nil || !strings.Contains(err.Error(), `no host core module registered for "body"`) || entered {
		t.Fatalf("missing module error = %v, entered = %t", err, entered)
	}
	wrong := component.WithCoreModule("body", "", coreModuleExportingGlobal)
	if err := runtime.WithInstance(ctx, directCoreModuleComponent, invoke, wrong); err == nil || !strings.Contains(err.Error(), "type mismatch in export `f`") || entered {
		t.Fatalf("wrong module error = %v, entered = %t", err, entered)
	}
	match := component.WithCoreModule("body", "", coreModuleExportingFunc)
	if err := runtime.WithInstance(ctx, directCoreModuleComponent, invoke, match); err != nil || !entered {
		t.Fatalf("matching module error = %v, entered = %t", err, entered)
	}
}

func TestExportedCoreModuleFeedsImportedInstance(t *testing.T) {
	ctx := context.Background()
	runtime, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()

	var module []byte
	err = runtime.WithInstance(ctx, coreModuleProviderComponent, func(instance *component.Instance) error {
		var ok bool
		module, ok = instance.CoreModule("a-module")
		if !ok {
			t.Fatal("a-module export was not retained")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.WithInstance(ctx, coreModuleConsumerComponent, func(*component.Instance) error { return nil },
		component.WithCoreModule("foo", "a-module", module)); err != nil {
		t.Fatalf("consume exported core module: %v", err)
	}
}

func TestWithCoreModuleOwnsRegisteredBytes(t *testing.T) {
	ctx := context.Background()
	runtime, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()

	module := append([]byte(nil), coreModuleExportingGlobal...)
	option := component.WithCoreModule("foo", "a-module", module)
	module[0] = 0xff
	if err := runtime.WithInstance(ctx, importedCoreModuleComponent, func(*component.Instance) error { return nil }, option); err != nil {
		t.Fatalf("instantiate after caller mutation: %v", err)
	}
}

func TestCoreModuleFromComponentArgument(t *testing.T) {
	ctx := context.Background()
	runtime, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()

	var result []component.Value
	err = runtime.WithInstance(ctx, componentArgumentCoreModule, func(in *component.Instance) error {
		var err error
		result, err = in.Invoke(ctx, "answer")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 || result[0] != uint32(42) {
		t.Fatalf("answer = %v, want [42]", result)
	}
}
