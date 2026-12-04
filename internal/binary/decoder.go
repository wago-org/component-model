package binary

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/wago-org/component-model/internal/leb128"
	corewasm "github.com/wago-org/wago/src/core/compiler/wasm"
)

// Component preamble constants (per WebAssembly/component-model spec).
var (
	// Magic number is the same as core wasm modules.
	magic = []byte{0x00, 0x61, 0x73, 0x6d}

	// Component version distinguishes a component from a core module.
	componentVersion = []byte{0x0d, 0x00}

	// Layer byte: 0x01 0x00 means this is a component, not a core module (which has 0x00 0x00).
	componentLayer = []byte{0x01, 0x00}
)

var (
	ErrInvalidMagicNumber = errors.New("invalid magic number")
	ErrInvalidVersion     = errors.New("invalid version header")
	ErrInvalidLayer       = errors.New("invalid layer header (expected component layer 0x01 0x00)")
	ErrInvalidSectionID   = errors.New("invalid section id")
	ErrUnsupportedSection = errors.New("unsupported component section")
	ErrTruncatedBinary    = errors.New("truncated binary")
)

// DecodeLimits bounds resources consumed while decoding one component tree.
// Nested components share the same aggregate section budget.
type DecodeLimits struct {
	MaxInputBytes uint64
	MaxDepth      uint32
	MaxSections   uint64
}

var DefaultDecodeLimits = DecodeLimits{
	MaxInputBytes: 256 << 20,
	MaxDepth:      64,
	MaxSections:   1 << 20,
}

func normalizeDecodeLimits(limits DecodeLimits) DecodeLimits {
	if limits.MaxInputBytes == 0 {
		limits.MaxInputBytes = DefaultDecodeLimits.MaxInputBytes
	}
	if limits.MaxDepth == 0 {
		limits.MaxDepth = DefaultDecodeLimits.MaxDepth
	}
	if limits.MaxSections == 0 {
		limits.MaxSections = DefaultDecodeLimits.MaxSections
	}
	return limits
}

// Decode parses a WebAssembly Component Model container from a reader using
// DefaultDecodeLimits.
// It validates the preamble, iterates outer component sections, and decodes
// type, import, and export sections into Go structs. Other sections are
// recorded but not fully decoded.
func Decode(r io.Reader) (*Component, error) {
	return DecodeWithLimits(r, DefaultDecodeLimits)
}

// DecodeWithLimits is Decode with caller-selected resource limits.
func DecodeWithLimits(r io.Reader, limits DecodeLimits) (*Component, error) {
	limits = normalizeDecodeLimits(limits)
	readLimit := limits.MaxInputBytes
	if readLimit >= math.MaxInt64 {
		readLimit = math.MaxInt64 - 1
	}
	buf, err := io.ReadAll(io.LimitReader(r, int64(readLimit)+1))
	if err != nil {
		return nil, fmt.Errorf("read binary: %w", err)
	}
	if uint64(len(buf)) > limits.MaxInputBytes {
		return nil, fmt.Errorf("component input byte limit exceeded: got more than %d byte(s)", limits.MaxInputBytes)
	}

	return decodeComponent(buf, limits, &decodeBudget{}, 0, nil)
}

// DecodeBytes parses source already held in memory.
func DecodeBytes(src []byte) (*Component, error) {
	limits := DefaultDecodeLimits
	if uint64(len(src)) > limits.MaxInputBytes {
		return nil, fmt.Errorf("component input byte limit exceeded: got more than %d byte(s)", limits.MaxInputBytes)
	}
	return decodeComponent(src, limits, &decodeBudget{}, 0, nil)
}

// ReadExports reads top-level exports without decoding nested modules,
// component declarations, or Canonical ABI adapters.
func ReadExports(src []byte) ([]Export, error) {
	return readTopLevelExterns(src, 11, "export", decodeExportSection, func(item Export) string { return item.Name })
}

// ReadImports reads top-level imports without decoding nested definitions.
func ReadImports(src []byte) ([]Import, error) {
	return readTopLevelExterns(src, 10, "import", decodeImportSection, func(item Import) string { return item.Name })
}

func readTopLevelExterns[T any](src []byte, sectionID byte, sectionName string, decode func([]byte, int, uint32) ([]T, int, error), name func(T) string) ([]T, error) {
	limits := DefaultDecodeLimits
	if uint64(len(src)) > limits.MaxInputBytes {
		return nil, fmt.Errorf("component input byte limit exceeded: got more than %d byte(s)", limits.MaxInputBytes)
	}
	off, err := readPreamble(src)
	if err != nil {
		return nil, err
	}
	var externs []T
	var names externNameSet
	for sections := uint64(0); off < len(src); sections++ {
		if sections >= limits.MaxSections {
			return nil, fmt.Errorf("component section limit exceeded: more than %d section(s)", limits.MaxSections)
		}
		id, size, payload, end, err := readSection(src, off)
		if err != nil {
			return nil, err
		}
		if id == sectionID {
			items, next, err := decode(src[:end], payload, size)
			if err != nil {
				return nil, err
			}
			if next != end {
				return nil, fmt.Errorf("%s section: expected %d bytes but read %d", sectionName, size, next-payload)
			}
			for _, item := range items {
				if err := names.add(sectionName, name(item)); err != nil {
					return nil, err
				}
			}
			externs = append(externs, items...)
		}
		off = end
	}
	return externs, nil
}

type decodeBudget struct{ sections uint64 }

const maxVectorElements = 1 << 20

// readBoundedVecCount decodes a vector length without trusting it as an
// allocation size. Every currently decoded vector element consumes at least
// one byte, so a count larger than the section-local bytes remaining cannot
// possibly be valid.
func readBoundedVecCount(buf []byte, off int, minElementBytes uint64) (uint32, int, error) {
	if off < 0 || off > len(buf) {
		return 0, off, ErrTruncatedBinary
	}
	count, n, err := leb128.LoadUint32(buf[off:])
	if err != nil {
		return 0, off, err
	}
	after := off + int(n)
	if count > maxVectorElements {
		return 0, after, fmt.Errorf("vector count %d exceeds implementation limit %d", count, maxVectorElements)
	}
	if after > len(buf) || uint64(count)*minElementBytes > uint64(len(buf)-after) {
		return 0, after, fmt.Errorf("vector count %d exceeds remaining payload of %d byte(s)", count, len(buf)-after)
	}
	return count, after, nil
}

func readPreamble(buf []byte) (int, error) {
	offset := 0

	// Validate magic number.
	if len(buf) < 4 || !bytes.Equal(buf[:4], magic) {
		return 0, ErrInvalidMagicNumber
	}
	offset = 4

	// Validate component version (0x0d 0x00).
	if len(buf) < offset+2 || !bytes.Equal(buf[offset:offset+2], componentVersion) {
		return 0, ErrInvalidVersion
	}
	offset += 2

	// Validate component layer (0x01 0x00).
	if len(buf) < offset+2 || !bytes.Equal(buf[offset:offset+2], componentLayer) {
		return 0, ErrInvalidLayer
	}
	return offset + 2, nil
}

func readSection(buf []byte, offset int) (id byte, size uint32, payload, end int, err error) {
	id = buf[offset]
	offset++
	size, n, err := leb128.LoadUint32(buf[offset:])
	if err != nil {
		return 0, 0, 0, 0, fmt.Errorf("section %s: read size: %w", sectionIDName(id), err)
	}
	offset += int(n)
	if uint64(size) > uint64(len(buf)-offset) {
		return 0, 0, 0, 0, fmt.Errorf("section %s: %w", sectionIDName(id), ErrTruncatedBinary)
	}
	return id, size, offset, offset + int(size), nil
}

