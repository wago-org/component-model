package binary

import "fmt"

func (s *componentDecodeState) addValue(ref TypeRef, consumed bool) uint32 {
	index := uint32(len(s.usedValues))
	s.component.ValueSpace = append(s.component.ValueSpace, ref)
	s.usedValues = append(s.usedValues, consumed)
	return index
}

func (s *componentDecodeState) useValue(index uint32) error {
	if uint64(index) >= uint64(len(s.usedValues)) {
		return fmt.Errorf("value index %d is not defined", index)
	}
	if s.usedValues[index] {
		return fmt.Errorf("value index %d was already consumed", index)
	}
	s.usedValues[index] = true
	return nil
}

func (s *componentDecodeState) consumeInstanceValues(in Instance) error {
	for _, arg := range in.Args {
		if arg.Sort == 0x02 {
			if err := s.useValue(arg.SortIdx); err != nil {
				return fmt.Errorf("argument %q: %w", arg.Name, err)
			}
		}
	}
	for _, ex := range in.Exports {
		if ex.Sort == 0x02 {
			if err := s.useValue(ex.SortIdx); err != nil {
				return fmt.Errorf("inline value export %q: %w", ex.Name, err)
			}
			s.component.InlineValues = append(s.component.InlineValues, ex.SortIdx)
		}
	}
	return nil
}

func (s *componentDecodeState) recordStartValues(start *Start) error {
	c := s.component
	fd, err := c.DeclaredFunctionType(start.FuncIdx, func(r DeclaredResource) (uint32, bool) {
		return r.TypeIndex, true
	})
	if err != nil {
		return fmt.Errorf("function %d: %w", start.FuncIdx, err)
	}
	if len(fd.Params) != len(start.Args) {
		return fmt.Errorf("function %d expects %d arguments, got %d", start.FuncIdx, len(fd.Params), len(start.Args))
	}
	count := len(fd.Results.Named)
	if fd.Results.Unnamed != nil {
		count = 1
	}
	if uint32(count) != start.ResultCount {
		return fmt.Errorf("function %d produces %d results, start declares %d", start.FuncIdx, count, start.ResultCount)
	}
	for i, index := range start.Args {
		if err := s.useValue(index); err != nil {
			return fmt.Errorf("argument %d: %w", i, err)
		}
		matcher := componentTypeMatcher{expected: c, actual: c}
		if !matcher.matchRef(fd.Params[i].Type, c.ValueSpace[index]) {
			return fmt.Errorf("argument %d has an incompatible value type", i)
		}
	}
	start.ValueIndex = uint32(len(c.ValueSpace))
	if fd.Results.Unnamed != nil {
		s.addValue(*fd.Results.Unnamed, false)
	} else {
		for _, result := range fd.Results.Named {
			s.addValue(result.Type, false)
		}
	}
	return nil
}

// ComponentValueTypeMatches compares a value type with a type in another scope.
func ComponentValueTypeMatches(expected *Component, want TypeRef, actual *Component, have TypeRef) bool {
	return componentValueTypeMatches(expected, want, actual, have, nil)
}

// BoundValueTypeMatches compares a declared type with a binding expressed in
// the host function's own resolver scope.
func (c *Component) BoundValueTypeMatches(want, have TypeRef, resolve func(uint32) (TypeDesc, error)) bool {
	return componentValueTypeMatches(c, want, c, have, resolve)
}

func componentValueTypeMatches(expected *Component, want TypeRef, actual *Component, have TypeRef, resolve func(uint32) (TypeDesc, error)) bool {
	matcher := componentTypeMatcher{expected: expected, actual: actual, actualResolve: resolve}
	return matcher.matchRef(want, have)
}

// ValueAlias identifies one value in an instance tree. The path uses the
// original instance indices, so aliases of the same instance share a source.
type ValueAlias struct {
	Instances []uint32
	Name      string
	Inline    bool
	Index     uint32
}

func (s *componentDecodeState) recordValueAlias(alias AliasDef) error {
	if alias.TargetKind != 0 {
		return fmt.Errorf("a value alias must name an instance export")
	}
	owner, ref, source, err := instanceValueSource(s.component, alias.InstanceIdx, alias.Name, nil, 0)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%v:%t:%d:%s", source.Instances, source.Inline, source.Index, source.Name)
	if _, used := s.aliasedValues[key]; used {
		return fmt.Errorf("instance value export %q was already aliased", alias.Name)
	}
	if s.aliasedValues == nil {
		s.aliasedValues = make(map[string]struct{})
		s.component.ValueAliases = make(map[uint32]ValueAlias)
	}
	s.aliasedValues[key] = struct{}{}
	if owner != s.component {
		ref, err = copyScopedValueType(owner, ref)
		if err != nil {
			return err
		}
	}
	index := s.addValue(ref, false)
	s.component.ValueAliases[index] = source
	return nil
}

