package binary

import (
	"errors"
	"fmt"
)

// This file implements the COMPONENT-level func index space, distinct from the
// core func index space (corefuncspace.go) and from any core module's own
// function space.
//
// Per the component-model binary format, the component func index space is
// populated, in declaration order across sections, by every definition that
// yields a component func:
//   - a func import        (section 10, externdesc sort func 0x01)
//   - a func alias         (section 6, Sort == 0x01)
//   - a canon lift         (section 8, Kind == 0x00)
//   - a func export        (section 11, externdesc sort func 0x01) -- exporting
//     a func creates a NEW func-index entry aliasing the exported func, so
//     exports interleaved between lifts (exactly what wit-bindgen/cargo-component
//     emit: `(func (;15;) (canon lift ...))` immediately followed by
//     `(export (;16;) "name" (func 15))`) shift every subsequent lift's index.
//
// These producers interleave arbitrarily, which the decoder's flat
// Imports/Aliases/Canons/Exports slices cannot reconstruct on their own (order
// is preserved within each slice, not across them). ComponentFuncSpace is built
// incrementally by decodeComponent in file order (mirroring CoreFuncSpace /
// TypeSpace), so it stays correct even when sections interleave or repeat.
//
// Before this existed, instance.go reconstructed the space ad-hoc as
// [func aliases] ++ [canon lifts], ignoring func imports and -- critically --
// the export-created entries, so a component whose exports interleave with its
// lifts (standard cargo-component output) had every export bound to the WRONG
// lift.

// ComponentFuncSpaceEntryKind distinguishes what produced a component func
// index-space entry.
type ComponentFuncSpaceEntryKind byte

const (
	// ComponentFuncFromImport: a func import (section 10, sort func).
	ComponentFuncFromImport ComponentFuncSpaceEntryKind = iota
	// ComponentFuncFromAlias: a func alias (section 6, Sort == 0x01).
	ComponentFuncFromAlias
	// ComponentFuncFromCanonLift: a canon lift (section 8, Kind == 0x00).
	ComponentFuncFromCanonLift
	// ComponentFuncFromExport: a func export (section 11, sort func) -- an
	// alias of the exported func into the next func index.
	ComponentFuncFromExport
)

// ComponentFuncSpaceEntry is one entry in the component's func index space.
// Exactly one of Import/Alias/Canon/Export is meaningful, selected by Kind.
type ComponentFuncSpaceEntry struct {
	Kind   ComponentFuncSpaceEntryKind
	Import uint32 // index into Component.Imports (Kind == ComponentFuncFromImport)
	Alias  uint32 // index into Component.Aliases  (Kind == ComponentFuncFromAlias)
	Canon  uint32 // index into Component.Canons   (Kind == ComponentFuncFromCanonLift)
	Export uint32 // index into Component.Exports  (Kind == ComponentFuncFromExport)
}

// ValidateAsyncCanon requires an async function type for an async lift or
// lower. During decoding, a nil lowerType limits the check to types already
// resolved locally. The linker supplies a resolver for instance exports.
func (c *Component) ValidateAsyncCanon(canon Canon, lowerType func(uint32) (FuncDesc, error)) error {
	if canon.Kind != CanonKindLift && canon.Kind != CanonKindLower {
		return nil
	}
	for _, opt := range canon.Opts {
		if opt.Kind != 0x06 { // async
			continue
		}
		typeIndex := canon.TypeIdx
		if canon.Kind == CanonKindLower {
			if lowerType != nil {
				fd, err := lowerType(canon.FuncIdx)
				if err != nil {
					return fmt.Errorf("resolve async lower function type: %w", err)
				}
				return requireAsyncType(fd)
			}
			var known bool
			typeIndex, known = c.localFuncType(canon.FuncIdx)
			if !known {
				return nil
			}
		}
		desc, err := c.ResolveType(typeIndex)
		if err != nil {
			if lowerType != nil {
				return fmt.Errorf("resolve async lift function type: %w", err)
			}
			return nil
		}
		fd, ok := desc.(FuncDesc)
		if !ok {
			return errors.New("async canonical type is not a function")
		}
		return requireAsyncType(fd)
	}
	return nil
}

func requireAsyncType(fd FuncDesc) error {
	if !fd.Async {
		return errors.New("the `async` canonical option requires an async function type")
	}
	return nil
}

// FunctionAliasTarget resolves one export or inline-instance alias to an
// earlier local function. Aliases of real component instances stay distinct.
func (c *Component) FunctionAliasTarget(index uint32) (uint32, bool) {
	if uint64(index) >= uint64(len(c.ComponentFuncSpace)) {
		return 0, false
	}
	entry := c.ComponentFuncSpace[index]
	switch entry.Kind {
	case ComponentFuncFromExport:
		if uint64(entry.Export) < uint64(len(c.Exports)) {
			target := c.Exports[entry.Export].ExternIndex
			return target, target < index
		}
	case ComponentFuncFromAlias:
		if uint64(entry.Alias) >= uint64(len(c.Aliases)) {
			return 0, false
		}
		alias := c.Aliases[entry.Alias]
		if alias.Sort != 0x01 || alias.TargetKind != 0x00 {
			return 0, false
		}
		instance, ok := c.ResolveComponentInstance(alias.InstanceIdx)
		if !ok || c.Instances[instance].Kind != 0x01 {
			return 0, false
		}
		for _, export := range c.Instances[instance].Exports {
			if export.Sort == 0x01 && export.Name == alias.Name {
				return export.SortIdx, export.SortIdx < index
			}
		}
	}
	return 0, false
}

// LocalFunctionOrigin follows same-component function aliases.
func (c *Component) LocalFunctionOrigin(index uint32) uint32 {
	for {
		target, ok := c.FunctionAliasTarget(index)
		if !ok {
			return index
		}
		index = target
	}
}

func (c *Component) localFuncType(index uint32) (uint32, bool) {
	for uint64(index) < uint64(len(c.ComponentFuncSpace)) {
		entry := c.ComponentFuncSpace[index]
		switch entry.Kind {
		case ComponentFuncFromImport:
			if uint64(entry.Import) < uint64(len(c.Imports)) {
				return c.Imports[entry.Import].ExternIndex, true
			}
		case ComponentFuncFromCanonLift:
			if uint64(entry.Canon) < uint64(len(c.Canons)) {
				return c.Canons[entry.Canon].TypeIdx, true
			}
		case ComponentFuncFromExport:
			if uint64(entry.Export) < uint64(len(c.Exports)) {
				export := c.Exports[entry.Export]
				if export.Ascribed && export.AscribedExternType == 0x01 {
					return export.AscribedTypeIndex, true
				}
			}
		}
		target, ok := c.FunctionAliasTarget(index)
		if !ok {
			break
		}
		index = target
	}
	return 0, false
}
