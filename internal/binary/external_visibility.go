package binary

import "fmt"

// validateExternalVisibility enforces the Component Model's public-name rule.
// Nameable value types must cross a component boundary through the type index
// introduced by an import or export, rather than through an equal private
// index. Imports make a name visible on both sides of the boundary; exports
// make a name visible only to later exports.
func validateExternalVisibility(c *Component) error {
	for _, im := range c.Imports {
		switch im.ExternType {
		case 0x01: // func
			desc, err := c.ResolveType(im.ExternIndex)
			if err != nil {
				continue
			}
			if err := c.validateExternallyVisibleDesc(desc, true, false, make(map[uint32]struct{})); err != nil {
				return fmt.Errorf("import %q: function type is not externally visible: %w", im.Name, err)
			}
		case 0x03: // type: the imported alias names the root; its children still need names
			if !im.TypeEqBound {
				continue
			}
			desc, err := c.ResolveType(im.TypeEqIndex)
			if err != nil {
				continue
			}
			if err := c.validateExternallyVisibleDesc(desc, true, true, make(map[uint32]struct{})); err != nil {
				return fmt.Errorf("import %q: type is not externally visible: %w", im.Name, err)
			}
		case 0x05: // instance
			desc, err := c.ResolveType(im.ExternIndex)
			if err == nil {
				if instance, ok := desc.(InstanceDesc); ok && !instance.ExternalValid {
					return fmt.Errorf("import %q: instance type is not externally visible: %s", im.Name, instance.ExternalError)
				}
			}
		}
	}

	for _, ex := range c.Exports {
		switch ex.ExternType {
		case 0x01: // func
			var desc TypeDesc
			var known bool
			var err error
			if ex.Ascribed && ex.AscribedExternType == 0x01 {
				desc, err = c.ResolveType(ex.AscribedTypeIndex)
				known = err == nil
			} else {
				desc, known, err = c.componentFunctionDesc(ex.ExternIndex, 0)
			}
			if err != nil {
				return fmt.Errorf("export %q: %w", ex.Name, err)
			}
			if known {
				if err := c.validateExternallyVisibleDesc(desc, false, false, make(map[uint32]struct{})); err != nil {
					return fmt.Errorf("export %q: function type is not externally visible: %w", ex.Name, err)
				}
			}
		case 0x03: // type
			desc, err := c.ResolveType(ex.ExternIndex)
			if err != nil {
				continue
			}
			if err := c.validateExternallyVisibleDesc(desc, false, true, make(map[uint32]struct{})); err != nil {
				return fmt.Errorf("export %q: type is not externally visible: %w", ex.Name, err)
			}
		case 0x05: // instance
			if err := c.validateExportedInstanceVisibility(ex.ExternIndex); err != nil {
				return fmt.Errorf("export %q: instance is not externally visible: %w", ex.Name, err)
			}
		}
	}
	return nil
}

func (c *Component) componentFunctionDesc(index uint32, depth int) (TypeDesc, bool, error) {
	if depth > maxTypeAliasDepth || uint64(index) >= uint64(len(c.ComponentFuncSpace)) {
		return nil, false, nil
	}
	entry := c.ComponentFuncSpace[index]
	switch entry.Kind {
	case ComponentFuncFromImport:
		if uint64(entry.Import) >= uint64(len(c.Imports)) {
			return nil, false, nil
		}
		desc, err := c.ResolveType(c.Imports[entry.Import].ExternIndex)
		return desc, err == nil, err
	case ComponentFuncFromCanonLift:
		if uint64(entry.Canon) >= uint64(len(c.Canons)) {
			return nil, false, nil
		}
		desc, err := c.ResolveType(c.Canons[entry.Canon].TypeIdx)
		return desc, err == nil, err
	case ComponentFuncFromExport:
		if uint64(entry.Export) >= uint64(len(c.Exports)) {
			return nil, false, nil
		}
		return c.componentFunctionDesc(c.Exports[entry.Export].ExternIndex, depth+1)
	default:
		// Function aliases from imported/instantiated instances are validated
		// when their structural instance type is available. Keep unresolved
		// aliases conservative instead of guessing a signature.
		return nil, false, nil
	}
}

