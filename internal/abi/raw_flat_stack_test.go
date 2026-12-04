package abi

import (
	"strings"
	"testing"

	"github.com/wago-org/component-model/internal/binary"
)

func TestLiftFlatStackPreservesJoinedTypesAndBounds(t *testing.T) {
	desc := binary.VariantDesc{Cases: []binary.VariantCase{
		{Name: "wide", Type: &binary.TypeRef{Primitive: "u64"}},
		{Name: "narrow", Type: &binary.TypeRef{Primitive: "u32"}},
	}}
	kinds, err := Flatten(desc, nil)
	if err != nil {
		t.Fatal(err)
	}
	words := []uint64{1, 0x1_0000_0017}
	got, err := UTF8.LiftFlatStack(words, kinds, desc, nil, nil)
	if err != nil || got != (VariantValue{Disc: 1, Payload: uint32(23)}) {
		t.Fatalf("lift joined narrow arm = %v, %v", got, err)
	}
	words[0] = 0
	got, err = UTF8.LiftFlatStack(words, kinds, desc, nil, nil)
	if err != nil || got != (VariantValue{Disc: 0, Payload: words[1]}) {
		t.Fatalf("lift joined wide arm = %v, %v", got, err)
	}
	if _, err = UTF8.LiftFlatStack(words[:1], kinds, desc, nil, nil); err == nil {
		t.Fatal("lift accepted a shorter stack than the declared flat shape")
	}
	words[0] = 2
	if _, err = UTF8.LiftFlatStack(words, kinds, desc, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "case index 2 out of range") {
		t.Fatalf("invalid variant discriminant = %v", err)
	}
}