func decodeComponent(buf []byte, limits DecodeLimits, budget *decodeBudget, depth uint32, outer *componentOuterScope) (*Component, error) {
	if depth > limits.MaxDepth {
		return nil, fmt.Errorf("component nesting depth %d exceeds limit %d", depth, limits.MaxDepth)
	}
	offset, err := readPreamble(buf)
	if err != nil {
		return nil, err
	}

	c := &Component{outerScope: outer}
	state := componentDecodeState{component: c, depth: depth, outer: outer}
	// Sections can repeat and interleave. The state keeps names and types
	// visible across all sections in this component, in declaration order.
	for offset < len(buf) {
		budget.sections++
		if budget.sections > limits.MaxSections {
			return nil, fmt.Errorf("component section limit exceeded: more than %d section(s)", limits.MaxSections)
		}
		id, size, start, end, err := readSection(buf, offset)
		if err != nil {
			return nil, err
		}
		if id == 4 { // Component section contains a complete nested binary.
			nested, err := decodeComponent(buf[start:end], limits, budget, depth+1, state.snapshot())
			if err != nil {
				return nil, fmt.Errorf("nested component[%d]: %w", len(c.NestedComponents), err)
			}
			c.NestedComponents = append(c.NestedComponents, nested)
			c.hasNestedStart = c.hasNestedStart || nested.HasStart()
			c.componentSpace = append(c.componentSpace, componentSpaceEntry{kind: componentFromDefinition, index: uint32(len(c.NestedComponents) - 1)})
			state.componentCount++
			offset = end
			continue
		}
		// A decoder can only read the bytes inside its own section.
		offset, err = state.decodeSection(buf[:end], id, size, start)
		if err != nil {
			return nil, err
		}
	}

	for index, used := range state.usedValues {
		if !used {
			return nil, fmt.Errorf("component value %d was not consumed", index)
		}
	}
	if err := validateComponentInstantiationTypes(c); err != nil {
		return nil, err
	}
	if err := validateAnnotatedBindings(c); err != nil {
		return nil, err
	}
	c.Decoded = true
	c.Bytes = buf
	for index, canon := range c.Canons {
		if err := validateCanonicalABI(c, canon); err != nil {
			return nil, fmt.Errorf("canonical section: canonical[%d]: %w", index, err)
		}
	}
	if err := validateAliasExports(c); err != nil {
		return nil, err
	}
	if err := validateCoreModuleArguments(c); err != nil {
		return nil, err
	}
	if err := validateCoreInstanceArguments(c); err != nil {
		return nil, err
	}
	if err := validateCoreTags(c); err != nil {
		return nil, err
	}
	if err := validateExternalVisibility(c); err != nil {
		return nil, err
	}
	// Core declarations are only needed for the decode-time checks above.
	// Execution reads the original module bytes by offset.
	for i := range c.CoreModules {
		c.CoreModules[i].decoded = nil
	}
	return c, nil
}

type componentDecodeState struct {
	component                *Component
	importNames, exportNames externNameSet
	borrowFreeTypes          map[uint32]struct{}
	usedValues               []bool
	aliasedValues            map[string]struct{}
	depth                    uint32
	componentCount           uint32
	coreInstanceCount        uint32
	coreTableCount           uint32
	coreMemoryCount          uint32
	coreGlobalCount          uint32
	coreTagCount             uint32
	outer                    *componentOuterScope
}

type componentOuterScope struct {
	component                       *Component
	typeCount, coreTypeCount        uint32
	coreModuleCount, componentCount uint32
	parent                          *componentOuterScope
}

func (s *componentDecodeState) snapshot() *componentOuterScope {
	return &componentOuterScope{
		component: s.component, typeCount: uint32(len(s.component.TypeSpace)),
		coreTypeCount:   uint32(len(s.component.coreTypeSpace)),
		coreModuleCount: uint32(len(s.component.CoreModuleSpace)),
		componentCount:  s.componentCount, parent: s.outer,
	}
}

func (s *componentDecodeState) currentTypeScope() *componentTypeScope {
	scope := &componentTypeScope{
		types:  visibleTypeDescriptorsLimit(s.component, uint32(len(s.component.TypeSpace))),
		parent: outerComponentTypeScope(s.outer), componentBoundary: s.outer != nil,
	}
	for index := range scope.types {
		typeIndex := uint32(index)
		if s.component.typeIndexExternallyVisible(typeIndex, true, 0) {
			scope.markVisible(typeIndex, true)
		} else if s.component.typeIndexExternallyVisible(typeIndex, false, 0) {
			scope.markVisible(typeIndex, false)
		}
	}
	return scope
}

func outerComponentTypeScope(scope *componentOuterScope) *componentTypeScope {
	if scope == nil {
		return nil
	}
	return &componentTypeScope{
		types:  visibleTypeDescriptorsLimit(scope.component, scope.typeCount),
		parent: outerComponentTypeScope(scope.parent), componentBoundary: scope.parent != nil,
	}
}