func (c *Component) validateExportedInstanceVisibility(index uint32) error {
	if desc, known := componentInstanceDesc(c, index); known {
		if !desc.ExternalValid {
			return fmt.Errorf("instance contains an export without an externally-visible type name")
		}
		return nil
	}
	definition, ok := c.ResolveComponentInstance(index)
	if !ok {
		return nil
	}
	instance := c.Instances[definition]
	if instance.Kind != 0x01 {
		return nil
	}
	for _, ex := range instance.Exports {
		switch ex.Sort {
		case 0x01:
			desc, known, err := c.componentFunctionDesc(ex.SortIdx, 0)
			if err != nil {
				return err
			}
			if known {
				if err := c.validateExternallyVisibleDesc(desc, false, false, make(map[uint32]struct{})); err != nil {
					return fmt.Errorf("function export %q: %w", ex.Name, err)
				}
			}
		case 0x03:
			desc, err := c.ResolveType(ex.SortIdx)
			if err == nil {
				if err := c.validateExternallyVisibleDesc(desc, false, true, make(map[uint32]struct{})); err != nil {
					return fmt.Errorf("type export %q: %w", ex.Name, err)
				}
			}
		}
	}
	return nil
}

func (c *Component) validateExternallyVisibleDesc(desc TypeDesc, imported, skipRoot bool, seen map[uint32]struct{}) error {
	return c.validateDescVisibility(desc, skipRoot, seen, func(index uint32, _ TypeDesc) bool {
		return c.typeIndexExternallyVisible(index, imported, 0)
	})
}

func (c *Component) validateDescVisibility(desc TypeDesc, skipRoot bool, seen map[uint32]struct{}, visible func(uint32, TypeDesc) bool) error {
	check := func(ref TypeRef) error {
		if ref.Definition != nil {
			return c.validateDescVisibility(*ref.Definition, false, seen, visible)
		}
		if ref.TypeIndex == nil {
			return nil
		}
		index := *ref.TypeIndex
		if _, found := seen[index]; found {
			return nil
		}
		seen[index] = struct{}{}
		resolved, err := c.ResolveType(index)
		if err != nil {
			return nil
		}
		if externallyNameable(resolved) && !visible(index, resolved) {
			return fmt.Errorf("type index %d (%s) has no externally-visible name", index, resolved.Kind())
		}
		return c.validateDescVisibility(resolved, false, seen, visible)
	}

	if !skipRoot && externallyNameable(desc) {
		// A descriptor reached through Definition has no local index that could
		// name it. Such descriptors only arise after crossing another type
		// scope; their defining scope performed the corresponding name check.
	}
	switch desc := desc.(type) {
	case RecordDesc:
		for _, field := range desc.Fields {
			if err := check(field.Type); err != nil {
				return err
			}
		}
	case VariantDesc:
		for _, item := range desc.Cases {
			if item.Type != nil {
				if err := check(*item.Type); err != nil {
					return err
				}
			}
		}
	case ListDesc:
		return check(desc.Element)
	case FixedLengthListDesc:
		return check(desc.Element)
	case MapDesc:
		if err := check(desc.Key); err != nil {
			return err
		}
		return check(desc.Value)
	case TupleDesc:
		for _, element := range desc.Elements {
			if err := check(element); err != nil {
				return err
			}
		}
	case OptionDesc:
		return check(desc.Element)
	case ResultDesc:
		if desc.Ok != nil {
			if err := check(*desc.Ok); err != nil {
				return err
			}
		}
		if desc.Err != nil {
			return check(*desc.Err)
		}
	case StreamDesc:
		if desc.Element != nil {
			return check(*desc.Element)
		}
	case FutureDesc:
		if desc.Element != nil {
			return check(*desc.Element)
		}
	case FuncDesc:
		for _, param := range desc.Params {
			if err := check(param.Type); err != nil {
				return err
			}
		}
		if desc.Results.Unnamed != nil {
			if err := check(*desc.Results.Unnamed); err != nil {
				return err
			}
		}
		for _, result := range desc.Results.Named {
			if err := check(result.Type); err != nil {
				return err
			}
		}
	case OwnDesc:
		return check(TypeRef{TypeIndex: &desc.ResourceType})
	case BorrowDesc:
		return check(TypeRef{TypeIndex: &desc.ResourceType})
	case InstanceDesc:
		if !desc.ExternalValid {
			return fmt.Errorf("instance type contains an export without externally-visible names")
		}
	}
	return nil
}

