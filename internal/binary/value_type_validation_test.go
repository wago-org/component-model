package binary

import "testing"

func TestValidateValueTypeRefs(t *testing.T) {
	index := uint32(0)
	c := &Component{
		Types:     []Type{{Descriptor: FuncDesc{}}},
		TypeSpace: []TypeSpaceEntry{{Kind: TypeSpaceDef, Def: 0}},
	}
	if _, err := validateValueTypeRefs(c, OptionDesc{Element: TypeRef{TypeIndex: &index}}); err == nil {
		t.Fatal("accepted function type as a value type")
	}
	index = 1
	if _, err := validateValueTypeRefs(c, ListDesc{Element: TypeRef{TypeIndex: &index}}); err == nil {
		t.Fatal("accepted out-of-bounds value type")
	}
	if _, err := validateValueTypeRefs(c, TupleDesc{Elements: []TypeRef{{Primitive: "u32"}}}); err != nil {
		t.Fatalf("primitive tuple: %v", err)
	}
}