// Keep section decoding's temporaries off the stack while decoding children.
//
//go:noinline
func (state *componentDecodeState) decodeSection(sectionBuf []byte, sectionID byte, sectionSize uint32, sectionStart int) (int, error) {
	c := state.component
	offset := sectionStart
	switch sectionID {
	case 0: // Custom
		// The payload is opaque after its required UTF-8 name.
		if _, _, err := readLabel(sectionBuf, offset); err != nil {
			return 0, fmt.Errorf("custom section name: %w", err)
		}
		c.RawSections = append(c.RawSections, RawSection{ID: sectionID, Size: sectionSize})
		offset = sectionStart + int(sectionSize)

	case 1: // Core Module section
		newOffset, module, err := decodeCoreModuleSection(sectionBuf, offset, sectionStart, sectionSize)
		if err != nil {
			return 0, fmt.Errorf("core module section: %w", err)
		}
		offset = newOffset
		// Record the module's byte range
		c.CoreModules = append(c.CoreModules, CoreModule{
			Offset:  sectionStart,
			Size:    int(sectionSize),
			decoded: module,
		})
		c.CoreModuleSpace = append(c.CoreModuleSpace, CoreModuleSpaceEntry{Kind: CoreModuleFromDefinition, Index: uint32(len(c.CoreModules) - 1)})

	case 2: // Core Instance section
		coreInstances, newOffset, err := decodeCoreInstanceSection(sectionBuf, offset, sectionSize)
		if err != nil {
			return 0, fmt.Errorf("core instance section: %w", err)
		}
		offset = newOffset
		for j, instance := range coreInstances {
			if err := state.validateCoreInstance(instance); err != nil {
				return 0, fmt.Errorf("core instance section: instance[%d]: %w", j, err)
			}
			c.CoreInstances = append(c.CoreInstances, instance)
			c.coreInstanceSpace = append(c.coreInstanceSpace, coreInstanceSpaceEntry{kind: coreInstanceFromDefinition, index: uint32(len(c.CoreInstances) - 1)})
			state.coreInstanceCount++
		}

	case 3: // Core Type section
		coreTypes, newOffset, err := decodeCoreTypeSection(sectionBuf, offset, sectionSize, uint32(len(c.coreTypeSpace)))
		if err != nil {
			return 0, fmt.Errorf("core type section: %w", err)
		}
		offset = newOffset
		c.CoreTypes = append(c.CoreTypes, coreTypes...)
		for _, coreType := range coreTypes {
			base := len(c.coreTypeSpace)
			c.coreTypeSpace = append(c.coreTypeSpace, coreType.Kinds...)
			for range coreType.Kinds {
				c.coreModuleTypeSpace = append(c.coreModuleTypeSpace, nil)
			}
			if coreType.Module != nil {
				c.coreModuleTypeSpace[base] = coreType.Module
			}
		}

	case 5: // Instance section
		instances, newOffset, err := decodeInstanceSection(sectionBuf, offset, sectionSize)
		if err != nil {
			return 0, fmt.Errorf("instance section: %w", err)
		}
		offset = newOffset
		instanceBase := uint32(len(c.Instances))
		// Every instance definition occupies the next index in the
		// component's instance index space, interleaved with instance
		// imports, instance aliases and (critically) instance exports --
		// see componentinstancespace.go.
		for j := range instances {
			if err := state.validateComponentInstance(instances[j]); err != nil {
				return 0, fmt.Errorf("instance section: instance[%d]: %w", j, err)
			}
			if err := state.consumeInstanceValues(instances[j]); err != nil {
				return 0, fmt.Errorf("instance section: instance[%d]: %w", j, err)
			}
			instances[j].CoreInstanceCount = len(c.CoreInstances)
			c.Instances = append(c.Instances, instances[j])
			c.ComponentInstanceSpace = append(c.ComponentInstanceSpace, ComponentInstanceSpaceEntry{Kind: ComponentInstanceFromDefinition, Instance: instanceBase + uint32(j)})
		}

	case 6: // Alias section
		aliases, newOffset, err := decodeAliasSection(sectionBuf, offset, sectionSize)
		if err != nil {
			return 0, fmt.Errorf("alias section: %w", err)
		}
		offset = newOffset
		aliasBase := uint32(len(c.Aliases))
		c.Aliases = append(c.Aliases, aliases...)
		for j, al := range aliases {
			var typeDepth uint8
			if al.TargetKind == 0x02 && al.OuterCount > state.depth {
				return 0, fmt.Errorf("alias section: alias[%d]: invalid outer alias count %d", j, al.OuterCount)
			}
			if al.TargetKind == 0x02 && al.OuterCount > 0 {
				scope := state.outer
				for hop := uint32(1); hop < al.OuterCount && scope != nil; hop++ {
					scope = scope.parent
				}
				if scope == nil {
					return 0, fmt.Errorf("alias section: alias[%d]: invalid outer alias count %d", j, al.OuterCount)
				}
				limit := scope.aliasIndexLimit(al)
				if uint64(al.OuterIndex) >= uint64(limit) {
					return 0, fmt.Errorf("alias section: alias[%d]: outer index %d out of bounds", j, al.OuterIndex)
				}
				if al.Sort == 0x03 {
					if componentTypeReferencesResource(scope.component, al.OuterIndex, scope.typeCount) {
						return 0, fmt.Errorf("alias section: alias[%d]: outer type transitively refers to resources", j)
					}
					typeDepth = scope.component.TypeSpace[al.OuterIndex].depth
				}
			}
			if al.TargetKind == 0x02 && al.OuterCount == 0 {
				var count int
				switch {
				case al.Sort == 0x03:
					count = len(c.TypeSpace)
				case al.Sort == 0x00 && al.CoreSort == 0x10:
					count = len(c.coreTypeSpace)
				case al.Sort == 0x00 && al.CoreSort == 0x11:
					count = len(c.CoreModuleSpace)
				case al.Sort == 0x04:
					count = int(state.componentCount)
				default:
					count = -1
				}
				if count >= 0 && uint64(al.OuterIndex) >= uint64(count) {
					return 0, fmt.Errorf("alias section: alias[%d]: outer index %d out of bounds", j, al.OuterIndex)
				}
				if al.Sort == 0x03 {
					typeDepth = c.TypeSpace[al.OuterIndex].depth
				}
			}
			if al.Sort == 0x00 && al.CoreSort == 0x11 {
				c.CoreModuleSpace = append(c.CoreModuleSpace, CoreModuleSpaceEntry{Kind: CoreModuleFromAlias, Index: aliasBase + uint32(j)})
			}
			if al.Sort == 0x00 && al.CoreSort == 0x10 {
				c.coreTypeSpace = append(c.coreTypeSpace, 0)
				c.coreModuleTypeSpace = append(c.coreModuleTypeSpace, nil)
			}
			// Type-sort aliases (sort 0x03) occupy the next index in the
			// component's full type index space, interleaved with
			// type-section deftypes and imported types -- see typespace.go.
			if al.Sort == 0x03 {
				c.TypeSpace = append(c.TypeSpace, TypeSpaceEntry{Kind: TypeSpaceAlias, Alias: aliasBase + uint32(j), depth: typeDepth})
			}
			// A core-level func alias (sort 0x00 core, core:sort 0x00
			// func) occupies the next index in the component's core func
			// index space, interleaved with canon-produced core funcs --
			// see corefuncspace.go.
			if al.Sort == 0x00 && al.CoreSort == 0x00 {
				c.CoreFuncSpace = append(c.CoreFuncSpace, CoreFuncSpaceEntry{Kind: CoreFuncFromAlias, Alias: aliasBase + uint32(j)})
			}
			// A component-level func alias (sort 0x01) occupies the next
			// index in the component func index space -- see
			// componentfuncspace.go.
			if al.Sort == 0x01 {
				c.ComponentFuncSpace = append(c.ComponentFuncSpace, ComponentFuncSpaceEntry{Kind: ComponentFuncFromAlias, Alias: aliasBase + uint32(j)})
			}
			// A component-level instance alias (sort 0x05) occupies the
			// next index in the component instance index space -- see
			// componentinstancespace.go.
			if al.Sort == 0x05 {
				c.ComponentInstanceSpace = append(c.ComponentInstanceSpace, ComponentInstanceSpaceEntry{Kind: ComponentInstanceFromAlias, Alias: aliasBase + uint32(j)})
			}
			if al.Sort == 0x02 {
				if err := state.recordValueAlias(al); err != nil {
					return 0, fmt.Errorf("alias section: alias[%d]: %w", j, err)
				}
			}
			if al.Sort == 0x04 {
				c.componentSpace = append(c.componentSpace, componentSpaceEntry{kind: componentFromAlias, index: aliasBase + uint32(j)})
				state.componentCount++
			}
			if al.Sort == 0x00 {
				if al.CoreSort == 0x12 {
					c.coreInstanceSpace = append(c.coreInstanceSpace, coreInstanceSpaceEntry{kind: coreInstanceFromAlias, index: aliasBase + uint32(j)})
				}
				state.addCoreSort(al.CoreSort)
			}
		}

	case 7: // Type section
		types, newOffset, err := decodeTypeSection(sectionBuf, offset, sectionSize, c.coreTypeSpace, c.coreModuleTypeSpace, state.currentTypeScope())
		if err != nil {
			return 0, fmt.Errorf("type section: %w", err)
		}
		offset = newOffset
		base := uint32(len(c.Types))
		for j := range types {
			types[j].Index = base + uint32(j)
		}
		c.Types = append(c.Types, types...)
		for j, typ := range types {
			typeDepth, err := validateValueTypeRefs(c, typ.Descriptor)
			if err != nil {
				return 0, fmt.Errorf("type section: type[%d]: %w", j, err)
			}
			if err := validateResourceType(c, typ.Descriptor, &state.borrowFreeTypes); err != nil {
				return 0, fmt.Errorf("type section: type[%d]: %w", j, err)
			}
			// Every type-section deftype occupies the next index in the
			// full type index space -- see typespace.go.
			c.TypeSpace = append(c.TypeSpace, TypeSpaceEntry{Kind: TypeSpaceDef, Def: base + uint32(j), depth: typeDepth})
		}

	case 8: // Canonical section
		canons, newOffset, err := decodeCanonSection(sectionBuf, offset, sectionSize)
		if err != nil {
			return 0, fmt.Errorf("canon section: %w", err)
		}
		offset = newOffset
		canonBase := uint32(len(c.Canons))
		c.Canons = append(c.Canons, canons...)
		// Every canon EXCEPT lift produces a new core func (lower, the
		// three resource canons, and every async builtin: task.*,
		// subtask.*, context.get/set, stream.*, future.*, error-context.*,
		// waitable*, backpressure.*), occupying the next index in the
		// component's core func index space, interleaved with core-level
		// func aliases -- see corefuncspace.go. Only lift produces a new
		// COMPONENT func instead (componentfuncspace.go).
		for j, cn := range canons {
			if err := validateCanonicalOptions(cn); err != nil {
				return 0, fmt.Errorf("canon section: canon[%d]: %w", j, err)
			}
			if err := validateCanonIndex(c, cn); err != nil {
				return 0, fmt.Errorf("canon section: canon[%d]: %w", j, err)
			}
			if err := validateCanonicalABI(c, cn); err != nil {
				return 0, fmt.Errorf("canon section: canon[%d]: %w", j, err)
			}
			if err := c.ValidateAsyncCanon(cn, nil); err != nil {
				return 0, fmt.Errorf("canon section: canon[%d]: %w", j, err)
			}
			if cn.Kind == CanonKindLift {
				c.ComponentFuncSpace = append(c.ComponentFuncSpace, ComponentFuncSpaceEntry{Kind: ComponentFuncFromCanonLift, Canon: canonBase + uint32(j)})
			} else {
				c.CoreFuncSpace = append(c.CoreFuncSpace, CoreFuncSpaceEntry{Kind: CoreFuncFromCanon, Canon: canonBase + uint32(j)})
			}
		}

	case 9: // Start section
		if c.Start != nil {
			return 0, fmt.Errorf("start section: duplicate start section")
		}
		start, newOffset, err := decodeStartSection(sectionBuf, offset, sectionSize)
		if err != nil {
			return 0, fmt.Errorf("start section: %w", err)
		}
		if uint64(start.FuncIdx) >= uint64(len(c.ComponentFuncSpace)) {
			return 0, fmt.Errorf("start section: function index %d is not defined before the start", start.FuncIdx)
		}
		if err := state.recordStartValues(start); err != nil {
			return 0, fmt.Errorf("start section: %w", err)
		}
		offset = newOffset
		start.CoreInstanceCount = len(c.CoreInstances)
		start.InstanceCount = len(c.Instances)
		c.Start = start

	case 10: // Import section
		imports, newOffset, err := decodeImportSection(sectionBuf, offset, sectionSize)
		if err != nil {
			return 0, fmt.Errorf("import section: %w", err)
		}
		offset = newOffset
		importBase := uint32(len(c.Imports))
		c.Imports = append(c.Imports, imports...)
		// An import whose externdesc names a type (0x03) occupies the
		// next index in the component's full type index space -- see
		// typespace.go. Its structural definition is not decoded (see
		// ResolveType), but its position in the space must still be
		// accounted for so later deftypes/aliases get the right index.
		for j, im := range imports {
			if err := state.importNames.add("import", im.Name); err != nil {
				return 0, err
			}
			if err := validateImportIndex(c, im); err != nil {
				return 0, fmt.Errorf("import %q: %w", im.Name, err)
			}
			if im.ExternType == 0x02 {
				if _, err := validateValueTypeRefs(c, ListDesc{Element: *im.ValueType}); err != nil {
					return 0, fmt.Errorf("import %q: %w", im.Name, err)
				}
				c.Imports[importBase+uint32(j)].ValueIndex = state.addValue(*im.ValueType, false)
			}
			if im.ExternType == 0x03 {
				entry := TypeSpaceEntry{Kind: TypeSpaceImport, Import: importBase + uint32(j)}
				if im.TypeEqBound {
					entry.depth = c.TypeSpace[im.TypeEqIndex].depth
				}
				c.TypeSpace = append(c.TypeSpace, entry)
			}
			if im.ExternType == 0x00 {
				c.CoreModuleSpace = append(c.CoreModuleSpace, CoreModuleSpaceEntry{Kind: CoreModuleFromImport, Index: importBase + uint32(j)})
				if int(im.ExternIndex) >= len(c.coreTypeSpace) {
					return 0, fmt.Errorf("import %q: core type index %d out of bounds", im.Name, im.ExternIndex)
				}
				if kind := c.coreTypeSpace[im.ExternIndex]; kind != 0 && kind != CoreTypeModule {
					return 0, fmt.Errorf("import %q: core type index %d is not a module type", im.Name, im.ExternIndex)
				}
			}
			// A func import (sort func 0x01) occupies the next index in the
			// component func index space -- see componentfuncspace.go.
			if im.ExternType == 0x01 {
				c.ComponentFuncSpace = append(c.ComponentFuncSpace, ComponentFuncSpaceEntry{Kind: ComponentFuncFromImport, Import: importBase + uint32(j)})
			}
			// An instance import (sort instance 0x05) occupies the next
			// index in the component instance index space -- see
			// componentinstancespace.go.
			if im.ExternType == 0x05 {
				c.ComponentInstanceSpace = append(c.ComponentInstanceSpace, ComponentInstanceSpaceEntry{Kind: ComponentInstanceFromImport, Import: importBase + uint32(j)})
			}
			if im.ExternType == 0x04 {
				c.componentSpace = append(c.componentSpace, componentSpaceEntry{kind: componentFromImport, index: importBase + uint32(j)})
				state.componentCount++
			}
		}

	case 11: // Export section
		exports, newOffset, err := decodeExportSection(sectionBuf, offset, sectionSize)
		if err != nil {
			return 0, fmt.Errorf("export section: %w", err)
		}
		offset = newOffset
		exportBase := uint32(len(c.Exports))
		c.Exports = append(c.Exports, exports...)
		// Exporting a func (sort func 0x01) creates a new component func
		// index aliasing the exported func -- see componentfuncspace.go.
		for j, ex := range exports {
			if err := state.exportNames.add("export", ex.Name); err != nil {
				return 0, err
			}
			if err := validateExportIndex(c, ex); err != nil {
				return 0, fmt.Errorf("export %q: %w", ex.Name, err)
			}
			switch ex.ExternType {
			case 0x00:
				if ex.CoreSort == 0x11 {
					c.CoreModuleSpace = append(c.CoreModuleSpace, CoreModuleSpaceEntry{Kind: CoreModuleFromExport, Index: exportBase + uint32(j)})
				}
				if ex.CoreSort == 0x12 {
					c.coreInstanceSpace = append(c.coreInstanceSpace, coreInstanceSpaceEntry{kind: coreInstanceFromExport, index: exportBase + uint32(j)})
					state.coreInstanceCount++
				}
			case 0x01: // func export: introduces a component func index
				c.ComponentFuncSpace = append(c.ComponentFuncSpace, ComponentFuncSpaceEntry{Kind: ComponentFuncFromExport, Export: exportBase + uint32(j)})
			case 0x02:
				if err := state.useValue(ex.ExternIndex); err != nil {
					return 0, fmt.Errorf("export %q: %w", ex.Name, err)
				}
				state.addValue(c.ValueSpace[ex.ExternIndex], true)
			case 0x03: // type export: introduces a type index aliasing the
				// exported type ("export introduces an alias").
				c.TypeSpace = append(c.TypeSpace, TypeSpaceEntry{Kind: TypeSpaceExport, Export: exportBase + uint32(j), depth: c.TypeSpace[ex.ExternIndex].depth})
			case 0x05: // instance export: introduces an instance index
				// aliasing the exported instance, shifting every LATER
				// instance definition -- see componentinstancespace.go.
				c.ComponentInstanceSpace = append(c.ComponentInstanceSpace, ComponentInstanceSpaceEntry{Kind: ComponentInstanceFromExport, Export: exportBase + uint32(j)})
			case 0x04: // component export: introduces a component index alias
				c.componentSpace = append(c.componentSpace, componentSpaceEntry{kind: componentFromExport, index: exportBase + uint32(j)})
				state.componentCount++
			}
		}

	case 12: // Value section is a post-0.2 gated feature.
		return 0, fmt.Errorf("section %s: %w", sectionIDName(sectionID), ErrUnsupportedSection)

	default:
		return 0, fmt.Errorf("section id %#x: %w", sectionID, ErrInvalidSectionID)
	}

	if bytesRead := offset - sectionStart; int(sectionSize) != bytesRead {
		return 0, fmt.Errorf("section %s: expected %d bytes but read %d", sectionIDName(sectionID), sectionSize, bytesRead)
	}
	return offset, nil
}