func (s *componentTypeScope) recordVisibilityError(err error) error {
	if err == nil {
		return nil
	}
	if !s.deferVisibility {
		return err
	}
	if s.visibilityErr == nil {
		s.visibilityErr = err
	}
	return nil
}

func (s *componentTypeScope) markVisible(index uint32, imported bool) {
	if imported {
		if s.inputVisible == nil {
			s.inputVisible = make(map[uint32]struct{})
		}
		s.inputVisible[index] = struct{}{}
	}
	if s.outputVisible == nil {
		s.outputVisible = make(map[uint32]struct{})
	}
	s.outputVisible[index] = struct{}{}
}

func (s *componentTypeScope) indexVisible(index uint32, imported bool) bool {
	if s == nil {
		return false
	}
	if _, found := s.inputVisible[index]; found {
		return true
	}
	if !imported {
		_, found := s.outputVisible[index]
		if found {
			return true
		}
	}
	// An instance type is itself a bag of exports. Exporting a resource from
	// that bag names the resource identity for the bag's function exports,
	// even when their handle types were written against the original local
	// resource index. This identity rule is resource-specific; record/variant
	// aliases still have to use the exact public index.
	if s.deferVisibility {
		if _, resource := s.resolve(index).(ResourceDesc); resource {
			identity := s.identity(index)
			for visible := range s.inputVisible {
				if s.identity(visible) == identity {
					return true
				}
			}
			if !imported {
				for visible := range s.outputVisible {
					if s.identity(visible) == identity {
						return true
					}
				}
			}
			// Instance types may refer to a resource name already explicit in
			// their immediately enclosing component. Do not walk beyond that
			// immediate scope: visibility never crosses a real component
			// boundary merely because the type was outer-aliased.
			if s.parent != nil {
				for visible := range s.parent.inputVisible {
					if s.parent.identity(visible) == identity {
						return true
					}
				}
				if !imported {
					for visible := range s.parent.outputVisible {
						if s.parent.identity(visible) == identity {
							return true
						}
					}
				}
			}
		}
	}
	return false
}

func (s *componentTypeScope) validateVisibilityType(index uint32, imported bool, seen map[uint32]struct{}) error {
	if origin, ok := s.captured[index]; ok {
		return origin.scope.validateVisibilityType(origin.index, imported, make(map[uint32]struct{}))
	}
	return s.validateVisibilityDesc(s.resolve(index), imported, seen)
}

