// Package abi implements the Canonical ABI for the WebAssembly Component Model.
// This package is responsible for computing memory layout, flattening types, and
// managing the lift/lower operations for type marshalling across component boundaries.
//
// The implementation follows the reference specification in:
// https://github.com/WebAssembly/component-model/blob/main/design/mvp/canonical-abi/definitions.py
package abi

import (
	"fmt"
	"math"

	"github.com/wago-org/component-model/internal/binary"
)

// Resolver is a function that resolves a type index to its descriptor.
// Used to follow TypeRef indices during layout computation.
type Resolver func(idx uint32) binary.TypeDesc

const maxLayoutTypeDepth = 64

func validateLayoutType(t binary.TypeDesc, resolve Resolver) error {
	return validateLayoutDesc(t, resolve, 0, make(map[uint32]bool))
}

func validateLayoutDesc(t binary.TypeDesc, resolve Resolver, depth int, visiting map[uint32]bool) error {
	if depth > maxLayoutTypeDepth {
		return fmt.Errorf("canonical ABI type nesting exceeds depth %d", maxLayoutTypeDepth)
	}
	validateRef := func(ref *binary.TypeRef) error {
		if ref == nil || ref.Primitive != "" {
			return nil
		}
		if ref.Definition != nil {
			return validateLayoutDesc(*ref.Definition, resolve, depth+1, visiting)
		}
		if ref.TypeIndex == nil {
			return fmt.Errorf("type reference has neither primitive nor index")
		}
		idx := *ref.TypeIndex
		if visiting[idx] {
			return fmt.Errorf("canonical ABI type cycle through type index %d", idx)
		}
		if resolve == nil {
			return fmt.Errorf("type index %d requires resolver", idx)
		}
		resolved := resolve(idx)
		if resolved == nil {
			return fmt.Errorf("type index %d resolved to nil", idx)
		}
		visiting[idx] = true
		err := validateLayoutDesc(resolved, resolve, depth+1, visiting)
		delete(visiting, idx)
		return err
	}

	switch desc := t.(type) {
	case binary.MapDesc:
		return validateMap(desc, resolve)
	case binary.FixedLengthListDesc:
		return validateRef(&desc.Element)
	case binary.RecordDesc:
		for i := range desc.Fields {
			if err := validateRef(&desc.Fields[i].Type); err != nil {
				return fmt.Errorf("record field %q: %w", desc.Fields[i].Name, err)
			}
		}
	case binary.VariantDesc:
		for i := range desc.Cases {
			if desc.Cases[i].Type != nil {
				if err := validateRef(desc.Cases[i].Type); err != nil {
					return fmt.Errorf("variant case %q: %w", desc.Cases[i].Name, err)
				}
			}
		}
	case binary.TupleDesc:
		for i := range desc.Elements {
			if err := validateRef(&desc.Elements[i]); err != nil {
				return fmt.Errorf("tuple element %d: %w", i, err)
			}
		}
	case binary.OptionDesc:
		return validateRef(&desc.Element)
	case binary.ResultDesc:
		if desc.Ok != nil {
			if err := validateRef(desc.Ok); err != nil {
				return fmt.Errorf("result ok: %w", err)
			}
		}
		if desc.Err != nil {
			return validateRef(desc.Err)
		}
	}
	return nil
}

// Align rounds offset up to the nearest multiple of alignment. If no aligned
// memory32 offset can represent the result, it returns MaxUint32; production
// layout and memory operations use checkedAlign so the condition is surfaced
// as an error instead of relying on this compatibility helper's sentinel.
func Align(offset, alignment uint32) uint32 {
	aligned, err := checkedAlign(offset, alignment)
	if err != nil {
		return math.MaxUint32
	}
	return aligned
}