func (s *componentOuterScope) aliasIndexLimit(alias AliasDef) uint32 {
	switch {
	case alias.Sort == 0x03:
		return s.typeCount
	case alias.Sort == 0x00 && alias.CoreSort == 0x10:
		return s.coreTypeCount
	case alias.Sort == 0x00 && alias.CoreSort == 0x11:
		return s.coreModuleCount
	case alias.Sort == 0x04:
		return s.componentCount
	default:
		return 0
	}
}

func decodeCoreTypeSection(buf []byte, offset int, sectionSize, indexBase uint32) ([]CoreType, int, error) {
	sectionStart := offset
	count, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("read count: %w", err)
	}
	offset = next
	types := make([]CoreType, count)
	nextIndex := indexBase
	for i := range count {
		start := offset
		if start >= len(buf) {
			return nil, start, ErrTruncatedBinary
		}
		var kinds []CoreTypeKind
		var module *CoreModuleType
		offset, kinds, module, err = readComponentCoretypeDef(buf, start)
		if err != nil {
			return nil, offset, fmt.Errorf("core type[%d]: %w", i, err)
		}
		if len(kinds) == 0 {
			return nil, offset, fmt.Errorf("core type[%d]: empty recursive type", i)
		}
		types[i] = CoreType{Index: nextIndex, Kind: kinds[0], Kinds: kinds, Module: module, Offset: start, Size: offset - start}
		nextIndex += uint32(len(kinds))
	}
	if bytesRead := offset - sectionStart; bytesRead > int(sectionSize) {
		return nil, offset, fmt.Errorf("read %d bytes but section is only %d", bytesRead, sectionSize)
	}
	return types, offset, nil
}