func (s *componentTypeScope) validateVisibilityDesc(desc TypeDesc, imported bool, seen map[uint32]struct{}) error {
	check := func(ref TypeRef) error {
		if ref.Definition != nil {
			return s.validateVisibilityDesc(*ref.Definition, imported, seen)
		}
		if ref.TypeIndex == nil {
			return nil
		}
		index := *ref.TypeIndex
		if _, found := seen[index]; found {
			return nil
		}
		seen[index] = struct{}{}
		resolved := s.resolve(index)
		if resolved == nil {
			return nil
		}
		if externallyNameable(resolved) && !s.indexVisible(index, imported) {
			return fmt.Errorf("type index %d (%s) has no externally-visible name", index, resolved.Kind())
		}
		return s.validateVisibilityType(index, imported, seen)
	}
	switch desc := desc.(type) {
	case RecordDesc:
		for _, field := range desc.Fields {
			if err := check(field.Type); err != nil {
				return err
			}
		}
	case VariantDesc:
		for _, item := range desc.Cases {
			if item.Type != nil {
				if err := check(*item.Type); err != nil {
					return err
				}
			}
		}
	case ListDesc:
		return check(desc.Element)
	case FixedLengthListDesc:
		return check(desc.Element)
	case MapDesc:
		if err := check(desc.Key); err != nil {
			return err
		}
		return check(desc.Value)
	case TupleDesc:
		for _, element := range desc.Elements {
			if err := check(element); err != nil {
				return err
			}
		}
	case OptionDesc:
		return check(desc.Element)
	case ResultDesc:
		if desc.Ok != nil {
			if err := check(*desc.Ok); err != nil {
				return err
			}
		}
		if desc.Err != nil {
			return check(*desc.Err)
		}
	case StreamDesc:
		if desc.Element != nil {
			return check(*desc.Element)
		}
	case FutureDesc:
		if desc.Element != nil {
			return check(*desc.Element)
		}
	case FuncDesc:
		for _, param := range desc.Params {
			if err := check(param.Type); err != nil {
				return err
			}
		}
		if desc.Results.Unnamed != nil {
			if err := check(*desc.Results.Unnamed); err != nil {
				return err
			}
		}
		for _, result := range desc.Results.Named {
			if err := check(result.Type); err != nil {
				return err
			}
		}
	case OwnDesc:
		return check(TypeRef{TypeIndex: &desc.ResourceType})
	case BorrowDesc:
		return check(TypeRef{TypeIndex: &desc.ResourceType})
	case InstanceDesc:
		if !desc.ExternalValid {
			return fmt.Errorf("instance type contains an export without externally-visible names")
		}
	}
	return nil
}

func externallyNameable(desc TypeDesc) bool {
	switch desc.(type) {
	case RecordDesc, VariantDesc, FlagsDesc, EnumDesc, ResourceDesc:
		return true
	default:
		return false
	}
}

func (c *Component) typeIndexExternallyVisible(index uint32, imported bool, depth int) bool {
	if depth > maxTypeAliasDepth || uint64(index) >= uint64(len(c.TypeSpace)) {
		return false
	}
	entry := c.TypeSpace[index]
	switch entry.Kind {
	case TypeSpaceImport:
		return true
	case TypeSpaceExport:
		return !imported
	case TypeSpaceAlias:
		if uint64(entry.Alias) >= uint64(len(c.Aliases)) {
			return false
		}
		alias := c.Aliases[entry.Alias]
		if alias.TargetKind != 0x00 {
			return false
		}
		input, output := c.instanceIndexVisibility(alias.InstanceIdx, depth+1)
		if imported {
			return input
		}
		return input || output
	default:
		return false
	}
}

func (c *Component) instanceIndexVisibility(index uint32, depth int) (input, output bool) {
	if depth > resolveInstanceMaxDepth || uint64(index) >= uint64(len(c.ComponentInstanceSpace)) {
		return false, false
	}
	entry := c.ComponentInstanceSpace[index]
	switch entry.Kind {
	case ComponentInstanceFromImport:
		return true, true
	case ComponentInstanceFromExport:
		return false, true
	case ComponentInstanceFromAlias:
		if uint64(entry.Alias) >= uint64(len(c.Aliases)) {
			return false, false
		}
		alias := c.Aliases[entry.Alias]
		if alias.TargetKind != 0x00 {
			return false, false
		}
		return c.instanceIndexVisibility(alias.InstanceIdx, depth+1)
	default:
		return false, false
	}
}
