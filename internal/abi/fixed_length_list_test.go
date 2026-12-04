package abi

import (
	"reflect"
	"testing"

	"github.com/wago-org/component-model/internal/binary"
)

func TestFixedLengthListCanonicalABI(t *testing.T) {
	desc := binary.FixedLengthListDesc{
		Element: binary.TypeRef{Primitive: "u16"},
		Length:  3,
	}
	value := []Value{uint32(11), uint32(22), uint32(33)}

	if got, err := Size(desc, nil); err != nil || got != 6 {
		t.Fatalf("Size = %d, %v; want 6, nil", got, err)
	}
	if got, err := Alignment(desc, nil); err != nil || got != 2 {
		t.Fatalf("Alignment = %d, %v; want 2, nil", got, err)
	}
	if got, err := Flatten(desc, nil); err != nil || !reflect.DeepEqual(got, []string{"i32", "i32", "i32"}) {
		t.Fatalf("Flatten = %v, %v", got, err)
	}

	flat, err := LowerFlat(value, desc, nil, Realloc{}, nil)
	if err != nil {
		t.Fatalf("LowerFlat: %v", err)
	}
	if len(flat) != 3 || flat[0].AsI32() != 11 || flat[1].AsI32() != 22 || flat[2].AsI32() != 33 {
		t.Fatalf("LowerFlat = %v", flat)
	}
	lifted, err := LiftFlat(flat, desc, nil, nil)
	if err != nil {
		t.Fatalf("LiftFlat: %v", err)
	}
	if !reflect.DeepEqual(lifted, value) {
		t.Fatalf("LiftFlat = %#v, want %#v", lifted, value)
	}

	memory := make([]byte, 16)
	if err := Store(memory, 2, desc, value, nil, Realloc{}); err != nil {
		t.Fatalf("Store: %v", err)
	}
	if got := memory[2:8]; !reflect.DeepEqual(got, []byte{11, 0, 22, 0, 33, 0}) {
		t.Fatalf("stored bytes = %v", got)
	}
	loaded, err := Load(memory, 2, desc, nil)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(loaded, value) {
		t.Fatalf("Load = %#v, want %#v", loaded, value)
	}
}

func TestFixedLengthListRejectsWrongLength(t *testing.T) {
	desc := binary.FixedLengthListDesc{
		Element: binary.TypeRef{Primitive: "u8"},
		Length:  2,
	}
	if err := Store(make([]byte, 2), 0, desc, []Value{uint32(1)}, nil, Realloc{}); err == nil {
		t.Fatal("Store accepted a value with the wrong length")
	}
	if _, err := LowerFlat([]Value{uint32(1)}, desc, nil, Realloc{}, nil); err == nil {
		t.Fatal("LowerFlat accepted a value with the wrong length")
	}
}