// decodeTypeSection decodes the type section (section id 7): vec(deftype).
// Each entry is walked structurally so following sections stay byte-aligned;
// the type's kind is recorded for the dump.
func decodeTypeSection(buf []byte, offset int, sectionSize uint32, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType, typeScope *componentTypeScope) ([]Type, int, error) {
	sectionStart := offset

	count, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("read count: %w", err)
	}
	offset = next

	types := make([]Type, count)
	for i := range count {
		// Single walk: the descriptor is the source of truth, and its Kind()
		// method derives the human-readable kind string.
		desc, newOffset, err := readDeftypeDescTypeScope(buf, offset, outerCoreTypes, outerCoreModules, typeScope)
		if err != nil {
			return nil, newOffset, fmt.Errorf("type[%d]: %w", i, err)
		}
		offset = newOffset
		types[i] = Type{Index: i, Kind: desc.Kind(), Descriptor: desc}
		typeScope.appendType(desc, ^uint32(0))
	}

	if bytesRead := offset - sectionStart; bytesRead > int(sectionSize) {
		return nil, offset, fmt.Errorf("type section: read %d bytes but section is only %d", bytesRead, sectionSize)
	}
	return types, offset, nil
}

func visibleTypeDescriptors(c *Component) []TypeDesc {
	return visibleTypeDescriptorsLimit(c, uint32(len(c.TypeSpace)))
}

func visibleTypeDescriptorsLimit(c *Component, limit uint32) []TypeDesc {
	if uint64(limit) > uint64(len(c.TypeSpace)) {
		limit = uint32(len(c.TypeSpace))
	}
	visible := make([]TypeDesc, limit)
	for index := range visible {
		desc, err := c.ResolveType(uint32(index))
		if err == nil {
			visible[index] = desc
			continue
		}
		entry := c.TypeSpace[index]
		if entry.Kind == TypeSpaceImport && uint64(entry.Import) < uint64(len(c.Imports)) {
			im := c.Imports[entry.Import]
			if !im.TypeEqBound {
				visible[index] = ResourceDesc{Rep: TypeRef{Primitive: "s32"}}
			}
		}
	}
	return visible
}

// decodeImportSection decodes the import section (section id 10): vec(import),
// where import = externname externdesc.
func decodeImportSection(buf []byte, offset int, sectionSize uint32) ([]Import, int, error) {
	sectionStart := offset

	count, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("read count: %w", err)
	}
	offset = next

	imports := make([]Import, count)
	for i := range count {
		name, attributes, off, err := readNameAttributes(buf, offset)
		if err != nil {
			return nil, off, fmt.Errorf("import[%d] name: %w", i, err)
		}
		if off < len(buf) && buf[off] == 0x02 {
			ref, next, err := readValTypeRef(buf, off+1)
			if err != nil {
				return nil, next, fmt.Errorf("import[%d] value type: %w", i, err)
			}
			if err := validateNameAttributes(name, attributes, 0x02); err != nil {
				return nil, next, fmt.Errorf("import %q: %w", name, err)
			}
			imports[i] = Import{Name: name, NameAttributes: attributes, ExternType: 0x02, ValueType: &ref}
			offset = next
			continue
		}
		sort, eqIdx, hasEq, off2, err := readExterndesc(buf, off)
		if err != nil {
			return nil, off2, fmt.Errorf("import[%d] externdesc: %w", i, err)
		}
		offset = off2
		if err := validateNameAttributes(name, attributes, sort); err != nil {
			return nil, off2, fmt.Errorf("import %q: %w", name, err)
		}
		imports[i] = Import{Name: name, NameAttributes: attributes, ExternType: sort}
		switch {
		case sort == 0x03 && hasEq: // type import with an `eq N` bound
			imports[i].TypeEqIndex = eqIdx
			imports[i].TypeEqBound = true
		case hasEq: // a function, component, or instance type index
			imports[i].ExternIndex = eqIdx
		}
	}

	if bytesRead := offset - sectionStart; bytesRead > int(sectionSize) {
		return nil, offset, fmt.Errorf("import section: read %d bytes but section is only %d", bytesRead, sectionSize)
	}
	return imports, offset, nil
}

// decodeExportSection decodes the export section (section id 11): vec(export),
// where export = externname sortidx opt(externdesc). The optional ascribed
// externdesc is not decoded in M1; the per-section size check catches any
// export that carries one.
func decodeExportSection(buf []byte, offset int, sectionSize uint32) ([]Export, int, error) {
	sectionStart := offset

	count, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("read count: %w", err)
	}
	offset = next

	exports := make([]Export, count)
	for i := range count {
		name, attributes, off, err := readNameAttributes(buf, offset)
		if err != nil {
			return nil, off, fmt.Errorf("export[%d] name: %w", i, err)
		}
		sort, coreSort, idx, off2, err := readSortidxFull(buf, off)
		if err != nil {
			return nil, off2, fmt.Errorf("export[%d] sortidx: %w", i, err)
		}
		// Optional ascribed type: 0x00 (none) or 0x01 externdesc.
		if off2 >= len(buf) {
			return nil, off2, ErrTruncatedBinary
		}
		hasType := buf[off2]
		off2++
		var ascribed bool
		var ascribedSort byte
		var ascribedIndex uint32
		var ascribedBound bool
		var ascribedValueType *TypeRef
		switch hasType {
		case 0x00:
			// no ascribed type
		case 0x01:
			ascribed = true
			if off2 < len(buf) && buf[off2] == 0x02 {
				ascribedSort = 0x02
				ref, next, valueErr := readValTypeRef(buf, off2+1)
				if valueErr != nil {
					return nil, next, fmt.Errorf("export[%d] ascribed value type: %w", i, valueErr)
				}
				ascribedValueType, off2 = &ref, next
			} else if ascribedSort, ascribedIndex, ascribedBound, off2, err = readExterndesc(buf, off2); err != nil {
				return nil, off2, fmt.Errorf("export[%d] ascribed type: %w", i, err)
			}
		default:
			return nil, off2, fmt.Errorf("export[%d]: invalid type-ascription tag %#x", i, hasType)
		}
		offset = off2
		if err := validateNameAttributes(name, attributes, sort); err != nil {
			return nil, off2, fmt.Errorf("export %q: %w", name, err)
		}
		exports[i] = Export{
			Name: name, NameAttributes: attributes, ExternType: sort, CoreSort: coreSort, ExternIndex: idx,
			Ascribed: ascribed, AscribedExternType: ascribedSort, AscribedTypeIndex: ascribedIndex, AscribedTypeBound: ascribedBound, AscribedValueType: ascribedValueType,
		}
	}

	if bytesRead := offset - sectionStart; bytesRead > int(sectionSize) {
		return nil, offset, fmt.Errorf("export section: read %d bytes but section is only %d", bytesRead, sectionSize)
	}
	return exports, offset, nil
}

