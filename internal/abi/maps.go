package abi

import (
	"fmt"

	"github.com/wago-org/component-model/internal/binary"
)

func validateMap(m binary.MapDesc, resolve Resolver) error {
	return validateMapItem(m, resolve, 0)
}

func validateMapItem(t binary.TypeDesc, resolve Resolver, depth int) error {
	if depth > maxLayoutTypeDepth {
		return fmt.Errorf("canonical ABI map type nesting exceeds depth %d", maxLayoutTypeDepth)
	}
	check := func(ref *binary.TypeRef) error {
		if ref == nil {
			return nil
		}
		item, err := resolveType(ref, resolve)
		if err != nil {
			return err
		}
		return validateMapItem(item, resolve, depth+1)
	}
	switch d := t.(type) {
	case binary.PrimitiveDesc:
		if d.Prim == "error-context" {
			return fmt.Errorf("canonical ABI map entries cannot contain %s", d.Prim)
		}
	case binary.FlagsDesc, binary.EnumDesc:
	case binary.ListDesc:
		return check(&d.Element)
	case binary.FixedLengthListDesc:
		return check(&d.Element)
	case binary.OptionDesc:
		return check(&d.Element)
	case binary.MapDesc:
		if err := check(&d.Key); err != nil {
			return err
		}
		return check(&d.Value)
	case binary.ResultDesc:
		if err := check(d.Ok); err != nil {
			return err
		}
		return check(d.Err)
	case binary.TupleDesc:
		for i := range d.Elements {
			if err := check(&d.Elements[i]); err != nil {
				return err
			}
		}
	case binary.RecordDesc:
		for i := range d.Fields {
			if err := check(&d.Fields[i].Type); err != nil {
				return err
			}
		}
	case binary.VariantDesc:
		for _, c := range d.Cases {
			if err := check(c.Type); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("canonical ABI map entries cannot contain %T", t)
	}
	return nil
}