func checkedAlign(offset, alignment uint32) (uint32, error) {
	if alignment == 0 {
		return offset, nil
	}
	sum := uint64(offset) + uint64(alignment) - 1
	if sum > math.MaxUint32 {
		return 0, fmt.Errorf("canonical ABI layout overflow aligning offset %d to %d", offset, alignment)
	}
	return uint32(sum/uint64(alignment)) * alignment, nil
}

func checkedAdd(a, b uint32) (uint32, error) {
	sum := uint64(a) + uint64(b)
	if sum > math.MaxUint32 {
		return 0, fmt.Errorf("canonical ABI layout overflow adding %d and %d", a, b)
	}
	return uint32(sum), nil
}

// Alignment computes the byte alignment requirement for a type.
// This mirrors the canonical ABI alignment() function.
func Alignment(t binary.TypeDesc, resolve Resolver) (uint32, error) {
	if err := validateLayoutType(t, resolve); err != nil {
		return 0, err
	}
	return alignmentUnchecked(t, resolve)
}

func alignmentUnchecked(t binary.TypeDesc, resolve Resolver) (uint32, error) {
	switch desc := t.(type) {
	// Primitives
	case binary.PrimitiveDesc:
		return alignmentPrimitive(desc.Prim)

	// Composite types
	case binary.ListDesc, binary.MapDesc:
		return alignmentList()
	case binary.FixedLengthListDesc:
		elem, err := resolveType(&desc.Element, resolve)
		if err != nil {
			return 0, err
		}
		return alignmentUnchecked(elem, resolve)
	case binary.RecordDesc:
		return alignmentRecord(desc, resolve)
	case binary.VariantDesc:
		return alignmentVariant(desc, resolve)
	case binary.TupleDesc:
		return alignmentTuple(desc, resolve)
	case binary.FlagsDesc:
		return alignmentFlags(desc)
	case binary.EnumDesc:
		return alignmentEnum(desc)

	// Special types
	case binary.OptionDesc:
		return alignmentOption(desc, resolve)
	case binary.ResultDesc:
		return alignmentResult(desc, resolve)

	// Handles. stream/future are opaque i32 handles, same as own/borrow (see
	// Flatten's comment); error-context is a PrimitiveDesc and goes through
	// alignmentPrimitive above.
	case binary.OwnDesc, binary.BorrowDesc, binary.StreamDesc, binary.FutureDesc:
		return 4, nil

	// Unsupported types
	case binary.FuncDesc, binary.InstanceDesc, binary.ComponentDesc, binary.ResourceDesc:
		return 0, fmt.Errorf("unsupported type for layout: %T", t)

	default:
		return 0, fmt.Errorf("unknown type descriptor: %T", t)
	}
}

// Size computes the number of bytes occupied by a value of the given type.
// This mirrors the canonical ABI elem_size() function.
func Size(t binary.TypeDesc, resolve Resolver) (uint32, error) {
	if err := validateLayoutType(t, resolve); err != nil {
		return 0, err
	}
	return sizeUnchecked(t, resolve)
}

func sizeUnchecked(t binary.TypeDesc, resolve Resolver) (uint32, error) {
	switch desc := t.(type) {
	// Primitives
	case binary.PrimitiveDesc:
		return sizePrimitive(desc.Prim)

	// Composite types
	case binary.ListDesc, binary.MapDesc:
		return sizeList()
	case binary.FixedLengthListDesc:
		elem, err := resolveType(&desc.Element, resolve)
		if err != nil {
			return 0, err
		}
		elemSize, err := sizeUnchecked(elem, resolve)
		if err != nil {
			return 0, err
		}
		size := uint64(elemSize) * uint64(desc.Length)
		if size > math.MaxUint32 {
			return 0, fmt.Errorf("fixed-length list size overflow: element size %d length %d", elemSize, desc.Length)
		}
		return uint32(size), nil
	case binary.RecordDesc:
		return sizeRecord(desc, resolve)
	case binary.VariantDesc:
		return sizeVariant(desc, resolve)
	case binary.TupleDesc:
		return sizeTuple(desc, resolve)
	case binary.FlagsDesc:
		return sizeFlags(desc)
	case binary.EnumDesc:
		return sizeEnum(desc)

	// Special types
	case binary.OptionDesc:
		return sizeOption(desc, resolve)
	case binary.ResultDesc:
		return sizeResult(desc, resolve)

	// Handles. Same treatment as Alignment above.
	case binary.OwnDesc, binary.BorrowDesc, binary.StreamDesc, binary.FutureDesc:
		return 4, nil

	// Unsupported types
	case binary.FuncDesc, binary.InstanceDesc, binary.ComponentDesc, binary.ResourceDesc:
		return 0, fmt.Errorf("unsupported type for layout: %T", t)

	default:
		return 0, fmt.Errorf("unknown type descriptor: %T", t)
	}
}

