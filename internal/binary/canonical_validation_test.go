package binary

import (
	"strings"
	"testing"

	corewasm "github.com/wago-org/wago/src/core/compiler/wasm"
)

func TestValidateCanonicalOptions(t *testing.T) {
	tests := []struct {
		name  string
		canon Canon
	}{
		{name: "conflicting encodings", canon: Canon{Kind: CanonKindLift, Opts: []CanonOpt{{Kind: 0x00}, {Kind: 0x01}}}},
		{name: "duplicate memory", canon: Canon{Kind: CanonKindLift, Opts: []CanonOpt{{Kind: 0x03}, {Kind: 0x03}}}},
		{name: "duplicate realloc", canon: Canon{Kind: CanonKindLift, Opts: []CanonOpt{{Kind: 0x03}, {Kind: 0x04}, {Kind: 0x04}}}},
		{name: "duplicate post return", canon: Canon{Kind: CanonKindLift, Opts: []CanonOpt{{Kind: 0x05}, {Kind: 0x05}}}},
		{name: "realloc without memory", canon: Canon{Kind: CanonKindLift, Opts: []CanonOpt{{Kind: 0x04}}}},
		{name: "lower with post return", canon: Canon{Kind: CanonKindLower, Opts: []CanonOpt{{Kind: 0x05}}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := validateCanonicalOptions(test.canon); err == nil {
				t.Fatal("expected invalid canonical options")
			}
		})
	}

	valid := Canon{Kind: CanonKindLift, Opts: []CanonOpt{{Kind: 0x00}, {Kind: 0x03}, {Kind: 0x04}, {Kind: 0x05}}}
	if err := validateCanonicalOptions(valid); err != nil {
		t.Fatalf("valid canonical options: %v", err)
	}
}

func TestValidateCanonicalABIRequirements(t *testing.T) {
	stringRef := TypeRef{Primitive: "string"}
	c := &Component{
		Types:   []Type{{Descriptor: FuncDesc{Params: []FuncParam{{Name: "value", Type: stringRef}}}}},
		Aliases: []AliasDef{{Sort: 0x00, CoreSort: 0x02}},
	}
	if err := validateCanonicalABI(c, Canon{Kind: CanonKindLift, TypeIdx: 0}); err == nil {
		t.Fatal("accepted string parameter without memory and realloc")
	}
	valid := Canon{Kind: CanonKindLift, TypeIdx: 0, Opts: []CanonOpt{{Kind: 0x03}, {Kind: 0x04}}}
	if err := validateCanonicalABI(c, valid); err != nil {
		t.Fatalf("string parameter with memory and realloc: %v", err)
	}
	invalidMemory := valid
	invalidMemory.Opts = []CanonOpt{{Kind: 0x03, Idx: 1}, {Kind: 0x04}}
	if err := validateCanonicalABI(c, invalidMemory); err == nil {
		t.Fatal("accepted out-of-bounds canonical memory")
	}
}

func TestCanonicalLiftReportsCoreSignatureMismatch(t *testing.T) {
	u32, u64 := TypeRef{Primitive: "u32"}, TypeRef{Primitive: "u64"}
	imported := FuncDesc{Params: []FuncParam{{Name: "n", Type: u32}}, Results: FuncResults{Unnamed: &u64}}
	lifted := FuncDesc{Params: []FuncParam{{Name: "n", Type: u64}}, Results: FuncResults{Unnamed: &u32}}
	c := &Component{
		Types:              []Type{{Descriptor: imported}},
		Imports:            []Import{{ExternType: 0x01, ExternIndex: 0}},
		ComponentFuncSpace: []ComponentFuncSpaceEntry{{Kind: ComponentFuncFromImport}},
		Canons:             []Canon{{Kind: CanonKindLower}},
		CoreFuncSpace:      []CoreFuncSpaceEntry{{Kind: CoreFuncFromCanon}},
	}
	canon := Canon{Kind: CanonKindLift, CoreFuncIdx: 0}
	if err := validateCanonicalCoreSignatures(c, canon, imported); err != nil {
		t.Fatalf("matching signature: %v", err)
	}
	err := validateCanonicalCoreSignatures(c, canon, lifted)
	const want = "core function 0 has signature [i32] -> [i64], want [i64] -> [i32]"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("mismatched signature error = %v, want %q", err, want)
	}
}

