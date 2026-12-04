package binary

import (
	_ "embed"
	"testing"
)

//go:embed testdata/imported-component-core-module.wasm
var importedComponentCoreModule []byte

func TestDecodeCoreModuleAliasFromImportedComponent(t *testing.T) {
	if _, err := DecodeBytes(importedComponentCoreModule); err != nil {
		t.Fatal(err)
	}
}

func TestValidateImportAndCanonTypeIndexes(t *testing.T) {
	c := &Component{Types: []Type{
		{Descriptor: FuncDesc{}},
		{Descriptor: InstanceDesc{}},
		{Descriptor: ComponentDesc{}},
	}}

	for _, im := range []Import{
		{ExternType: 0x01, ExternIndex: 0},
		{ExternType: 0x05, ExternIndex: 1},
		{ExternType: 0x04, ExternIndex: 2},
	} {
		if err := validateImportIndex(c, im); err != nil {
			t.Fatalf("valid import %#v: %v", im, err)
		}
	}
	if err := validateImportIndex(c, Import{ExternType: 0x01, ExternIndex: 1}); err == nil {
		t.Fatal("accepted instance type for function import")
	}
	if err := validateCanonIndex(c, Canon{Kind: CanonKindLift, TypeIdx: 1}); err == nil {
		t.Fatal("accepted instance type for canonical lift")
	}
	if err := validateCanonIndex(c, Canon{Kind: CanonKindLift, TypeIdx: 99}); err == nil {
		t.Fatal("accepted out-of-bounds canonical lift type")
	}
}

func TestValidateExportIndexes(t *testing.T) {
	c := &Component{
		ComponentFuncSpace:     make([]ComponentFuncSpaceEntry, 1),
		ComponentInstanceSpace: make([]ComponentInstanceSpaceEntry, 1),
		CoreFuncSpace:          make([]CoreFuncSpaceEntry, 1),
		CoreModuleSpace:        make([]CoreModuleSpaceEntry, 1),
		TypeSpace:              make([]TypeSpaceEntry, 1),
		coreTypeSpace:          make([]CoreTypeKind, 1),
	}
	for _, ex := range []Export{
		{ExternType: 0x01, ExternIndex: 1},
		{ExternType: 0x03, ExternIndex: 1},
		{ExternType: 0x05, ExternIndex: 1},
		{ExternType: 0x00, CoreSort: 0x00, ExternIndex: 1},
		{ExternType: 0x00, CoreSort: 0x10, ExternIndex: 1},
		{ExternType: 0x00, CoreSort: 0x11, ExternIndex: 1},
	} {
		if err := validateExportIndex(c, ex); err == nil {
			t.Fatalf("accepted out-of-bounds export %#v", ex)
		}
	}

	typed := &Component{Types: []Type{{Descriptor: InstanceDesc{}}}}
	if err := validateExportAscription(typed, Export{Ascribed: true, AscribedExternType: 0x01}); err == nil {
		t.Fatal("accepted instance type for function export ascription")
	}
}

func TestValidateAliasExportsRejectsMissingLocalExports(t *testing.T) {
	t.Run("component instance", func(t *testing.T) {
		c := &Component{
			Instances:              []Instance{{Kind: 0x01}},
			ComponentInstanceSpace: []ComponentInstanceSpaceEntry{{Kind: ComponentInstanceFromDefinition}},
			Aliases:                []AliasDef{{Sort: 0x03, TargetKind: 0x00, Name: "missing"}},
		}
		if err := validateAliasExports(c); err == nil {
			t.Fatal("expected missing component-instance export error")
		}
	})

	t.Run("core instance", func(t *testing.T) {
		c := &Component{
			CoreInstances: []CoreInstance{{Kind: 0x01}},
			Aliases:       []AliasDef{{Sort: 0x00, CoreSort: 0x00, TargetKind: 0x01, Name: "missing"}},
		}
		if err := validateAliasExports(c); err == nil {
			t.Fatal("expected missing core-instance export error")
		}
	})
}
