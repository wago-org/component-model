package binary

// ResolveComponentDefinition follows exports and self aliases to an embedded
// component definition.
func (c *Component) ResolveComponentDefinition(index uint32) (*Component, bool) {
	entry, ok := c.componentValueOrigin(index)
	if !ok || entry.kind != componentFromDefinition || uint64(entry.index) >= uint64(len(c.NestedComponents)) {
		return nil, false
	}
	return c.NestedComponents[entry.index], true
}

// ResolveComponentImport follows exports and self aliases to a component import.
func (c *Component) ResolveComponentImport(index uint32) (Import, bool) {
	entry, ok := c.componentValueOrigin(index)
	if !ok || entry.kind != componentFromImport || uint64(entry.index) >= uint64(len(c.Imports)) {
		return Import{}, false
	}
	return c.Imports[entry.index], true
}

// ResolveComponentAlias follows exports and self aliases to a component
// exported by a component instance.
func (c *Component) ResolveComponentAlias(index uint32) (instanceIdx uint32, name string, ok bool) {
	entry, ok := c.componentValueOrigin(index)
	if !ok || entry.kind != componentFromAlias || uint64(entry.index) >= uint64(len(c.Aliases)) {
		return 0, "", false
	}
	alias := c.Aliases[entry.index]
	if alias.Sort != 0x04 || alias.TargetKind != 0x00 {
		return 0, "", false
	}
	return alias.InstanceIdx, alias.Name, true
}

// ResolveOuterComponentAlias returns the lexical depth and index of a
// component alias that refers to an enclosing scope.
func (c *Component) ResolveOuterComponentAlias(index uint32) (depth, outerIndex uint32, ok bool) {
	entry, found := c.componentValueOrigin(index)
	if !found || entry.kind != componentFromAlias || uint64(entry.index) >= uint64(len(c.Aliases)) {
		return 0, 0, false
	}
	alias := c.Aliases[entry.index]
	return alias.OuterCount, alias.OuterIndex, alias.Sort == 0x04 && alias.TargetKind == 0x02 && alias.OuterCount > 0
}

func (c *Component) componentValueOrigin(index uint32) (componentSpaceEntry, bool) {
	for depth := 0; depth < resolveInstanceMaxDepth; depth++ {
		if uint64(index) >= uint64(len(c.componentSpace)) {
			break
		}
		entry := c.componentSpace[index]
		switch entry.kind {
		case componentFromAlias:
			if uint64(entry.index) >= uint64(len(c.Aliases)) {
				return componentSpaceEntry{}, false
			}
			alias := c.Aliases[entry.index]
			if alias.Sort == 0x04 && alias.TargetKind == 0x02 && alias.OuterCount == 0 {
				index = alias.OuterIndex
				continue
			}
			return entry, true
		case componentFromExport:
			if uint64(entry.index) >= uint64(len(c.Exports)) {
				return componentSpaceEntry{}, false
			}
			index = c.Exports[entry.index].ExternIndex
		default:
			return entry, true
		}
	}
	return componentSpaceEntry{}, false
}