// readSortidx consumes a sortidx: a sort byte (core sort 0x00 carries an extra
// core-sort byte) followed by a u32 index.
func readSortidx(buf []byte, off int) (sort byte, idx uint32, _ int, err error) {
	sort, _, idx, next, err := readSortidxFull(buf, off)
	return sort, idx, next, err
}

func readSortidxFull(buf []byte, off int) (sort, coreSort byte, idx uint32, _ int, err error) {
	if off >= len(buf) {
		return 0, 0, 0, off, ErrTruncatedBinary
	}
	sort = buf[off]
	off++
	if sort > 0x05 {
		return sort, 0, 0, off, fmt.Errorf("invalid component sort %#x", sort)
	}
	if sort == 0x00 { // core sort: one more discriminator byte
		if off >= len(buf) {
			return sort, 0, 0, off, ErrTruncatedBinary
		}
		coreSort = buf[off]
		off++
		switch coreSort {
		case 0x00, 0x01, 0x02, 0x03, 0x04, 0x10, 0x11, 0x12:
		default:
			return sort, coreSort, 0, off, fmt.Errorf("invalid core sort %#x", coreSort)
		}
	}
	idx, n, err := leb128.LoadUint32(buf[off:])
	if err != nil {
		return sort, coreSort, 0, off, err
	}
	return sort, coreSort, idx, off + int(n), nil
}

// decodeCoreModuleSection decodes and validates an embedded core module.
func decodeCoreModuleSection(buf []byte, offset int, sectionStart int, sectionSize uint32) (int, *corewasm.Module, error) {
	end := offset + int(sectionSize)
	if offset != sectionStart || end < offset || end > len(buf) {
		return offset, nil, ErrTruncatedBinary
	}
	// Validate the embedded module without copying raw custom payloads.
	// Host feature policy remains an instantiation concern.
	features := corewasm.ValidationFeatures{MultiMemory: true}
	module, err := corewasm.DecodeModuleForLinkValidation(buf[offset:end], features)
	if err != nil {
		return offset, nil, err
	}
	type importName struct{ module, name string }
	imports := make(map[importName]struct{}, len(module.Imports))
	for _, im := range module.Imports {
		key := importName{module: im.Module, name: im.Name}
		if _, duplicate := imports[key]; duplicate {
			return offset, nil, fmt.Errorf("duplicate core import name %q", im.Module+":"+im.Name)
		}
		imports[key] = struct{}{}
	}
	return end, module, nil
}

// decodeCoreInstanceSection decodes the core instance section (section 2).
// Section 2 contains vec(core:instance).
func decodeCoreInstanceSection(buf []byte, offset int, sectionSize uint32) ([]CoreInstance, int, error) {
	sectionStart := offset

	count, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("read count: %w", err)
	}
	offset = next

	instances := make([]CoreInstance, count)
	for i := range count {
		if offset >= len(buf) {
			return nil, offset, ErrTruncatedBinary
		}
		kind := buf[offset]
		offset++

		var instance CoreInstance
		instance.Kind = kind

		switch kind {
		case 0x00: // instantiate: moduleidx vec(core:instantiatearg)
			moduleIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("instance[%d] module index: %w", i, err)
			}
			offset += int(n)
			instance.ModuleIdx = moduleIdx

			// Read args: vec(core:instantiatearg)
			argCount, next, err := readBoundedVecCount(buf, offset, 1)
			if err != nil {
				return nil, offset, fmt.Errorf("instance[%d] arg count: %w", i, err)
			}
			offset = next

			args := make([]CoreInstantiateArg, argCount)
			argNames := exactNames(argCount)
			for j := range argCount {
				// A core instantiate-arg name is a plain core:name (label),
				// not an externname; see the core inline-export note above.
				name, off, err := readLabel(buf, offset)
				if err != nil {
					return nil, off, fmt.Errorf("instance[%d] arg[%d] name: %w", i, j, err)
				}
				if !argNames.add(name) {
					return nil, off, fmt.Errorf("core instance[%d]: duplicate argument name %q", i, name)
				}
				offset = off

				// Each arg has a 0x12 prefix byte (the instance sort)
				if offset >= len(buf) || buf[offset] != 0x12 {
					return nil, offset, fmt.Errorf("instance[%d] arg[%d]: expected 0x12 prefix", i, j)
				}
				offset++

				instanceIdx, n, err := leb128.LoadUint32(buf[offset:])
				if err != nil {
					return nil, offset, fmt.Errorf("instance[%d] arg[%d] instance index: %w", i, j, err)
				}
				offset += int(n)

				args[j] = CoreInstantiateArg{Name: name, InstanceIdx: instanceIdx}
			}
			instance.Args = args

		case 0x01: // inline exports: vec(core:inlineexport)
			exportCount, next, err := readBoundedVecCount(buf, offset, 1)
			if err != nil {
				return nil, offset, fmt.Errorf("instance[%d] export count: %w", i, err)
			}
			offset = next

			exports := make([]CoreInlineExport, exportCount)
			exportNames := exactNames(exportCount)
			for j := range exportCount {
				// A core inline-export name is a plain core:name (label), not
				// an import/export externname (which carries a 0x00/0x01 kind
				// byte). Using readExternName here mis-reads the label's length
				// prefix as a kind byte and rejects the whole section.
				name, off, err := readLabel(buf, offset)
				if err != nil {
					return nil, off, fmt.Errorf("instance[%d] export[%d] name: %w", i, j, err)
				}
				if !exportNames.add(name) {
					return nil, off, fmt.Errorf("core instance[%d]: duplicate export name %q", i, name)
				}
				offset = off

				// A core inline export carries a core:sortidx: a single
				// core:sort byte (0x00 func, 0x01 table, 0x02 memory, 0x03
				// global, ...) followed by a u32 index. This is NOT the
				// component-level sortidx that readSortidx parses (which
				// prefixes the core sort with a 0x00 discriminator); using
				// readSortidx here over-reads the section by one byte.
				if offset >= len(buf) {
					return nil, offset, ErrTruncatedBinary
				}
				coreSort := buf[offset]
				offset++
				idx, n, err := leb128.LoadUint32(buf[offset:])
				if err != nil {
					return nil, offset, fmt.Errorf("instance[%d] export[%d] index: %w", i, j, err)
				}
				offset += int(n)

				exports[j] = CoreInlineExport{Name: name, Sort: coreSort, CoreSortIdx: idx}
			}
			instance.Exports = exports

		default:
			return nil, offset, fmt.Errorf("instance[%d]: invalid kind %#x", i, kind)
		}

		instances[i] = instance
	}

	if bytesRead := offset - sectionStart; bytesRead > int(sectionSize) {
		return nil, offset, fmt.Errorf("core instance section: read %d bytes but section is only %d", bytesRead, sectionSize)
	}
	return instances, offset, nil
}