// instanceValueSource resolves aliases of instances as well as direct ones.
func instanceValueSource(comp *Component, index uint32, name string, path []uint32, depth int) (*Component, TypeRef, ValueAlias, error) {
	owner, def, path, err := localValueInstance(comp, index, path, depth)
	if err != nil {
		return nil, TypeRef{}, ValueAlias{}, err
	}
	instance := owner.Instances[owner.ComponentInstanceSpace[def].Instance]
	if instance.Kind == 0x01 {
		for _, item := range instance.Exports {
			if item.Name == name && item.Sort == 0x02 {
				return owner, owner.ValueSpace[item.SortIdx], ValueAlias{Instances: path, Inline: true, Index: item.SortIdx}, nil
			}
		}
	} else if child, ok := owner.ResolveComponentDefinition(instance.ComponentIdx); ok {
		for _, item := range child.Exports {
			if item.Name == name && item.ExternType == 0x02 {
				ref := child.ValueSpace[item.ExternIndex]
				if item.AscribedValueType != nil {
					ref = *item.AscribedValueType
				}
				return child, ref, ValueAlias{Instances: append(path, def), Name: name}, nil
			}
		}
	}
	return nil, TypeRef{}, ValueAlias{}, fmt.Errorf("instance has no local value export %q", name)
}

func localValueInstance(comp *Component, index uint32, path []uint32, depth int) (*Component, uint32, []uint32, error) {
	if depth > resolveInstanceMaxDepth || uint64(index) >= uint64(len(comp.ComponentInstanceSpace)) {
		return nil, 0, nil, fmt.Errorf("instance index %d is out of bounds or nested too deeply", index)
	}
	entry := comp.ComponentInstanceSpace[index]
	switch entry.Kind {
	case ComponentInstanceFromDefinition:
		return comp, index, path, nil
	case ComponentInstanceFromExport:
		return localValueInstance(comp, comp.Exports[entry.Export].ExternIndex, path, depth+1)
	case ComponentInstanceFromAlias:
		alias := comp.Aliases[entry.Alias]
		owner, def, parents, err := localValueInstance(comp, alias.InstanceIdx, path, depth+1)
		if err != nil {
			return nil, 0, nil, err
		}
		instance := owner.Instances[owner.ComponentInstanceSpace[def].Instance]
		if instance.Kind == 0x01 {
			for _, item := range instance.Exports {
				if item.Name == alias.Name && item.Sort == 0x05 {
					return localValueInstance(owner, item.SortIdx, parents, depth+1)
				}
			}
		} else if child, ok := owner.ResolveComponentDefinition(instance.ComponentIdx); ok {
			for _, item := range child.Exports {
				if item.Name == alias.Name && item.ExternType == 0x05 {
					return localValueInstance(child, item.ExternIndex, append(parents, def), depth+1)
				}
			}
		}
	}
	return nil, 0, nil, fmt.Errorf("value aliases of an imported or unresolved instance are unsupported")
}

func copyScopedValueType(owner *Component, ref TypeRef) (TypeRef, error) {
	if ref.Primitive != "" || ref.Definition != nil {
		return ref, nil
	}
	if ref.TypeIndex == nil {
		return TypeRef{}, fmt.Errorf("missing value type")
	}
	cache := make(map[uint32]TypeDesc)
	var expand func(uint32, int) (TypeDesc, error)
	expand = func(index uint32, depth int) (TypeDesc, error) {
		if depth > maxComponentTypeDepth {
			return nil, fmt.Errorf("value type is nested too deeply")
		}
		if found, ok := cache[index]; ok {
			return found, nil
		}
		desc, err := owner.ResolveType(index)
		if err != nil {
			return nil, err
		}
		desc, err = rebaseTypeReferences(desc, func(index uint32) (TypeDesc, error) {
			return expand(index, depth+1)
		})
		if err == nil {
			cache[index] = desc
		}
		return desc, err
	}
	desc, err := expand(*ref.TypeIndex, 0)
	if err != nil {
		return TypeRef{}, err
	}
	return TypeRef{Definition: &desc}, nil
}