// DiscriminantType returns the core type used to encode a variant discriminant.
// This mirrors the canonical ABI discriminant_type() function.
func DiscriminantType(numCases int) string {
	if numCases <= 0 || uint64(numCases) > math.MaxUint32 {
		return "" // invalid
	}
	// Compute ceil(log2(numCases) / 8)
	logCases := math.Ceil(math.Log2(float64(numCases)) / 8)
	switch int(logCases) {
	case 0, 1:
		return "u8"
	case 2:
		return "u16"
	default:
		return "u32"
	}
}

// MaxCaseAlignment computes the maximum alignment of all case payloads in a variant.
func MaxCaseAlignment(cases []binary.VariantCase, resolve Resolver) (uint32, error) {
	maxAlign := uint32(1)
	for _, c := range cases {
		if c.Type != nil {
			t, err := resolveType(c.Type, resolve)
			if err != nil {
				return 0, err
			}
			align, err := alignmentUnchecked(t, resolve)
			if err != nil {
				return 0, err
			}
			if align > maxAlign {
				maxAlign = align
			}
		}
	}
	return maxAlign, nil
}

// ------- Primitive Type Sizes and Alignments -------

func alignmentPrimitive(prim string) (uint32, error) {
	switch prim {
	case "bool", "s8", "u8":
		return 1, nil
	case "s16", "u16":
		return 2, nil
	case "s32", "u32", "f32", "char":
		return 4, nil
	case "s64", "u64", "f64":
		return 8, nil
	case "string":
		// String is pointer + length; alignment depends on pointer size
		// For now assume 4-byte pointers (32-bit). Caller should pass resolver for config.
		return 4, nil
	case "error-context":
		// Opaque i32 handle -- same alignment as own/borrow.
		return 4, nil
	default:
		return 0, fmt.Errorf("unknown primitive type: %s", prim)
	}
}

func sizePrimitive(prim string) (uint32, error) {
	switch prim {
	case "bool", "s8", "u8":
		return 1, nil
	case "s16", "u16":
		return 2, nil
	case "s32", "u32", "f32", "char":
		return 4, nil
	case "s64", "u64", "f64":
		return 8, nil
	case "string":
		// String is pointer + length (two words)
		return 8, nil
	case "error-context":
		// Opaque i32 handle -- same size as own/borrow.
		return 4, nil
	default:
		return 0, fmt.Errorf("unknown primitive type: %s", prim)
	}
}

// ------- Composite Types -------

func alignmentList() (uint32, error) {
	// A dynamic list is represented as pointer + length; its alignment is the
	// pointer alignment (4 bytes), independent of the element type.
	// (spec: alignment(list) = alignment(u32) = 4.)
	return 4, nil
}

func alignmentRecord(desc binary.RecordDesc, resolve Resolver) (uint32, error) {
	maxAlign := uint32(1)
	for _, f := range desc.Fields {
		ft, err := resolveType(&f.Type, resolve)
		if err != nil {
			return 0, err
		}
		align, err := alignmentUnchecked(ft, resolve)
		if err != nil {
			return 0, err
		}
		if align > maxAlign {
			maxAlign = align
		}
	}
	return maxAlign, nil
}