// decodeInstanceSection decodes the instance section (section 5).
// Section 5 contains vec(instance).
func decodeInstanceSection(buf []byte, offset int, sectionSize uint32) ([]Instance, int, error) {
	sectionStart := offset

	count, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("read count: %w", err)
	}
	offset = next

	instances := make([]Instance, count)
	for i := range count {
		if offset >= len(buf) {
			return nil, offset, ErrTruncatedBinary
		}
		kind := buf[offset]
		offset++

		var instance Instance
		instance.Kind = kind

		switch kind {
		case 0x00: // instantiate: componentidx vec(instantiatearg)
			componentIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("instance[%d] component index: %w", i, err)
			}
			offset += int(n)
			instance.ComponentIdx = componentIdx

			// Read args: vec(instantiatearg)
			argCount, next, err := readBoundedVecCount(buf, offset, 1)
			if err != nil {
				return nil, offset, fmt.Errorf("instance[%d] arg count: %w", i, err)
			}
			offset = next

			args := make([]InstantiateArg, argCount)
			argNames := exactNames(argCount)
			for j := range argCount {
				// A component instantiate-arg name is `instantiatearg ::= n:<name>
				// si:<sortidx>` where `name ::= n:<core:name>` -- i.e. a plain
				// label (len + utf8), NOT an externname (which carries a
				// 0x00/0x01/0x02 kind-byte prefix). Same class of fix as the
				// core:instantiatearg case above; using readExternName here
				// mis-reads the label's length-prefix low byte as a kind byte.
				name, off, err := readLabel(buf, offset)
				if err != nil {
					return nil, off, fmt.Errorf("instance[%d] arg[%d] name: %w", i, j, err)
				}
				if !argNames.add(name) {
					return nil, off, fmt.Errorf("instance[%d]: duplicate argument name %q", i, name)
				}
				offset = off

				sort, coreSort, idx, off, err := readSortidxFull(buf, offset)
				if err != nil {
					return nil, off, fmt.Errorf("instance[%d] arg[%d] sortidx: %w", i, j, err)
				}
				offset = off

				args[j] = InstantiateArg{Name: name, Sort: sort, CoreSort: coreSort, SortIdx: idx}
			}
			instance.Args = args

		case 0x01: // inline exports: vec(inlineexport)
			exportCount, next, err := readBoundedVecCount(buf, offset, 1)
			if err != nil {
				return nil, offset, fmt.Errorf("instance[%d] export count: %w", i, err)
			}
			offset = next

			exports := make([]InlineExport, exportCount)
			var names externNameSet
			for j := range exportCount {
				name, attrs, off, err := readNameAttributes(buf, offset)
				if err != nil {
					return nil, off, fmt.Errorf("instance[%d] export[%d] name: %w", i, j, err)
				}
				offset = off

				sort, coreSort, idx, off, err := readSortidxFull(buf, offset)
				if err != nil {
					return nil, off, fmt.Errorf("instance[%d] export[%d] sortidx: %w", i, j, err)
				}
				if err := validateNameAttributes(name, attrs, sort); err != nil {
					return nil, off, fmt.Errorf("instance[%d] export[%d]: %w", i, j, err)
				}
				if err := names.add("export", name); err != nil {
					return nil, off, err
				}
				offset = off

				exports[j] = InlineExport{Name: name, Sort: sort, CoreSort: coreSort, SortIdx: idx}
			}
			instance.Exports = exports

		default:
			return nil, offset, fmt.Errorf("instance[%d]: invalid kind %#x", i, kind)
		}

		instances[i] = instance
	}

	if bytesRead := offset - sectionStart; bytesRead > int(sectionSize) {
		return nil, offset, fmt.Errorf("instance section: read %d bytes but section is only %d", bytesRead, sectionSize)
	}
	return instances, offset, nil
}

// decodeAliasSection decodes the alias section (section 6).
// Section 6 contains vec(alias).
func decodeAliasSection(buf []byte, offset int, sectionSize uint32) ([]AliasDef, int, error) {
	sectionStart := offset

	count, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("read count: %w", err)
	}
	offset = next

	aliases := make([]AliasDef, count)
	for i := range count {
		if offset >= len(buf) {
			return nil, offset, ErrTruncatedBinary
		}
		sort := buf[offset]
		offset++

		var coreSort byte
		// Handle core sort (0x00 carries a discriminator: func/table/memory/
		// global/tag/type/module/instance) that the instance engine needs to
		// tell a core-func alias apart from a core-memory/table/global alias.
		if sort == 0x00 {
			if offset >= len(buf) {
				return nil, offset, ErrTruncatedBinary
			}
			coreSort = buf[offset]
			offset++
		}

		if offset >= len(buf) {
			return nil, offset, ErrTruncatedBinary
		}
		targetKind := buf[offset]
		offset++

		var alias AliasDef
		alias.Sort = sort
		alias.CoreSort = coreSort
		alias.TargetKind = targetKind

		switch targetKind {
		case 0x00, 0x01: // export or core export
			instanceIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("alias[%d] instance index: %w", i, err)
			}
			offset += int(n)
			alias.InstanceIdx = instanceIdx

			// Alias names are simple labels, not extern names
			name, off, err := readLabel(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("alias[%d] name: %w", i, err)
			}
			offset = off
			alias.Name = name

		case 0x02: // outer
			if sort != 0x03 && sort != 0x04 && !(sort == 0x00 && (coreSort == 0x10 || coreSort == 0x11)) {
				return nil, offset, fmt.Errorf("alias[%d]: sort %#x/%#x is not valid for an outer alias", i, sort, coreSort)
			}
			outerCount, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("alias[%d] outer count: %w", i, err)
			}
			offset += int(n)
			alias.OuterCount = outerCount

			outerIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("alias[%d] outer index: %w", i, err)
			}
			offset += int(n)
			alias.OuterIndex = outerIdx

		default:
			return nil, offset, fmt.Errorf("alias[%d]: invalid target kind %#x", i, targetKind)
		}

		aliases[i] = alias
	}

	if bytesRead := offset - sectionStart; bytesRead > int(sectionSize) {
		return nil, offset, fmt.Errorf("alias section: read %d bytes but section is only %d", bytesRead, sectionSize)
	}
	return aliases, offset, nil
}

