package binary

import (
	_ "embed"
	"strings"
	"testing"
)

//go:embed testdata/instance-argument-function-types.wasm
var validInstanceArgumentFunctions []byte

//go:embed testdata/instance-argument-function-type-mismatch.wasm
var invalidInstanceArgumentFunctions []byte

func TestInstanceArgumentValidatesFunctionSignatures(t *testing.T) {
	if _, err := DecodeBytes(validInstanceArgumentFunctions); err != nil {
		t.Fatalf("matching instance argument rejected: %v", err)
	}
	_, err := DecodeBytes(invalidInstanceArgumentFunctions)
	if err == nil || !strings.Contains(err.Error(), `instance argument "provider" function "identity" has an incompatible type`) {
		t.Fatalf("instance argument with mismatched function signature returned %v", err)
	}
}

func TestComponentTypeMatcherMatchesInstanceLocalDefinition(t *testing.T) {
	index := uint32(0)
	expected := &Component{Types: []Type{
		{Descriptor: OptionDesc{Element: TypeRef{Primitive: "u16"}}},
	}}
	matcher := componentTypeMatcher{expected: expected, actual: &Component{}}
	indexed := TypeRef{TypeIndex: &index}
	var inline TypeDesc = OptionDesc{Element: TypeRef{Primitive: "u16"}}
	if !matcher.matchRef(indexed, TypeRef{Definition: &inline}) {
		t.Fatal("equal indexed and instance-local option types did not match")
	}
	inline = OptionDesc{Element: TypeRef{Primitive: "u32"}}
	if matcher.matchRef(indexed, TypeRef{Definition: &inline}) {
		t.Fatal("accepted an instance-local option with a different element type")
	}
}
