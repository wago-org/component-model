package abi

import (
	"fmt"

	"github.com/wago-org/component-model/internal/binary"
)

const (
	MaxFlatParams      = 16
	MaxFlatResults     = 1
	MaxFlatAsyncParams = 4
)

// Flatten converts a type into a sequence of core WebAssembly value types.
// This mirrors the canonical ABI flatten_type() function.
// Returns a slice of core type names: "i32", "i64", "f32", "f64".
func Flatten(t binary.TypeDesc, resolve Resolver) ([]string, error) {
	switch desc := t.(type) {
	// Primitives map directly
	case binary.PrimitiveDesc:
		return flattenPrimitive(desc.Prim)

	// Composite types
	case binary.ListDesc:
		return flattenList(desc, resolve)
	case binary.FixedLengthListDesc:
		return flattenFixedLengthList(desc, resolve)
	case binary.MapDesc:
		if err := validateMap(desc, resolve); err != nil {
			return nil, err
		}
		return flatKindsStringPtrs, nil
	case binary.RecordDesc:
		return flattenRecord(desc, resolve)
	case binary.VariantDesc:
		return flattenVariant(desc, resolve)
	case binary.TupleDesc:
		return flattenTuple(desc, resolve)
	case binary.FlagsDesc:
		return flattenFlags(desc)
	case binary.EnumDesc:
		return flattenEnum(desc)

	// Special types
	case binary.OptionDesc:
		return flattenOption(desc, resolve)
	case binary.ResultDesc:
		return flattenResult(desc, resolve)

	// Handles. Async ABI stream/future values are opaque i32 handles too --
	// like own/borrow, only the handle transfers here; the element type they
	// carry (StreamDesc.Element/FutureDesc.Element) is not flattened (Phase 0
	// has no stream/future runtime to move elements through). error-context
	// is a PrimitiveDesc (see binary.isPrimValtype), so it flows through the
	// PrimitiveDesc case above via flattenPrimitive, not this one.
	case binary.OwnDesc, binary.BorrowDesc, binary.StreamDesc, binary.FutureDesc:
		return []string{"i32"}, nil

	// Unsupported
	case binary.FuncDesc, binary.InstanceDesc, binary.ComponentDesc, binary.ResourceDesc:
		return nil, fmt.Errorf("cannot flatten unsupported type: %T", t)

	default:
		return nil, fmt.Errorf("unknown type descriptor: %T", t)
	}
}

// FlattenFunc flattens a function type's parameters and results,
// applying the MAX_FLAT_PARAMS and MAX_FLAT_RESULTS limits.
// Context must be either "lift" or "lower" and controls spill-to-memory behavior.
// This mirrors the canonical ABI flatten_functype() function.
func FlattenFunc(f binary.FuncDesc, resolve Resolver, context string) (params []string, results []string, err error) {
	// Flatten parameters
	for _, p := range f.Params {
		pt, err := resolveType(&p.Type, resolve)
		if err != nil {
			return nil, nil, err
		}
		pFlat, err := Flatten(pt, resolve)
		if err != nil {
			return nil, nil, err
		}
		params = append(params, pFlat...)
	}

	// Flatten results
	if f.Results.Unnamed != nil {
		rt, err := resolveType(f.Results.Unnamed, resolve)
		if err != nil {
			return nil, nil, err
		}
		rFlat, err := Flatten(rt, resolve)
		if err != nil {
			return nil, nil, err
		}
		results = append(results, rFlat...)
	} else {
		for _, r := range f.Results.Named {
			rt, err := resolveType(&r.Type, resolve)
			if err != nil {
				return nil, nil, err
			}
			rFlat, err := Flatten(rt, resolve)
			if err != nil {
				return nil, nil, err
			}
			results = append(results, rFlat...)
		}
	}

	// Apply spill-to-memory rules (non-async)
	if len(params) > MaxFlatParams {
		params = []string{"i32"} // spill to memory via pointer
	}
	if len(results) > MaxFlatResults {
		if context == "lift" {
			results = []string{"i32"} // return pointer to result
		} else if context == "lower" {
			params = append(params, "i32") // output pointer passed in params
			results = []string{}
		} else {
			return nil, nil, fmt.Errorf("invalid context: %s (must be 'lift' or 'lower')", context)
		}
	}

	return params, results, nil
}

