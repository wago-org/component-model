package binary

import "fmt"

// ResolveInstanceExport resolves the declared type of a nested instance export.
func (c *Component) ResolveInstanceExport(instance InstanceDesc, name string) (InstanceDesc, error) {
	index, ok := instance.InstanceExports[name]
	if !ok {
		return InstanceDesc{}, fmt.Errorf("instance export %q is not declared", name)
	}
	desc, err := resolveInstanceLocalType(c, instance, index, 0)
	if err != nil {
		return InstanceDesc{}, err
	}
	nested, ok := desc.(InstanceDesc)
	if !ok {
		return InstanceDesc{}, fmt.Errorf("export %q has type %T, want instance", name, desc)
	}
	return nested, nil
}

// CanonicalResourceExport follows equality aliases for an imported
// instance's resource export. An outer alias returns its enclosing type index.
func (i InstanceDesc) CanonicalResourceExport(export string) (name string, outerIndex uint32, outer bool) {
	index, ok := i.TypeExports[export]
	if !ok {
		return "", 0, false
	}
	for depth := 0; depth <= maxTypeAliasDepth; depth++ {
		if other, ok := i.localAliases[index]; ok {
			index = other
			continue
		}
		if index, ok := i.outerAliases[index]; ok {
			return "", index, true
		}
		if uint64(index) < uint64(len(i.Types)) {
			if _, ok := i.Types[index].(ResourceDesc); ok {
				for name, exported := range i.TypeExports {
					if exported == index {
						return name, 0, false
					}
				}
			}
		}
		break
	}
	return "", 0, false
}

func (i InstanceDesc) declaredResource(index uint32) (DeclaredResource, bool) {
	for depth := 0; depth <= maxTypeAliasDepth; depth++ {
		if target, ok := i.localAliases[index]; ok {
			index = target
			continue
		}
		if outer, ok := i.outerAliases[index]; ok {
			return DeclaredResource{TypeIndex: outer}, true
		}
		for name, slot := range i.TypeExports {
			if slot == index {
				return DeclaredResource{Name: name}, true
			}
		}
		break
	}
	return DeclaredResource{}, false
}

func (c *Component) resolveInstanceType(instance InstanceDesc, index uint32, depth int) (TypeDesc, error) {
	return c.resolveInstanceTypeCached(instance, index, depth, 1, make(map[uint32]TypeDesc))
}

func (c *Component) resolveInstanceTypeCached(instance InstanceDesc, index uint32, aliasDepth, valueDepth int, cache map[uint32]TypeDesc) (resolved TypeDesc, err error) {
	if valueDepth > maxComponentTypeDepth {
		return nil, fmt.Errorf("type nesting is too deep (maximum %d)", maxComponentTypeDepth)
	}
	if td, ok := cache[index]; ok {
		return td, nil
	}
	if aliasDepth > maxTypeAliasDepth || uint64(index) >= uint64(len(instance.Types)) {
		return nil, fmt.Errorf("instance type index %d is out of range or too deeply nested", index)
	}
	defer func() {
		if err == nil {
			cache[index] = resolved
		}
	}()
	if other, ok := instance.localAliases[index]; ok {
		return c.resolveInstanceTypeCached(instance, other, aliasDepth+1, valueDepth, cache)
	}
	if outer, ok := instance.outerAliases[index]; ok {
		if instance.outerComponent != nil {
			return instance.outerComponent.resolveCapturedType(outer, aliasDepth+1, valueDepth, make(map[uint32]TypeDesc))
		}
		return c.resolveTypeDepth(outer, aliasDepth+1)
	}
	declaration := instance.Types[index]
	if declaration == nil {
		return nil, fmt.Errorf("instance type index %d has an unresolved alias", index)
	}

	switch declaration.(type) {
	case OwnDesc, BorrowDesc:
		return nil, fmt.Errorf("instance type index %d needs a resource identity in the importing component", index)
	}
	return rebaseTypeReferences(declaration, func(index uint32) (TypeDesc, error) {
		return c.resolveInstanceTypeCached(instance, index, 0, valueDepth+1, cache)
	})
}

// rebaseTypeReferences makes a structural type independent of its source
// index space without modifying the original declaration.
func rebaseTypeReferences(declaration TypeDesc, resolve func(uint32) (TypeDesc, error)) (TypeDesc, error) {
	var resolveErr error
	mapped := MapTypeReferences(declaration, func(ref TypeRef) TypeRef {
		if ref.TypeIndex == nil || resolveErr != nil {
			return ref
		}
		var resolved TypeDesc
		resolved, resolveErr = resolve(*ref.TypeIndex)
		if primitive, ok := resolved.(PrimitiveDesc); ok {
			return TypeRef{Primitive: primitive.Prim}
		}
		return TypeRef{Definition: &resolved}
	})
	if resolveErr != nil {
		return nil, resolveErr
	}
	return mapped, nil
}

// MapTypeReferences copies a type with each immediate value type reference
// rewritten by mapRef. References in the input declaration are unchanged.
func MapTypeReferences(declaration TypeDesc, mapRef func(TypeRef) TypeRef) TypeDesc {
	rebase := func(ref *TypeRef) *TypeRef {
		if ref == nil {
			return nil
		}
		mapped := mapRef(*ref)
		if mapped == *ref {
			return ref
		}
		return &mapped
	}
	switch d := declaration.(type) {
	case ListDesc:
		d.Element = *rebase(&d.Element)
		declaration = d
	case FixedLengthListDesc:
		d.Element = *rebase(&d.Element)
		declaration = d
	case MapDesc:
		d.Key, d.Value = *rebase(&d.Key), *rebase(&d.Value)
		declaration = d
	case OptionDesc:
		d.Element = *rebase(&d.Element)
		declaration = d
	case ResultDesc:
		d.Ok, d.Err = rebase(d.Ok), rebase(d.Err)
		declaration = d
	case StreamDesc:
		d.Element = rebase(d.Element)
		declaration = d
	case FutureDesc:
		d.Element = rebase(d.Element)
		declaration = d
	case TupleDesc:
		d.Elements = append([]TypeRef(nil), d.Elements...)
		for i := range d.Elements {
			d.Elements[i] = *rebase(&d.Elements[i])
		}
		declaration = d
	case RecordDesc:
		d.Fields = append([]RecordField(nil), d.Fields...)
		for i := range d.Fields {
			d.Fields[i].Type = *rebase(&d.Fields[i].Type)
		}
		declaration = d
	case VariantDesc:
		d.Cases = append([]VariantCase(nil), d.Cases...)
		for i := range d.Cases {
			d.Cases[i].Type = rebase(d.Cases[i].Type)
		}
		declaration = d
	case FuncDesc:
		d.Params = append([]FuncParam(nil), d.Params...)
		for i := range d.Params {
			d.Params[i].Type = *rebase(&d.Params[i].Type)
		}
		d.Results.Unnamed = rebase(d.Results.Unnamed)
		d.Results.Named = append([]FuncResult(nil), d.Results.Named...)
		for i := range d.Results.Named {
			d.Results.Named[i].Type = *rebase(&d.Results.Named[i].Type)
		}
		declaration = d
	}
	return declaration
}
