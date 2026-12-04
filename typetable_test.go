package component_test

import (
	"testing"

	component "github.com/wago-org/component-model"
)

func TestTypeTableFixedList(t *testing.T) {
	table := component.NewTypeTable()
	ref := table.FixedList(component.Prim("u16"), 3)
	desc, ok := table.Resolver()(*ref.TypeIndex).(component.FixedLengthListDesc)
	if !ok || desc.Element != component.Prim("u16") || desc.Length != 3 {
		t.Fatalf("fixed list = %#v, want fixed-length-list<u16, 3>", desc)
	}
}

func TestPrimitive(t *testing.T) {
	if got := component.Primitive("u32"); got.Prim != "u32" {
		t.Fatalf("primitive = %#v, want u32", got)
	}
}