// decodeCanonSection decodes the canonical section (section 8).
// Section 8 contains vec(canon).
func decodeCanonSection(buf []byte, offset int, sectionSize uint32) ([]Canon, int, error) {
	sectionStart := offset

	count, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("read count: %w", err)
	}
	offset = next

	canons := make([]Canon, count)
	for i := range count {
		if offset >= len(buf) {
			return nil, offset, ErrTruncatedBinary
		}
		kind := buf[offset]
		offset++

		var canon Canon
		canon.Kind = kind

		switch kind {
		case CanonKindLift: // lift: 0x00 coreidx opts typeidx
			if offset >= len(buf) || buf[offset] != 0x00 {
				return nil, offset, fmt.Errorf("canon[%d]: expected 0x00 prefix for lift", i)
			}
			offset++

			coreFuncIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] core func index: %w", i, err)
			}
			offset += int(n)
			canon.CoreFuncIdx = coreFuncIdx

			// Read opts: vec(canonopt)
			opts, off, err := decodeCanonOpts(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] opts: %w", i, err)
			}
			offset = off
			canon.Opts = opts

			typeIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] type index: %w", i, err)
			}
			offset += int(n)
			canon.TypeIdx = typeIdx

		case CanonKindLower: // lower: 0x01 funcidx opts
			if offset >= len(buf) || buf[offset] != 0x00 {
				return nil, offset, fmt.Errorf("canon[%d]: expected 0x00 prefix for lower", i)
			}
			offset++

			funcIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] func index: %w", i, err)
			}
			offset += int(n)
			canon.FuncIdx = funcIdx

			// Read opts: vec(canonopt)
			opts, off, err := decodeCanonOpts(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] opts: %w", i, err)
			}
			offset = off
			canon.Opts = opts

		case CanonKindResourceNew, CanonKindResourceDrop, CanonKindResourceRep, CanonKindResourceDropAsync: // typeidx
			typeIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] type index: %w", i, err)
			}
			offset += int(n)
			canon.TypeIdx = typeIdx

		// --- Async builtins (Phase 0: decode + typing only, no execution) ---
		// Byte layouts verified against wasm-tools 1.253 `wasm-tools dump` on
		// internal/component/binary/testdata/async/*.wasm.

		case CanonKindTaskCancel, CanonKindSubtaskDrop,
			CanonKindWaitableSetNew, CanonKindWaitableSetDrop, CanonKindWaitableJoin,
			CanonKindBackpressureInc, CanonKindBackpressureDec,
			CanonKindErrorContextDrop:
			// No payload.

		case CanonKindSubtaskCancel: // subtask.cancel: async_:bool
			async, off, err := decodeBool(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] async_: %w", i, err)
			}
			offset = off
			canon.Async = async

		case CanonKindTaskReturn: // task.return: resultlist opts
			// The result clause is encoded with the EXACT SAME grammar as a
			// functype's result list (readResultListDesc), not a bare
			// option<valtype> -- see Canon.TaskReturnResult's doc comment.
			result, off, err := readResultListDesc(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] task.return result: %w", i, err)
			}
			offset = off
			canon.TaskReturnResult = result

			opts, off, err := decodeCanonOpts(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] opts: %w", i, err)
			}
			offset = off
			canon.Opts = opts

		case CanonKindContextGet, CanonKindContextSet: // ty:core:valtype slot:u32
			if offset >= len(buf) {
				return nil, offset, ErrTruncatedBinary
			}
			canon.CoreValType = buf[offset]
			offset++

			slot, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] context slot: %w", i, err)
			}
			offset += int(n)
			canon.Slot = slot

		case CanonKindStreamNew, CanonKindFutureNew,
			CanonKindStreamDropReadable, CanonKindStreamDropWritable,
			CanonKindFutureDropReadable, CanonKindFutureDropWritable,
			CanonKindStreamForward, CanonKindFutureForward: // ty:typeidx
			typeIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] type index: %w", i, err)
			}
			offset += int(n)
			canon.TypeIdx = typeIdx

		case CanonKindStreamRead, CanonKindStreamWrite,
			CanonKindFutureRead, CanonKindFutureWrite: // ty:typeidx opts
			typeIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] type index: %w", i, err)
			}
			offset += int(n)
			canon.TypeIdx = typeIdx

			opts, off, err := decodeCanonOpts(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] opts: %w", i, err)
			}
			offset = off
			canon.Opts = opts

		case CanonKindStreamCancelRead, CanonKindStreamCancelWrite,
			CanonKindFutureCancelRead, CanonKindFutureCancelWrite: // ty:typeidx async_:bool
			typeIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] type index: %w", i, err)
			}
			offset += int(n)
			canon.TypeIdx = typeIdx

			async, off, err := decodeBool(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] async_: %w", i, err)
			}
			offset = off
			canon.Async = async

		case CanonKindErrorContextNew, CanonKindErrorContextDebugMessage: // opts only
			opts, off, err := decodeCanonOpts(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] opts: %w", i, err)
			}
			offset = off
			canon.Opts = opts

		case CanonKindWaitableSetWait, CanonKindWaitableSetPoll: // cancellable:bool memory:u32
			cancellable, off, err := decodeBool(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] cancellable: %w", i, err)
			}
			offset = off
			canon.Cancellable = cancellable

			memIdx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] memory index: %w", i, err)
			}
			offset += int(n)
			canon.MemIdx = memIdx

		// --- thread.* builtins (decode only -- see CanonKindThreadYield's
		// doc: no execution support exists; these five are decoded so a
		// component that merely DECLARES one, or traps before ever calling
		// it, doesn't fail loud at decode time for no reason). ---

		case CanonKindThreadIndex, CanonKindThreadResumeLater: // no payload

		case CanonKindThreadNewIndirect: // thread.new-indirect: ft:typeidx tbl:core:tableidx
			ft, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] thread.new-indirect functype index: %w", i, err)
			}
			offset += int(n)
			canon.TypeIdx = ft

			tbl, n2, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] thread.new-indirect table index: %w", i, err)
			}
			offset += int(n2)
			canon.TableIdx = tbl

		case CanonKindThreadYield, CanonKindThreadSuspend, CanonKindThreadSuspendThenResume, CanonKindThreadYieldThenResume,
			CanonKindThreadSuspendThenPromote, CanonKindThreadYieldThenPromote: // reserved/cancel byte
			cancel, off, err := decodeBool(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] cancel?: %w", i, err)
			}
			offset = off
			canon.Cancellable = cancel

		case CanonKindThreadSpawnRef: // shared?:bool ft:typeidx
			shared, off, err := decodeBool(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] shared?: %w", i, err)
			}
			offset = off
			canon.Shared = shared
			ft, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] thread.spawn-ref functype index: %w", i, err)
			}
			offset += int(n)
			canon.TypeIdx = ft

		case CanonKindThreadSpawnIndirect: // shared?:bool ft:typeidx tbl:core:tableidx
			shared, off, err := decodeBool(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] shared?: %w", i, err)
			}
			offset = off
			canon.Shared = shared
			ft, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] thread.spawn-indirect functype index: %w", i, err)
			}
			offset += int(n)
			canon.TypeIdx = ft
			table, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canon[%d] thread.spawn-indirect table index: %w", i, err)
			}
			offset += int(n)
			canon.TableIdx = table

		case CanonKindThreadAvailableParallelism: // shared?:bool
			shared, off, err := decodeBool(buf, offset)
			if err != nil {
				return nil, off, fmt.Errorf("canon[%d] shared?: %w", i, err)
			}
			offset = off
			canon.Shared = shared

		default:
			return nil, offset, fmt.Errorf("canon[%d]: async canon kind %#x not yet supported", i, kind)
		}

		canons[i] = canon
	}

	if bytesRead := offset - sectionStart; bytesRead > int(sectionSize) {
		return nil, offset, fmt.Errorf("canon section: read %d bytes but section is only %d", bytesRead, sectionSize)
	}
	return canons, offset, nil
}

// decodeBool reads a single bool byte (0x00 = false, 0x01 = true), used by
// several async canon payloads (subtask.cancel's async_, waitable-set.wait/
// poll's cancellable, stream/future cancel-read/-write's async_).
func decodeBool(buf []byte, offset int) (bool, int, error) {
	if offset >= len(buf) {
		return false, offset, ErrTruncatedBinary
	}
	b := buf[offset]
	offset++
	switch b {
	case 0x00:
		return false, offset, nil
	case 0x01:
		return true, offset, nil
	default:
		return false, offset, fmt.Errorf("invalid bool byte %#x", b)
	}
}

// decodeCanonOpts decodes vec(canonopt).
func decodeCanonOpts(buf []byte, offset int) ([]CanonOpt, int, error) {
	count, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("read count: %w", err)
	}
	offset = next

	opts := make([]CanonOpt, count)
	for i := range count {
		if offset >= len(buf) {
			return nil, offset, ErrTruncatedBinary
		}
		optKind := buf[offset]
		offset++

		var opt CanonOpt
		opt.Kind = optKind

		switch optKind {
		case 0x00, 0x01, 0x02: // string encodings: no data
			// utf8, utf16, latin1+utf16
		case 0x03, 0x04, 0x05, 0x07, 0x08: // memory, realloc, post-return, callback, core-type: carry an index
			idx, n, err := leb128.LoadUint32(buf[offset:])
			if err != nil {
				return nil, offset, fmt.Errorf("canonopt[%d] index: %w", i, err)
			}
			offset += int(n)
			opt.Idx = idx
		case 0x06, 0x09: // async, gc: no data
		default:
			return nil, offset, fmt.Errorf("canonopt[%d]: unsupported (M1) kind %#x", i, optKind)
		}

		opts[i] = opt
	}

	return opts, offset, nil
}

// decodeStartSection decodes the start section (section 9).
// Section 9 contains: funcidx vec(valueidx) resultcount.
func decodeStartSection(buf []byte, offset int, sectionSize uint32) (*Start, int, error) {
	sectionStart := offset

	funcIdx, n, err := leb128.LoadUint32(buf[offset:])
	if err != nil {
		return nil, offset, fmt.Errorf("func index: %w", err)
	}
	offset += int(n)

	// Read args: vec(valueidx)
	argCount, next, err := readBoundedVecCount(buf, offset, 1)
	if err != nil {
		return nil, offset, fmt.Errorf("arg count: %w", err)
	}
	offset = next

	args := make([]uint32, argCount)
	for i := range argCount {
		arg, n, err := leb128.LoadUint32(buf[offset:])
		if err != nil {
			return nil, offset, fmt.Errorf("arg[%d]: %w", i, err)
		}
		offset += int(n)
		args[i] = arg
	}

	// Read result count
	resultCount, n, err := leb128.LoadUint32(buf[offset:])
	if err != nil {
		return nil, offset, fmt.Errorf("result count: %w", err)
	}
	offset += int(n)

	start := &Start{
		FuncIdx:     funcIdx,
		Args:        args,
		ResultCount: resultCount,
	}

	if bytesRead := offset - sectionStart; bytesRead > int(sectionSize) {
		return nil, offset, fmt.Errorf("start section: read %d bytes but section is only %d", bytesRead, sectionSize)
	}
	return start, offset, nil
}
