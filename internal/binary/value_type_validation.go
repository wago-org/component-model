package binary

import "fmt"

const maxComponentTypeDepth = 100

func validateValueTypeRefs(c *Component, declaration TypeDesc) (uint8, error) {
	var local [8]TypeRef
	pending := local[:0]
	appendResults := func(results FuncResults) {
		if results.Unnamed != nil {
			pending = append(pending, *results.Unnamed)
		}
		for _, result := range results.Named {
			pending = append(pending, result.Type)
		}
	}

	switch typ := declaration.(type) {
	case RecordDesc:
		for _, field := range typ.Fields {
			pending = append(pending, field.Type)
		}
	case VariantDesc:
		for _, item := range typ.Cases {
			if item.Type != nil {
				pending = append(pending, *item.Type)
			}
		}
	case ListDesc:
		pending = append(pending, typ.Element)
	case FixedLengthListDesc:
		pending = append(pending, typ.Element)
	case MapDesc:
		pending = append(pending, typ.Key, typ.Value)
	case TupleDesc:
		pending = append(pending, typ.Elements...)
	case OptionDesc:
		pending = append(pending, typ.Element)
	case ResultDesc:
		if typ.Ok != nil {
			pending = append(pending, *typ.Ok)
		}
		if typ.Err != nil {
			pending = append(pending, *typ.Err)
		}
	case StreamDesc:
		if typ.Element != nil {
			pending = append(pending, *typ.Element)
		}
	case FutureDesc:
		if typ.Element != nil {
			pending = append(pending, *typ.Element)
		}
	case FuncDesc:
		for _, param := range typ.Params {
			pending = append(pending, param.Type)
		}
		appendResults(typ.Results)
	case ResourceDesc:
		pending = append(pending, typ.Rep)
	}

	depth := uint8(1)
	for _, ref := range pending {
		var target TypeDesc
		switch {
		case ref.Primitive != "":
			depth = max(depth, 2)
			continue
		case ref.Definition != nil:
			target = *ref.Definition
		case ref.TypeIndex != nil:
			if uint64(*ref.TypeIndex) >= uint64(len(c.TypeSpace)) {
				return 0, fmt.Errorf("type index %d out of bounds", *ref.TypeIndex)
			}
			entry := c.TypeSpace[*ref.TypeIndex]
			depth = max(depth, entry.depth+1)
			if entry.Kind == TypeSpaceAlias && uint64(entry.Alias) < uint64(len(c.Aliases)) {
				alias := c.Aliases[entry.Alias]
				if alias.TargetKind == 0x00 || alias.TargetKind == 0x02 && alias.OuterCount > 0 {
					// Its structure belongs to an enclosing component or instance
					// export. Validate it where both scopes are available; this
					// local declaration cannot resolve the target.
					continue
				}
			}
			var err error
			target, err = c.ResolveType(*ref.TypeIndex)
			if err != nil {
				return 0, err
			}
		default:
			return 0, fmt.Errorf("empty value type reference")
		}
		switch target.(type) {
		case FuncDesc, InstanceDesc, ComponentDesc, ResourceDesc:
			if ref.TypeIndex != nil {
				return 0, fmt.Errorf("type index %d is not a defined type", *ref.TypeIndex)
			}
			return 0, fmt.Errorf("%s is not a defined type", target.Kind())
		}
	}
	if depth > maxComponentTypeDepth {
		return 0, fmt.Errorf("type nesting is too deep (maximum %d)", maxComponentTypeDepth)
	}
	return depth, nil
}