func alignmentVariant(desc binary.VariantDesc, resolve Resolver) (uint32, error) {
	discType := DiscriminantType(len(desc.Cases))
	discAlign, err := alignmentPrimitive(discType)
	if err != nil {
		return 0, err
	}
	maxCaseAlign, err := MaxCaseAlignment(desc.Cases, resolve)
	if err != nil {
		return 0, err
	}
	if maxCaseAlign > discAlign {
		return maxCaseAlign, nil
	}
	return discAlign, nil
}

func alignmentTuple(desc binary.TupleDesc, resolve Resolver) (uint32, error) {
	maxAlign := uint32(1)
	for _, elem := range desc.Elements {
		et, err := resolveType(&elem, resolve)
		if err != nil {
			return 0, err
		}
		align, err := alignmentUnchecked(et, resolve)
		if err != nil {
			return 0, err
		}
		if align > maxAlign {
			maxAlign = align
		}
	}
	return maxAlign, nil
}

func alignmentFlags(desc binary.FlagsDesc) (uint32, error) {
	return alignmentFlagsNumLabels(len(desc.Names))
}

func alignmentFlagsNumLabels(numLabels int) (uint32, error) {
	if numLabels <= 0 || numLabels > 32 {
		return 0, fmt.Errorf("invalid flags: %d labels", numLabels)
	}
	switch {
	case numLabels <= 8:
		return 1, nil
	case numLabels <= 16:
		return 2, nil
	default:
		return 4, nil
	}
}

func alignmentEnum(desc binary.EnumDesc) (uint32, error) {
	discType := DiscriminantType(len(desc.Cases))
	if discType == "" {
		return 0, fmt.Errorf("invalid enum: %d cases", len(desc.Cases))
	}
	return alignmentPrimitive(discType)
}

func alignmentOption(desc binary.OptionDesc, resolve Resolver) (uint32, error) {
	// Option is a variant with "none" and "some" cases
	elemT, err := resolveType(&desc.Element, resolve)
	if err != nil {
		return 0, err
	}
	elemAlign, err := alignmentUnchecked(elemT, resolve)
	if err != nil {
		return 0, err
	}
	discAlign, _ := alignmentPrimitive("u8")
	if elemAlign > discAlign {
		return elemAlign, nil
	}
	return discAlign, nil
}

func alignmentResult(desc binary.ResultDesc, resolve Resolver) (uint32, error) {
	// Result is a variant with "ok" and "error" cases
	maxAlign := uint32(1)
	if desc.Ok != nil {
		okT, err := resolveType(desc.Ok, resolve)
		if err != nil {
			return 0, err
		}
		okAlign, err := alignmentUnchecked(okT, resolve)
		if err != nil {
			return 0, err
		}
		if okAlign > maxAlign {
			maxAlign = okAlign
		}
	}
	if desc.Err != nil {
		errT, err := resolveType(desc.Err, resolve)
		if err != nil {
			return 0, err
		}
		errAlign, err := alignmentUnchecked(errT, resolve)
		if err != nil {
			return 0, err
		}
		if errAlign > maxAlign {
			maxAlign = errAlign
		}
	}
	discAlign, _ := alignmentPrimitive("u8")
	if maxAlign > discAlign {
		return maxAlign, nil
	}
	return discAlign, nil
}

// ------- Size Functions -------

func sizeList() (uint32, error) {
	// A dynamic list is always represented as pointer + length = 8 bytes,
	// regardless of the element type/size.
	// (spec: size(list) = 8.)
	return 8, nil
}

