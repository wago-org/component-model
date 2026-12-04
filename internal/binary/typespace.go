package binary

import "fmt"

// This file implements the component's full TYPE index space, as distinct
// from Types (which only holds type-section deftypes -- see the Types field
// doc). Per the component-model binary format, indices in the "type" sort
// are assigned, in declaration order, to every type-index-producing
// definition across every section: type-section deftypes (section 7),
// type-sort aliases (section 6, sort == 0x03), and imports whose externdesc
// names a type (section 10, ExternType == 0x03). Canon TypeIdx and
// export/instance type references index this full space, not Types alone.
//
// A component export whose sort is type (section 11, ExternType 0x03) also
// introduces a new type index -- an alias of whatever it exports -- per the
// spec ("export introduces an alias"). It is tracked as a TypeSpaceExport
// contributor, resolving through to the exported sortidx's type index; a WIT
// component that re-exports its named types (rec-t, var-t, ...) interleaves
// these exports with type-section deftypes, shifting every later type index,
// so omitting them misresolves the first func type declared after one.
//
// TypeSpace is built incrementally by decodeComponent as it walks sections in
// file order (see the case 6/7/10 branches), so it is correct even when
// sections of different ids interleave or repeat.

// TypeSpaceEntryKind distinguishes what produced a component type-index-space
// entry.
type TypeSpaceEntryKind byte

const (
	// TypeSpaceDef marks an entry produced by a type-section (id 7) deftype.
	TypeSpaceDef TypeSpaceEntryKind = iota
	// TypeSpaceAlias marks an entry produced by a type-sort alias (id 6,
	// Sort == 0x03).
	TypeSpaceAlias
	// TypeSpaceImport marks an entry produced by an import whose externdesc
	// names a type (id 10, ExternType == 0x03).
	TypeSpaceImport
	// TypeSpaceExport marks an entry produced by an export whose sort is type
	// (id 11, ExternType == 0x03) -- "export introduces an alias" of the
	// exported type.
	TypeSpaceExport
)

// TypeSpaceEntry is one entry in the component's full type index space.
// Exactly one of Def, Alias, Import is meaningful, selected by Kind.
type TypeSpaceEntry struct {
	Kind  TypeSpaceEntryKind
	depth uint8 // structural value depth, computed in declaration order

	// Def is the index into Types, valid when Kind == TypeSpaceDef.
	Def uint32

	// Alias is the index into Aliases, valid when Kind == TypeSpaceAlias.
	Alias uint32

	// Import is the index into Imports, valid when Kind == TypeSpaceImport.
	Import uint32

	// Export is the index into Exports, valid when Kind == TypeSpaceExport.
	Export uint32
}

// maxTypeAliasDepth bounds alias-chain following in ResolveType so a
// malformed or cyclic alias chain fails loud instead of looping forever.
const maxTypeAliasDepth = 32

// ResolveType resolves a component type index -- which may name a
// type-section deftype directly, or (transitively) a type-sort alias -- to
// its underlying TypeDesc, walking the component's full TypeSpace rather
// than indexing Types directly (which only covers type-section entries and
// misresolves the moment any alias or type import precedes a deftype).
//
// It follows type exports from local inline instances and imported
// interfaces. Imported interface types are resolved in the declaring scope
// before being used by the component.
//
// For a Component that was not produced by Decode (TypeSpace left empty --
// the common shape for hand-built binary.Component values in tests), idx is
// resolved directly against Types instead, matching this method's behavior
// before TypeSpace existed.
func (c *Component) ResolveType(idx uint32) (TypeDesc, error) {
	return c.resolveTypeDepth(idx, 0)
}

// ResourceDefIndex maps a resource type index to the canonical index where the
// resource is DEFINED (or the root import it names), following the same
// TypeSpace links ResolveType does: export-introduces-alias, self "outer" type
// alias, and an `eq`-bounded type import. A resource is commonly named by
// several indices in one component -- the deftype that defines it AND the export
// alias created when it is exported -- while canon resource.new/drop/rep use the
// deftype and own<R>/borrow<R> in a lifted signature use the export alias.
// Reducing every alias of one resource to this single index gives a stable
// per-component identity. Returns idx unchanged for anything it cannot resolve
// further (a plain import, an opaque alias, or a hand-built Component with no
// TypeSpace) -- which is the right stable tag for those.
func (c *Component) ResourceDefIndex(idx uint32) uint32 {
	return c.resourceDefIndexDepth(idx, 0)
}

