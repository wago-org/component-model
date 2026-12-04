package binary

import (
	"os"
	"testing"
)

func TestDecodeInstanceTypeRetainsCoreModuleExport(t *testing.T) {
	data, err := os.ReadFile("../../testdata/conformance/wasmtime/generated/modules__0012__L99.wasm")
	if err != nil {
		t.Fatal(err)
	}
	component, err := DecodeBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(component.Imports) != 1 {
		t.Fatalf("imports = %d, want 1", len(component.Imports))
	}
	typ, err := component.ResolveType(component.Imports[0].ExternIndex)
	if err != nil {
		t.Fatal(err)
	}
	instanceType, ok := typ.(InstanceDesc)
	if !ok {
		t.Fatalf("import type = %T, want InstanceDesc", typ)
	}
	moduleType, ok := instanceType.CoreModules["a-module"]
	if !ok || moduleType == nil {
		t.Fatalf("core module export = %#v, want retained a-module type", instanceType.CoreModules)
	}
	if len(moduleType.Exports) != 1 || moduleType.Exports[0].Name != "f" {
		t.Fatalf("module exports = %+v, want f", moduleType.Exports)
	}
}

func TestDecodeInstanceTypeResolvesOuterCoreModuleType(t *testing.T) {
	data, err := os.ReadFile("../../testdata/conformance/wasmtime/generated/modules__0039__L316.wasm")
	if err != nil {
		t.Fatal(err)
	}
	component, err := DecodeBytes(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(component.Imports) != 1 {
		t.Fatalf("imports = %d, want 1", len(component.Imports))
	}
	typ, err := component.ResolveType(component.Imports[0].ExternIndex)
	if err != nil {
		t.Fatal(err)
	}
	instanceType := typ.(InstanceDesc)
	for _, name := range []string{"m1", "m2", "m3"} {
		moduleType, ok := instanceType.CoreModules[name]
		if !ok || moduleType == nil {
			t.Fatalf("core module export %q = %#v, want resolved outer module type", name, moduleType)
		}
	}
}