func TestValidateAsyncLiftCoreSignatures(t *testing.T) {
	u32 := TypeRef{Primitive: "u32"}
	void := FuncDesc{}
	packed := FuncDesc{Results: FuncResults{Unnamed: &u32}}
	callback := FuncDesc{
		Params:  []FuncParam{{Name: "event", Type: u32}, {Name: "p1", Type: u32}, {Name: "p2", Type: u32}},
		Results: FuncResults{Unnamed: &u32},
	}
	componentType := FuncDesc{Async: true, Results: FuncResults{Unnamed: &u32}}
	c := &Component{
		Bytes: []byte{0},
		Types: []Type{{Descriptor: void}, {Descriptor: packed}, {Descriptor: callback}, {Descriptor: componentType}},
		Imports: []Import{
			{ExternType: 0x01, ExternIndex: 0},
			{ExternType: 0x01, ExternIndex: 1},
			{ExternType: 0x01, ExternIndex: 2},
		},
		ComponentFuncSpace: []ComponentFuncSpaceEntry{
			{Kind: ComponentFuncFromImport, Import: 0},
			{Kind: ComponentFuncFromImport, Import: 1},
			{Kind: ComponentFuncFromImport, Import: 2},
		},
		Canons: []Canon{
			{Kind: CanonKindLower, FuncIdx: 0},
			{Kind: CanonKindLower, FuncIdx: 1},
			{Kind: CanonKindLower, FuncIdx: 2},
		},
		CoreFuncSpace: []CoreFuncSpaceEntry{
			{Kind: CoreFuncFromCanon, Canon: 0},
			{Kind: CoreFuncFromCanon, Canon: 1},
			{Kind: CoreFuncFromCanon, Canon: 2},
		},
	}
	for _, test := range []struct {
		name    string
		entry   uint32
		opts    []CanonOpt
		wantErr string
	}{
		{"stackful", 0, []CanonOpt{{Kind: 0x06}}, ""},
		{"stackful with core result", 1, []CanonOpt{{Kind: 0x06}}, "core function 1 has signature [] -> [i32], want [] -> []"},
		{"callback", 1, []CanonOpt{{Kind: 0x06}, {Kind: 0x07, Idx: 2}}, ""},
		{"callback with void entry", 0, []CanonOpt{{Kind: 0x06}, {Kind: 0x07, Idx: 2}}, "core function 0 has signature [] -> [], want [] -> [i32]"},
		{"callback with wrong event signature", 1, []CanonOpt{{Kind: 0x06}, {Kind: 0x07, Idx: 1}}, "callback` core function 1 has signature [] -> [i32], want [i32 i32 i32] -> [i32]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateCanonicalABI(c, Canon{Kind: CanonKindLift, TypeIdx: 3, CoreFuncIdx: test.entry, Opts: test.opts})
			if test.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func TestCanonicalAsyncLowerProvidesItsCoreSignature(t *testing.T) {
	u64 := TypeRef{Primitive: "u64"}
	fd := FuncDesc{Async: true, Results: FuncResults{Unnamed: &u64}}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		fd.Params = append(fd.Params, FuncParam{Name: name, Type: u64})
	}
	c := &Component{
		Types:              []Type{{Descriptor: fd}},
		Imports:            []Import{{ExternType: 0x01, ExternIndex: 0}},
		ComponentFuncSpace: []ComponentFuncSpaceEntry{{Kind: ComponentFuncFromImport}},
		Canons:             []Canon{{Kind: CanonKindLower, Opts: []CanonOpt{{Kind: 0x06}}}},
		CoreFuncSpace:      []CoreFuncSpaceEntry{{Kind: CoreFuncFromCanon}},
	}
	sig, known, err := coreFunctionSignature(c, 0, 0)
	if err != nil || !known || !sameCoreSignature(sig, []corewasm.ValType{corewasm.I32, corewasm.I32}, []corewasm.ValType{corewasm.I32}) {
		t.Fatalf("async lower signature = %v, known %v, error %v; want (i32 i32) -> i32", sig, known, err)
	}
}