func (c *Component) resourceDefIndexDepth(idx uint32, depth int) uint32 {
	if depth > maxTypeAliasDepth || int(idx) >= len(c.TypeSpace) {
		return idx
	}
	switch entry := c.TypeSpace[idx]; entry.Kind {
	case TypeSpaceExport:
		if int(entry.Export) < len(c.Exports) {
			return c.resourceDefIndexDepth(c.Exports[entry.Export].ExternIndex, depth+1)
		}
	case TypeSpaceImport:
		if int(entry.Import) < len(c.Imports) {
			if im := c.Imports[entry.Import]; im.TypeEqBound {
				return c.resourceDefIndexDepth(im.TypeEqIndex, depth+1)
			}
		}
	case TypeSpaceAlias:
		if int(entry.Alias) < len(c.Aliases) {
			al := c.Aliases[entry.Alias]
			// A self "outer" type alias (OuterCount 0) names another index in
			// this same TypeSpace -- follow it, as resolveTypeDepth does.
			if al.Sort == 0x03 && al.TargetKind == 0x02 && al.OuterCount == 0 {
				return c.resourceDefIndexDepth(al.OuterIndex, depth+1)
			}
		}
	}
	return idx
}

func (c *Component) resolveTypeDepth(idx uint32, depth int) (TypeDesc, error) {
	if depth > maxTypeAliasDepth {
		return nil, fmt.Errorf("type index %d: alias chain exceeds depth %d (cycle?)", idx, maxTypeAliasDepth)
	}

	if len(c.TypeSpace) == 0 {
		// No TypeSpace: either a component with no type-index-producing
		// definitions at all, or (far more commonly in this codebase's
		// tests) a hand-built Component that never went through Decode.
		// Preserve pre-TypeSpace behavior: index Types directly.
		if int(idx) >= len(c.Types) {
			return nil, fmt.Errorf("type index %d out of range of %d types", idx, len(c.Types))
		}
		return c.Types[idx].Descriptor, nil
	}

	if int(idx) >= len(c.TypeSpace) {
		return nil, fmt.Errorf("type index %d out of range of the %d-entry component type index space", idx, len(c.TypeSpace))
	}

	entry := c.TypeSpace[idx]
	switch entry.Kind {
	case TypeSpaceDef:
		if int(entry.Def) >= len(c.Types) {
			return nil, fmt.Errorf("type index %d: internal error: deftype index %d out of range of %d types", idx, entry.Def, len(c.Types))
		}
		return c.Types[entry.Def].Descriptor, nil

	case TypeSpaceImport:
		name := "?"
		if int(entry.Import) < len(c.Imports) {
			im := c.Imports[entry.Import]
			name = im.Name
			// A type import with an `eq N` bound is declared equal to the
			// component type N (wit-component/cargo-component re-import a
			// world's exported types this way), so resolve through to it rather
			// than treating it as opaque.
			if im.TypeEqBound {
				return c.resolveTypeDepth(im.TypeEqIndex, depth+1)
			}
		}
		return nil, fmt.Errorf("type index %d names an imported type (import %q); its structural definition is not decoded by this milestone", idx, name)

	case TypeSpaceAlias:
		if int(entry.Alias) >= len(c.Aliases) {
			return nil, fmt.Errorf("type index %d: internal error: alias index %d out of range of %d aliases", idx, entry.Alias, len(c.Aliases))
		}
		return c.resolveAlias(c.Aliases[entry.Alias], idx, depth)

	case TypeSpaceExport:
		// An "export introduces an alias" entry: it aliases the type named by
		// the export's sortidx, which is itself an index into this same
		// TypeSpace. Resolve through to it.
		if int(entry.Export) >= len(c.Exports) {
			return nil, fmt.Errorf("type index %d: internal error: export index %d out of range of %d exports", idx, entry.Export, len(c.Exports))
		}
		return c.resolveTypeDepth(c.Exports[entry.Export].ExternIndex, depth+1)

	default:
		return nil, fmt.Errorf("type index %d: unknown type-space entry kind %d", idx, entry.Kind)
	}
}