// ------- Primitive Flattening -------

// Shared, read-only flat-type-name slices returned by flattenPrimitive and
// flattenList. Every element of the flat ABI is content-only ("i32"/"i64"/
// "f32"/"f64" string constants describing a *type*, never call-specific
// data), so every call site with a given primitive/list shape can safely
// share one underlying array instead of allocating a fresh literal each
// time -- this is the single hottest allocation on the component call path
// (flattenPrimitive is called on every LowerFlat/LiftFlat/Flatten for a
// scalar param or result). Each slice's len == cap, so any accidental
// append by a caller reallocates rather than mutating the shared array; no
// caller indexes into a Flatten result and assigns through it (verified:
// every consumer only appends into a *different* accumulator slice or reads
// by index).
var (
	flatKindsI32        = []string{"i32"}
	flatKindsI64        = []string{"i64"}
	flatKindsF32        = []string{"f32"}
	flatKindsF64        = []string{"f64"}
	flatKindsStringPtrs = []string{"i32", "i32"}
)

func flattenPrimitive(prim string) ([]string, error) {
	switch prim {
	case "bool":
		return flatKindsI32, nil
	case "u8", "u16", "u32", "s8", "s16", "s32":
		return flatKindsI32, nil
	case "s64", "u64":
		return flatKindsI64, nil
	case "f32":
		return flatKindsF32, nil
	case "f64":
		return flatKindsF64, nil
	case "char":
		return flatKindsI32, nil
	case "string":
		// String = pointer + length (both as i32 pointers)
		return flatKindsStringPtrs, nil
	case "error-context":
		// error-context is an opaque i32 handle, exactly like own/borrow --
		// see lowerPrimitiveCore/LiftScalarPrimitive's "error-context" cases.
		return flatKindsI32, nil
	default:
		return nil, fmt.Errorf("unknown primitive type: %s", prim)
	}
}

// ------- Composite Flattening -------

func flattenList(_ binary.ListDesc, _ Resolver) ([]string, error) {
	// Dynamic list: pointer + length (as i32 + i32)
	// Note: we don't use elemFlat for dynamic lists; fixed-length lists would use it.
	return flatKindsStringPtrs, nil
}

func flattenFixedLengthList(desc binary.FixedLengthListDesc, resolve Resolver) ([]string, error) {
	elem, err := resolveType(&desc.Element, resolve)
	if err != nil {
		return nil, err
	}
	elemFlat, err := Flatten(elem, resolve)
	if err != nil {
		return nil, err
	}
	if desc.Length == 0 || len(elemFlat) == 0 {
		return nil, nil
	}
	// Every consumer spills once a type exceeds MaxFlatParams. Cap the
	// materialized shape one slot beyond that threshold so a malicious length
	// cannot force an allocation proportional to an untrusted u32.
	width := uint64(len(elemFlat)) * uint64(desc.Length)
	if width > MaxFlatParams {
		width = MaxFlatParams + 1
	}
	flat := make([]string, 0, int(width))
	for range desc.Length {
		remaining := int(width) - len(flat)
		if remaining <= 0 {
			break
		}
		if remaining < len(elemFlat) {
			flat = append(flat, elemFlat[:remaining]...)
			break
		}
		flat = append(flat, elemFlat...)
	}
	return flat, nil
}