func sizeRecord(desc binary.RecordDesc, resolve Resolver) (uint32, error) {
	offset := uint32(0)
	for _, f := range desc.Fields {
		ft, err := resolveType(&f.Type, resolve)
		if err != nil {
			return 0, err
		}
		align, err := alignmentUnchecked(ft, resolve)
		if err != nil {
			return 0, err
		}
		offset, err = checkedAlign(offset, align)
		if err != nil {
			return 0, err
		}
		size, err := sizeUnchecked(ft, resolve)
		if err != nil {
			return 0, err
		}
		offset, err = checkedAdd(offset, size)
		if err != nil {
			return 0, err
		}
	}
	// Align final size to record alignment
	recordAlign, err := alignmentRecord(desc, resolve)
	if err != nil {
		return 0, err
	}
	return checkedAlign(offset, recordAlign)
}

func sizeVariant(desc binary.VariantDesc, resolve Resolver) (uint32, error) {
	discType := DiscriminantType(len(desc.Cases))
	discSize, err := sizePrimitive(discType)
	if err != nil {
		return 0, err
	}

	offset := discSize
	maxCaseAlign, err := MaxCaseAlignment(desc.Cases, resolve)
	if err != nil {
		return 0, err
	}
	offset, err = checkedAlign(offset, maxCaseAlign)
	if err != nil {
		return 0, err
	}

	maxCaseSize := uint32(0)
	for _, c := range desc.Cases {
		if c.Type != nil {
			ct, err := resolveType(c.Type, resolve)
			if err != nil {
				return 0, err
			}
			cSize, err := sizeUnchecked(ct, resolve)
			if err != nil {
				return 0, err
			}
			if cSize > maxCaseSize {
				maxCaseSize = cSize
			}
		}
	}
	offset, err = checkedAdd(offset, maxCaseSize)
	if err != nil {
		return 0, err
	}

	// Align final size to variant alignment
	variantAlign, err := alignmentVariant(desc, resolve)
	if err != nil {
		return 0, err
	}
	return checkedAlign(offset, variantAlign)
}

func sizeTuple(desc binary.TupleDesc, resolve Resolver) (uint32, error) {
	offset := uint32(0)
	for _, elem := range desc.Elements {
		et, err := resolveType(&elem, resolve)
		if err != nil {
			return 0, err
		}
		align, err := alignmentUnchecked(et, resolve)
		if err != nil {
			return 0, err
		}
		offset, err = checkedAlign(offset, align)
		if err != nil {
			return 0, err
		}
		size, err := sizeUnchecked(et, resolve)
		if err != nil {
			return 0, err
		}
		offset, err = checkedAdd(offset, size)
		if err != nil {
			return 0, err
		}
	}
	// Align final size to tuple alignment
	tupleAlign, err := alignmentTuple(desc, resolve)
	if err != nil {
		return 0, err
	}
	return checkedAlign(offset, tupleAlign)
}

func sizeFlags(desc binary.FlagsDesc) (uint32, error) {
	return sizeFlagsNumLabels(len(desc.Names))
}

func sizeFlagsNumLabels(numLabels int) (uint32, error) {
	if numLabels <= 0 || numLabels > 32 {
		return 0, fmt.Errorf("invalid flags: %d labels", numLabels)
	}
	switch {
	case numLabels <= 8:
		return 1, nil
	case numLabels <= 16:
		return 2, nil
	default:
		return 4, nil
	}
}

func sizeEnum(desc binary.EnumDesc) (uint32, error) {
	return sizeEnumNumCases(len(desc.Cases))
}

// sizeEnumNumCases returns the byte width of an enum discriminant for
// numCases cases -- mirroring DiscriminantType's u8/u16/u32 sizing (used
// for a variant's discriminant), NOT sizeFlagsNumLabels/
// alignmentFlagsNumLabels's 32-label cap. That cap is a `flags`-specific
// constraint (flags pack N boolean labels into ceil(N/32) i32 core words,
// and this package only supports the single-word case); an enum's core
// representation is always exactly one discriminant value no matter how
// many cases it has (bounded only by u32, per DiscriminantType), so
// reusing the flags helper here was wrong -- it rejected any enum with
// more than 32 cases, including real WASI 0.2 types like
// wasi:filesystem/types' 37-case `error-code`. Shared by sizeEnum here and
// memory.go's loadEnum/storeEnum, which used to call sizeFlagsNumLabels
// directly for the same reason.
func sizeEnumNumCases(numCases int) (uint32, error) {
	discType := DiscriminantType(numCases)
	if discType == "" {
		return 0, fmt.Errorf("invalid enum: %d cases", numCases)
	}
	return sizePrimitive(discType)
}