// resolveAlias follows one type-sort AliasDef's target to an underlying
// TypeDesc where this decoder has enough structure to do so. idx and depth
// are the original index and current alias-chain depth, threaded through
// purely for error messages and the cycle guard.
func (c *Component) resolveAlias(al AliasDef, idx uint32, depth int) (TypeDesc, error) {
	switch al.TargetKind {
	case 0x00: // export
		if len(c.ComponentInstanceSpace) == 0 && uint64(al.InstanceIdx) < uint64(len(c.Instances)) {
			// Hand-built Components can omit the explicit index space.
			if typeIndex, ok := inlineTypeExport(c.Instances[al.InstanceIdx], al.Name); ok {
				return c.resolveTypeDepth(typeIndex, depth+1)
			}
		}
		for instanceIndex, hops := al.InstanceIdx, depth; hops <= maxTypeAliasDepth; hops++ {
			if uint64(instanceIndex) >= uint64(len(c.ComponentInstanceSpace)) {
				break
			}
			source := c.ComponentInstanceSpace[instanceIndex]
			switch source.Kind {
			case ComponentInstanceFromExport:
				if uint64(source.Export) < uint64(len(c.Exports)) {
					instanceIndex = c.Exports[source.Export].ExternIndex
					continue
				}
			case ComponentInstanceFromDefinition:
				if uint64(source.Instance) >= uint64(len(c.Instances)) {
					break
				}
				instance := c.Instances[source.Instance]
				if typeIndex, ok := inlineTypeExport(instance, al.Name); ok {
					return c.resolveTypeDepth(typeIndex, hops+1)
				}
				if instance.Kind == 0x00 {
					if child, local := localNestedComponent(c, instance.ComponentIdx); local {
						for _, export := range child.Exports {
							if export.Name == al.Name && export.ExternType == 0x03 {
								return child.resolveTypeDepth(export.ExternIndex, hops+1)
							}
						}
					}
				}
			case ComponentInstanceFromImport:
				if uint64(source.Import) >= uint64(len(c.Imports)) {
					break
				}
				im := c.Imports[source.Import]
				td, err := c.resolveTypeDepth(im.ExternIndex, hops+1)
				if err != nil {
					return nil, err
				}
				if instance, ok := td.(InstanceDesc); ok {
					if typeIndex, ok := instance.TypeExports[al.Name]; ok && uint64(typeIndex) < uint64(len(instance.Types)) {
						return c.resolveInstanceType(instance, typeIndex, hops+1)
					}
				}
			}
			break
		}
		return nil, fmt.Errorf("type index %d: cannot resolve structurally the type export %q from instance %d", idx, al.Name, al.InstanceIdx)

	case 0x02: // outer
		if al.OuterCount == 0 {
			// A self-referential "outer" (count 0) is just another index
			// into this same component's TypeSpace.
			return c.resolveTypeDepth(al.OuterIndex, depth+1)
		}
		outer := c.outerScope
		for count := uint32(1); count < al.OuterCount && outer != nil; count++ {
			outer = outer.parent
		}
		if outer == nil || al.OuterIndex >= outer.typeCount {
			return nil, fmt.Errorf("type index %d: outer alias (count=%d) enclosing component target is unavailable", idx, al.OuterCount)
		}
		return outer.component.resolveCapturedType(al.OuterIndex, depth+1, 1, make(map[uint32]TypeDesc))

	default:
		// TargetKind 0x01 (core export) cannot legally carry a type-sort
		// alias (core exports are func/table/memory/global/tag, never
		// type), but decodeAliasSection does not itself reject the
		// combination, so fail loud here rather than mis-index.
		return nil, fmt.Errorf("type index %d: alias target kind %#x cannot resolve to a type", idx, al.TargetKind)
	}
}

// resolveCapturedType preserves the enclosing component's lexical scope for
// type references inside an outer alias. Decode disallows capturing resource
// identities. Cache repeated references within the captured declaration.
func (c *Component) resolveCapturedType(index uint32, aliasDepth, valueDepth int, cache map[uint32]TypeDesc) (TypeDesc, error) {
	if valueDepth > maxComponentTypeDepth {
		return nil, fmt.Errorf("type nesting is too deep (maximum %d)", maxComponentTypeDepth)
	}
	if resolved, ok := cache[index]; ok {
		return resolved, nil
	}
	desc, err := c.resolveTypeDepth(index, aliasDepth)
	if err != nil {
		return nil, err
	}
	if instance, ok := desc.(InstanceDesc); ok && instance.outerComponent == nil {
		instance.outerComponent = c
		desc = instance
	}
	resolved, err := rebaseTypeReferences(desc, func(child uint32) (TypeDesc, error) {
		return c.resolveCapturedType(child, 0, valueDepth+1, cache)
	})
	if err != nil {
		return nil, err
	}
	cache[index] = resolved
	return resolved, nil
}

func inlineTypeExport(instance Instance, name string) (uint32, bool) {
	if instance.Kind == 0x01 {
		for _, exp := range instance.Exports {
			if exp.Name == name && exp.Sort == 0x03 {
				return exp.SortIdx, true
			}
		}
	}
	return 0, false
}