func flattenRecord(desc binary.RecordDesc, resolve Resolver) ([]string, error) {
	var flat []string
	for _, f := range desc.Fields {
		ft, err := resolveType(&f.Type, resolve)
		if err != nil {
			return nil, err
		}
		fFlat, err := Flatten(ft, resolve)
		if err != nil {
			return nil, err
		}
		flat = append(flat, fFlat...)
	}
	return flat, nil
}

func flattenVariant(desc binary.VariantDesc, resolve Resolver) ([]string, error) {
	flat, err := flattenPrimitive(DiscriminantType(len(desc.Cases)))
	if err != nil {
		return nil, err
	}
	for _, c := range desc.Cases {
		if c.Type == nil {
			continue
		}
		ct, err := resolveType(c.Type, resolve)
		if err != nil {
			return nil, err
		}
		arm, err := Flatten(ct, resolve)
		if err != nil {
			return nil, err
		}
		flat = joinFlatArm(flat, arm)
	}
	return flat, nil
}

func flattenTuple(desc binary.TupleDesc, resolve Resolver) ([]string, error) {
	var flat []string
	for _, elem := range desc.Elements {
		et, err := resolveType(&elem, resolve)
		if err != nil {
			return nil, err
		}
		eFlat, err := Flatten(et, resolve)
		if err != nil {
			return nil, err
		}
		flat = append(flat, eFlat...)
	}
	return flat, nil
}

func flattenFlags(desc binary.FlagsDesc) ([]string, error) {
	return flattenFlagsNumLabels(len(desc.Names))
}

func flattenFlagsNumLabels(numLabels int) ([]string, error) {
	if numLabels <= 0 || numLabels > 32 {
		return nil, fmt.Errorf("invalid flags: %d labels", numLabels)
	}
	// Flags always flatten to a single i32
	return []string{"i32"}, nil
}

// flattenEnum flattens an enum to always exactly one core "i32" value,
// regardless of how many cases it has (an enum discriminant is a single
// value, unlike flags' multi-word bitset -- see sizeEnumNumCases' doc for
// why this must not reuse flattenFlagsNumLabels's 32-label cap).
func flattenEnum(desc binary.EnumDesc) ([]string, error) {
	if len(desc.Cases) <= 0 {
		return nil, fmt.Errorf("invalid enum: %d cases", len(desc.Cases))
	}
	return []string{"i32"}, nil
}

func flattenOption(desc binary.OptionDesc, resolve Resolver) ([]string, error) {
	// Option is a variant: discriminant (u8) + element type
	elemT, err := resolveType(&desc.Element, resolve)
	if err != nil {
		return nil, err
	}
	elemFlat, err := Flatten(elemT, resolve)
	if err != nil {
		return nil, err
	}
	return append(flatKindsI32, elemFlat...), nil
}

func flattenResult(desc binary.ResultDesc, resolve Resolver) ([]string, error) {
	flat := flatKindsI32
	for _, ref := range [2]*binary.TypeRef{desc.Ok, desc.Err} {
		if ref == nil {
			continue
		}
		t, err := resolveType(ref, resolve)
		if err != nil {
			return nil, err
		}
		arm, err := Flatten(t, resolve)
		if err != nil {
			return nil, err
		}
		flat = joinFlatArm(flat, arm)
	}
	return flat, nil
}

// joinFlatArm merges a payload into the output after its discriminant.
// A discriminant-only output has no overlapping lanes, so its first append
// copies into owned storage before any lanes can be updated.
func joinFlatArm(flat, arm []string) []string {
	overlap := min(len(flat)-1, len(arm))
	for i := range overlap {
		flat[i+1] = joinCoreType(flat[i+1], arm[i])
	}
	return append(flat, arm[overlap:]...)
}

// joinCoreType preserves identical types, joins mixed 32-bit types as i32,
// and joins every other mixed pair as i64.
func joinCoreType(a, b string) string {
	if a == b {
		return a
	}
	if (a == "i32" || a == "f32") && (b == "i32" || b == "f32") {
		return "i32"
	}
	return "i64"
}