func sizeOption(desc binary.OptionDesc, resolve Resolver) (uint32, error) {
	// Option is a variant with "none" and "some" cases
	elemT, err := resolveType(&desc.Element, resolve)
	if err != nil {
		return 0, err
	}
	elemSize, err := sizeUnchecked(elemT, resolve)
	if err != nil {
		return 0, err
	}
	elemAlign, err := alignmentUnchecked(elemT, resolve)
	if err != nil {
		return 0, err
	}
	discAlign, _ := alignmentPrimitive("u8")

	// Size = discriminant + padding + max(element)
	offset := uint32(1)
	offset, err = checkedAlign(offset, elemAlign)
	if err != nil {
		return 0, err
	}
	offset, err = checkedAdd(offset, elemSize)
	if err != nil {
		return 0, err
	}

	// Align to variant alignment
	maxAlign := max(discAlign, elemAlign)
	return checkedAlign(offset, maxAlign)
}

func sizeResult(desc binary.ResultDesc, resolve Resolver) (uint32, error) {
	// Result is a variant with "ok" and "error" cases
	offset := uint32(1) // discriminant byte
	maxPayloadSize := uint32(0)
	maxPayloadAlign := uint32(1)

	if desc.Ok != nil {
		okT, err := resolveType(desc.Ok, resolve)
		if err != nil {
			return 0, err
		}
		okSize, err := sizeUnchecked(okT, resolve)
		if err != nil {
			return 0, err
		}
		okAlign, err := alignmentUnchecked(okT, resolve)
		if err != nil {
			return 0, err
		}
		if okSize > maxPayloadSize {
			maxPayloadSize = okSize
		}
		if okAlign > maxPayloadAlign {
			maxPayloadAlign = okAlign
		}
	}
	if desc.Err != nil {
		errT, err := resolveType(desc.Err, resolve)
		if err != nil {
			return 0, err
		}
		errSize, err := sizeUnchecked(errT, resolve)
		if err != nil {
			return 0, err
		}
		errAlign, err := alignmentUnchecked(errT, resolve)
		if err != nil {
			return 0, err
		}
		if errSize > maxPayloadSize {
			maxPayloadSize = errSize
		}
		if errAlign > maxPayloadAlign {
			maxPayloadAlign = errAlign
		}
	}

	offset, err := checkedAlign(offset, maxPayloadAlign)
	if err != nil {
		return 0, err
	}
	offset, err = checkedAdd(offset, maxPayloadSize)
	if err != nil {
		return 0, err
	}

	// Align to result alignment
	discAlign, _ := alignmentPrimitive("u8")
	maxAlign := max(discAlign, maxPayloadAlign)
	return checkedAlign(offset, maxAlign)
}

// ------- Helper: resolveType -------

func resolveType(ref *binary.TypeRef, resolve Resolver) (binary.TypeDesc, error) {
	if ref == nil {
		return nil, fmt.Errorf("nil type reference")
	}
	if ref.Primitive != "" {
		return binary.PrimitiveDesc{Prim: ref.Primitive}, nil
	}
	if ref.Definition != nil {
		return *ref.Definition, nil
	}
	if ref.TypeIndex != nil {
		if resolve == nil {
			return nil, fmt.Errorf("type index %d requires resolver", *ref.TypeIndex)
		}
		return resolve(*ref.TypeIndex), nil
	}
	return nil, fmt.Errorf("type reference has neither primitive nor index")
}
