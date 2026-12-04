package binary

import (
	"fmt"

	corewasm "github.com/wago-org/wago/src/core/compiler/wasm"
)

func componentTypeReferencesResource(c *Component, index, limit uint32) bool {
	return componentTypeReferencesResourceSeen(c, index, limit, make(map[uint32]struct{}))
}

func componentTypeReferencesResourceSeen(c *Component, index, limit uint32, seen map[uint32]struct{}) bool {
	if index >= limit {
		return false
	}
	if _, found := seen[index]; found {
		return false
	}
	seen[index] = struct{}{}
	if uint64(index) < uint64(len(c.TypeSpace)) {
		entry := c.TypeSpace[index]
		if entry.Kind == TypeSpaceImport && uint64(entry.Import) < uint64(len(c.Imports)) {
			im := c.Imports[entry.Import]
			if !im.TypeEqBound {
				return true
			}
			return componentTypeReferencesResourceSeen(c, im.TypeEqIndex, limit, seen)
		}
	}
	typ, err := c.ResolveType(index)
	if err != nil {
		return false
	}
	resolveRef := func(ref TypeRef) bool {
		if ref.Definition != nil {
			return typeDescReferencesResource(c, *ref.Definition, limit, seen)
		}
		return ref.TypeIndex != nil && componentTypeReferencesResourceSeen(c, *ref.TypeIndex, limit, seen)
	}
	return typeDescReferencesResourceWithRef(typ, resolveRef)
}

func typeDescReferencesResource(c *Component, typ TypeDesc, limit uint32, seen map[uint32]struct{}) bool {
	resolveRef := func(ref TypeRef) bool {
		if ref.Definition != nil {
			return typeDescReferencesResource(c, *ref.Definition, limit, seen)
		}
		return ref.TypeIndex != nil && componentTypeReferencesResourceSeen(c, *ref.TypeIndex, limit, seen)
	}
	return typeDescReferencesResourceWithRef(typ, resolveRef)
}

func typeDescReferencesResourceWithRef(typ TypeDesc, ref func(TypeRef) bool) bool {
	switch typ := typ.(type) {
	case ResourceDesc, OwnDesc, BorrowDesc:
		return true
	case RecordDesc:
		for _, field := range typ.Fields {
			if ref(field.Type) {
				return true
			}
		}
	case TupleDesc:
		for _, element := range typ.Elements {
			if ref(element) {
				return true
			}
		}
	case VariantDesc:
		for _, item := range typ.Cases {
			if item.Type != nil && ref(*item.Type) {
				return true
			}
		}
	case ListDesc:
		return ref(typ.Element)
	case FixedLengthListDesc:
		return ref(typ.Element)
	case MapDesc:
		return ref(typ.Key) || ref(typ.Value)
	case OptionDesc:
		return ref(typ.Element)
	case ResultDesc:
		return typ.Ok != nil && ref(*typ.Ok) || typ.Err != nil && ref(*typ.Err)
	case FutureDesc:
		return typ.Element != nil && ref(*typ.Element)
	case StreamDesc:
		return typ.Element != nil && ref(*typ.Element)
	case FuncDesc:
		for _, param := range typ.Params {
			if ref(param.Type) {
				return true
			}
		}
		if typ.Results.Unnamed != nil && ref(*typ.Results.Unnamed) {
			return true
		}
		for _, result := range typ.Results.Named {
			if ref(result.Type) {
				return true
			}
		}
	case ComponentDesc:
		return typ.resourceDepth != 0
	case InstanceDesc:
		return typ.resourceDepth != 0
	}
	return false
}

func validateResourceType(c *Component, declaration TypeDesc, borrowFree *map[uint32]struct{}) error {
	var target uint32
	switch typ := declaration.(type) {
	case OwnDesc:
		target = typ.ResourceType
	case BorrowDesc:
		target = typ.ResourceType
	case ResourceDesc:
		if typ.Dtor != nil && uint64(*typ.Dtor) >= uint64(len(c.CoreFuncSpace)) {
			return fmt.Errorf("resource destructor function index %d is out of bounds", *typ.Dtor)
		}
		if typ.Dtor != nil {
			signature, known, err := coreFunctionSignature(c, *typ.Dtor, 0)
			if err != nil {
				return err
			}
			if known && !sameCoreSignature(signature, []corewasm.ValType{corewasm.I32}, nil) {
				return fmt.Errorf("resource destructor has the wrong signature")
			}
		}
		return nil
	case FuncDesc:
		if c.resultsContainBorrow(typ.Results, borrowFree) {
			return fmt.Errorf("function result cannot contain a borrow type")
		}
		return nil
	default:
		return nil
	}
	if uint64(target) >= uint64(len(c.TypeSpace)) {
		return fmt.Errorf("resource type index %d is out of bounds", target)
	}
	resolved, err := c.ResolveType(target)
	if _, resource := resolved.(ResourceDesc); err == nil && !resource {
		return fmt.Errorf("type index %d is not a resource type", target)
	}
	return nil
}

// The decoder discards the entire component if this returns true. Every type
// visited during a successful scan can therefore be skipped in later results.
func (c *Component) resultsContainBorrow(results FuncResults, borrowFree *map[uint32]struct{}) bool {
	var local [8]TypeRef
	pending := local[:0]
	if results.Unnamed != nil {
		pending = append(pending, *results.Unnamed)
	}
	for _, field := range results.Named {
		pending = append(pending, field.Type)
	}

	for len(pending) != 0 {
		last := len(pending) - 1
		ref := pending[last]
		pending = pending[:last]
		if ref.TypeIndex == nil || uint64(*ref.TypeIndex) >= uint64(len(c.TypeSpace)) {
			continue
		}
		index := *ref.TypeIndex
		if _, visited := (*borrowFree)[index]; visited {
			continue
		}
		td, err := c.ResolveType(index)
		if err != nil {
			continue
		}
		switch td.(type) {
		case BorrowDesc:
			return true
		case PrimitiveDesc, ResourceDesc, OwnDesc, FlagsDesc, EnumDesc, FuncDesc, ComponentDesc, InstanceDesc:
			continue
		}
		if *borrowFree == nil {
			*borrowFree = make(map[uint32]struct{})
		}
		(*borrowFree)[index] = struct{}{}
		switch td := td.(type) {
		case RecordDesc:
			for _, field := range td.Fields {
				pending = append(pending, field.Type)
			}
		case TupleDesc:
			pending = append(pending, td.Elements...)
		case VariantDesc:
			for _, item := range td.Cases {
				if item.Type != nil {
					pending = append(pending, *item.Type)
				}
			}
		case ListDesc:
			pending = append(pending, td.Element)
		case FixedLengthListDesc:
			pending = append(pending, td.Element)
		case MapDesc:
			pending = append(pending, td.Key, td.Value)
		case OptionDesc:
			pending = append(pending, td.Element)
		case ResultDesc:
			if td.Ok != nil {
				pending = append(pending, *td.Ok)
			}
			if td.Err != nil {
				pending = append(pending, *td.Err)
			}
		case FutureDesc:
			if td.Element != nil {
				pending = append(pending, *td.Element)
			}
		case StreamDesc:
			if td.Element != nil {
				pending = append(pending, *td.Element)
			}
		}
	}
	return false
}
