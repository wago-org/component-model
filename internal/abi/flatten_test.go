package abi

import (
	"testing"

	"github.com/wago-org/component-model/internal/binary"
)

// The pairwise fold must match the flat kind for an entire set of arms,
// regardless of the order in which the arms are visited.
func TestJoinCoreTypes(t *testing.T) {
	kinds := [4]string{"i32", "i64", "f32", "f64"}
	for _, a := range kinds {
		for _, b := range kinds {
			for _, c := range kinds {
				want := "i64"
				switch {
				case a == b && b == c:
					want = a
				case a != "i64" && a != "f64" && b != "i64" && b != "f64" && c != "i64" && c != "f64":
					want = "i32"
				}
				if got := joinCoreType(joinCoreType(a, b), c); got != want {
					t.Errorf("join of %s, %s, %s = %s, want %s", a, b, c, got, want)
				}
			}
		}
	}
}

// TestFlattenVariantJoinMixedFloat is a regression test for a variant whose
// cases at flat position 0 are u32, f32, and f64. The old (buggy) join logic
// returned i32 whenever i32 and f32 both appeared, even in the presence of a
// wider type like f64. The correct join over {i32, f32, f64} is i64.
func TestFlattenVariantJoinMixedFloat(t *testing.T) {
	variant := binary.VariantDesc{
		Cases: []binary.VariantCase{
			{Name: "a", Type: &binary.TypeRef{Primitive: "u32"}},
			{Name: "b", Type: &binary.TypeRef{Primitive: "f32"}},
			{Name: "c", Type: &binary.TypeRef{Primitive: "f64"}},
		},
	}

	flat, err := Flatten(variant, noResolver)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// discriminant (u8 -> i32) + joined position 0 (u32/f32/f64 -> i64)
	expected := []string{"i32", "i64"}
	if len(flat) != len(expected) {
		t.Fatalf("got len %d (%v), want %d (%v)", len(flat), flat, len(expected), expected)
	}
	for i, v := range flat {
		if v != expected[i] {
			t.Errorf("at index %d: got %s, want %s", i, v, expected[i])
		}
	}
}

// TestFlattenVariantJoinI32F32 is the companion case: cases u32/f32 only
// (no wider type present) must join to i32.
func TestFlattenVariantJoinI32F32(t *testing.T) {
	variant := binary.VariantDesc{
		Cases: []binary.VariantCase{
			{Name: "a", Type: &binary.TypeRef{Primitive: "u32"}},
			{Name: "b", Type: &binary.TypeRef{Primitive: "f32"}},
		},
	}

	flat, err := Flatten(variant, noResolver)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := []string{"i32", "i32"}
	if len(flat) != len(expected) {
		t.Fatalf("got len %d (%v), want %d (%v)", len(flat), flat, len(expected), expected)
	}
	for i, v := range flat {
		if v != expected[i] {
			t.Errorf("at index %d: got %s, want %s", i, v, expected[i])
		}
	}
}

// TestFlattenVariantJoinViaResolver exercises the same mixed-float join but
// through the Resolver path (variant cases referencing type indices), using
// mapResolver to ensure the resolver plumbing and joinCoreTypes agree.
func TestFlattenVariantJoinViaResolver(t *testing.T) {
	idxU32, idxF32, idxF64 := uint32(0), uint32(1), uint32(2)
	resolve := mapResolver(map[uint32]binary.TypeDesc{
		idxU32: binary.PrimitiveDesc{Prim: "u32"},
		idxF32: binary.PrimitiveDesc{Prim: "f32"},
		idxF64: binary.PrimitiveDesc{Prim: "f64"},
	})

	variant := binary.VariantDesc{
		Cases: []binary.VariantCase{
			{Name: "a", Type: &binary.TypeRef{TypeIndex: &idxU32}},
			{Name: "b", Type: &binary.TypeRef{TypeIndex: &idxF32}},
			{Name: "c", Type: &binary.TypeRef{TypeIndex: &idxF64}},
		},
	}

	flat, err := Flatten(variant, resolve)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := []string{"i32", "i64"}
	if len(flat) != len(expected) {
		t.Fatalf("got len %d (%v), want %d (%v)", len(flat), flat, len(expected), expected)
	}
	for i, v := range flat {
		if v != expected[i] {
			t.Errorf("at index %d: got %s, want %s", i, v, expected[i])
		}
	}
}
