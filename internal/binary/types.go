package binary

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wago-org/component-model/internal/leb128"
)

// This file implements leaf byte-walking helpers for the component-model
// type grammar (deftype / defvaltype / functype / instancetype /
// componenttype / resourcetype) plus the componenttype/componentdecl walker.
// The single structural walk that builds the semantic type graph lives in
// descriptor.go (readDeftypeDesc and friends); this file must not grow a
// second parallel walker for the same grammar.
//
// Design rule for M1: any construct we do not yet handle returns an explicit
// "unsupported (M1)" error rather than guessing a length. A loud failure that
// names the missing construct is correct; a silent mis-walk that corrupts every
// following section is the failure mode we refuse.
//
// Grammar reference: WebAssembly/component-model design/mvp/Binary.md.

// primvaltype opcodes occupy 0x73..0x7f (encoded as negative s33 values), plus
// 0x64 (error-context) added by the async ABI -- confirmed terminal/payload-free
// via `wasm-tools dump` on a func type with an error-context result: the type
// is printed as `Primitive(ErrorContext)`, the same shape as bool/string, NOT
// a defined type with a payload (contrast with future=0x65/stream=0x66, which
// DO carry an `option<valtype>` payload -- see readDefvaltypeDesc).
func isPrimValtype(b byte) bool { return (b >= 0x73 && b <= 0x7f) || b == 0x64 }

func primName(b byte) string {
	switch b {
	case 0x64:
		return "error-context"
	case 0x7f:
		return "bool"
	case 0x7e:
		return "s8"
	case 0x7d:
		return "u8"
	case 0x7c:
		return "s16"
	case 0x7b:
		return "u16"
	case 0x7a:
		return "s32"
	case 0x79:
		return "u32"
	case 0x78:
		return "s64"
	case 0x77:
		return "u64"
	case 0x76:
		return "f32"
	case 0x75:
		return "f64"
	case 0x74:
		return "char"
	case 0x73:
		return "string"
	default:
		return fmt.Sprintf("prim(%#x)", b)
	}
}

// readLabel consumes an unprefixed name (used for field/param/case/flag/enum
// labels): len:u32 followed by that many UTF-8 bytes.
func readLabel(buf []byte, off int) (string, int, error) {
	length, n, err := leb128.LoadUint32(buf[off:])
	if err != nil {
		return "", off, fmt.Errorf("label length: %w", err)
	}
	off += int(n)
	if uint64(length) > uint64(len(buf)-off) {
		return "", off, ErrTruncatedBinary
	}
	end := off + int(length)
	if !utf8.Valid(buf[off:end]) {
		return "", off, fmt.Errorf("name is not valid UTF-8")
	}
	return string(buf[off:end]), end, nil
}

func readExternName(buf []byte, off int) (string, int, error) {
	name, _, next, err := readNameAttributes(buf, off)
	return name, next, err
}

func readNameAttributes(buf []byte, off int) (string, NameAttributes, int, error) {
	var attrs NameAttributes
	if off >= len(buf) {
		return "", attrs, off, ErrTruncatedBinary
	}
	kind := buf[off]
	if kind > 0x02 {
		return "", attrs, off + 1, fmt.Errorf("extern name: invalid kind byte %#x", kind)
	}
	name, off, err := readLabel(buf, off+1)
	if err != nil {
		return name, attrs, off, err
	}
	if !validExternName(name) {
		return "", attrs, off, fmt.Errorf("%q is not a valid extern name", name)
	}
	if kind != 0x02 {
		return name, attrs, off, nil
	}
	count, off, err := readBoundedVecCount(buf, off, 2)
	if err != nil {
		return "", attrs, off, fmt.Errorf("extern name attributes: %w", err)
	}
	if count > 3 {
		return "", attrs, off, fmt.Errorf("extern name attributes: too many attributes")
	}
	var seen uint8
	for range count {
		if off >= len(buf) {
			return "", attrs, off, ErrTruncatedBinary
		}
		tag := buf[off]
		if tag > 2 || seen&(1<<tag) != 0 {
			return "", attrs, off, fmt.Errorf("extern name attributes: unknown or repeated tag %#x", tag)
		}
		seen |= 1 << tag
		var value string
		value, off, err = readLabel(buf, off+1)
		if err != nil {
			return "", attrs, off, fmt.Errorf("extern name attribute %#x: %w", tag, err)
		}
		switch tag {
		case 0:
			if value == "" {
				return "", attrs, off, fmt.Errorf("implements annotation is not a valid name")
			}
			if !validInterfaceName(value) {
				return "", attrs, off, fmt.Errorf("implements annotation %q must be an interface", value)
			}
			attrs.Implements = value
		case 1:
			if value == "" || strings.IndexFunc(value, func(r rune) bool {
				return !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' ||
					r >= 'a' && r <= 'z' || r == '.' || r == '+' || r == '-')
			}) >= 0 {
				return "", attrs, off, fmt.Errorf("invalid version suffix %q", value)
			}
			attrs.VersionSuffix = value
		case 2:
			attrs.ExternalID = &value
		}
	}
	return name, attrs, off, nil
}

func validateNameAttributes(name string, attrs NameAttributes, sort byte) error {
	if strings.HasPrefix(name, "[") && sort != 0x01 {
		return fmt.Errorf("annotated name %q requires a function", name)
	}
	if attrs.Implements != "" {
		if sort != 0x05 {
			return fmt.Errorf("only instances can have an implements annotation")
		}
		if !isLabel(name) {
			return fmt.Errorf("name %q is not valid with implements", name)
		}
	}
	iface := name
	if attrs.Implements != "" {
		iface = attrs.Implements
	}
	_, version, versioned := strings.Cut(iface, "@")
	if attrs.VersionSuffix != "" && (sort != 0x05 || !versioned) {
		return fmt.Errorf("version suffix requires an instance with a versioned interface name")
	}
	if versioned && !validInterfaceSuffix(version, attrs.VersionSuffix) {
		return fmt.Errorf("interface %q has invalid version suffix %q", iface, attrs.VersionSuffix)
	}
	return nil
}

// readExterndesc consumes an externdesc (used by import/export/instance/
// component decls) and returns the sort byte. Core module uses the two-byte
// prefix 0x00 0x11.
// readExterndesc reads one externdesc, returning its sort byte plus, for a
// type-sort import/export whose bound is `eq <typeidx>` (bound 0x00), that
// referenced type index in idx with hasIdx=true -- so an `import "point"
// (type (eq N))` (what wit-component/cargo-component emit for a world's
// exported types) can be resolved through to type N rather than treated as an
// opaque import. hasIdx is also true for a func-sort (0x01) externdesc, whose
// idx is the func's own type index -- decodeImportSection needs it (on
// Import.ExternIndex) to resolve a top-level func import's declared type
// (e.g. checking its Async bit against a canon lower's async option -- see
// validateAsyncOptAgreesWithType). hasIdx is false for a `sub` type bound
// (0x01, an opaque resource). Component and instance sorts also carry
// their own type index.
func readExterndesc(buf []byte, off int) (sort byte, idx uint32, hasIdx bool, _ int, err error) {
	if off >= len(buf) {
		return 0, 0, false, off, ErrTruncatedBinary
	}
	sort = buf[off]
	off++
	switch sort {
	case 0x00: // core:type — expect 0x11 then core typeidx
		if off >= len(buf) || buf[off] != 0x11 {
			return sort, 0, false, off, fmt.Errorf("externdesc: expected core module type prefix 0x11")
		}
		off++
		coreTypeIdx, n, e := leb128.LoadUint32(buf[off:])
		if e != nil {
			return sort, 0, false, off, e
		}
		off += int(n)
		return sort, coreTypeIdx, true, off, nil
	case 0x01: // func: typeidx
		fIdx, n, e := leb128.LoadUint32(buf[off:])
		if e != nil {
			return sort, 0, false, off, e
		}
		off += int(n)
		return sort, fIdx, true, off, nil
	case 0x04, 0x05: // component, instance: typeidx
		typeIdx, n, e := leb128.LoadUint32(buf[off:])
		if e != nil {
			return sort, 0, false, off, e
		}
		return sort, typeIdx, true, off + int(n), nil
	case 0x03: // type bound: 0x00 typeidx (eq) | 0x01 (sub)
		if off >= len(buf) {
			return sort, 0, false, off, ErrTruncatedBinary
		}
		bound := buf[off]
		off++
		switch bound {
		case 0x00:
			eqIdx, n, e := leb128.LoadUint32(buf[off:])
			if e != nil {
				return sort, 0, false, off, e
			}
			off += int(n)
			return sort, eqIdx, true, off, nil
		case 0x01:
			return sort, 0, false, off, nil
		default:
			return sort, 0, false, off, fmt.Errorf("invalid type bound %#x", bound)
		}
	default:
		return sort, 0, false, off, fmt.Errorf("unsupported (M1): externdesc sort %#x", sort)
	}
}

// readSort consumes a sort byte; the core sort (0x00) carries one extra
// discriminator byte.
func readSort(buf []byte, off int) (int, error) {
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	if buf[off] == 0x00 { // core sort
		if off+1 >= len(buf) {
			return off, ErrTruncatedBinary
		}
		return off + 2, nil
	}
	return off + 1, nil
}

// readAlias consumes an alias (used inside instance/component type decls):
// a sort followed by an alias target (export 0x00, core export 0x01, outer
// 0x02).
func readAlias(buf []byte, off int) (int, error) {
	off, err := readSort(buf, off)
	if err != nil {
		return off, err
	}
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	target := buf[off]
	off++
	readU32 := func(off int) (int, error) {
		_, n, e := leb128.LoadUint32(buf[off:])
		if e != nil {
			return off, e
		}
		return off + int(n), nil
	}
	switch target {
	case 0x00, 0x01: // (core) export: instanceidx then a name
		if off, err = readU32(off); err != nil { // instance index
			return off, err
		}
		if _, off, err = readLabel(buf, off); err != nil { // export name
			return off, err
		}
		return off, nil
	case 0x02: // outer: outer-count then index
		if off, err = readU32(off); err != nil {
			return off, err
		}
		return readU32(off)
	default:
		return off, fmt.Errorf("alias: invalid target kind %#x", target)
	}
}

// readComponentDecl consumes one componentdecl (0x03 import, else instancedecl).
func readComponentDecl(buf []byte, off int, imports, exports *externNameSet) (int, error) {
	return readComponentDeclScoped(buf, off, imports, exports, nil)
}

func readComponentDeclScoped(buf []byte, off int, imports, exports *externNameSet, scope *coreTypeScope) (int, error) {
	return readComponentDeclScopes(buf, off, imports, exports, scope, nil)
}

func readComponentDeclScopes(buf []byte, off int, imports, exports *externNameSet, scope *coreTypeScope, typeScope *componentTypeScope) (int, error) {
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	if buf[off] == 0x03 { // import decl
		off++
		name, attrs, off2, err := readNameAttributes(buf, off)
		if err != nil {
			return off2, err
		}
		sort, idx, hasIdx, off2, err := readExterndesc(buf, off2)
		if err == nil {
			err = validateNameAttributes(name, attrs, sort)
		}
		if err == nil && sort == 0x00 && scope != nil {
			err = scope.validateModuleType(idx)
		}
		if err == nil && hasIdx && typeScope != nil {
			err = typeScope.validateExtern(sort, idx, true)
		}
		if err == nil && sort == 0x01 && typeScope != nil {
			err = typeScope.validateResourceFunction(name, idx, true)
		}
		if err == nil && imports != nil {
			err = imports.add("import", name)
		}
		if err == nil && typeScope != nil && sort == 0x03 {
			var desc TypeDesc
			identity := ^uint32(0)
			if hasIdx {
				desc = typeScope.resolve(idx)
				identity = typeScope.identity(idx)
			} else {
				desc = ResourceDesc{Rep: TypeRef{Primitive: "s32"}}
			}
			if hasIdx {
				err = typeScope.recordVisibilityError(typeScope.validateVisibilityType(idx, true, make(map[uint32]struct{})))
				if err != nil {
					return off2, err
				}
			}
			local := typeScope.appendType(desc, identity)
			if hasIdx {
				typeScope.recordAliasedResource(local, typeScope.resourceTypeDepth(idx, make(map[uint32]bool)))
			}
			typeScope.markVisible(local, true)
			if _, resource := desc.(ResourceDesc); resource {
				typeScope.nameResource(name, local, true)
			}
		}
		return off2, err
	}
	return readInstanceDeclScopes(buf, off, nil, exports, scope, typeScope)
}

// readComponenttype consumes vec(componentdecl) (the 0x41 tag already read).
func readComponenttype(buf []byte, off int) (int, error) {
	return readComponenttypeScoped(buf, off, nil, nil)
}

func readComponenttypeScoped(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType) (int, error) {
	return readComponenttypeScopes(buf, off, outerCoreTypes, outerCoreModules, nil)
}

func readComponenttypeScopes(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType, outerTypes []TypeDesc) (int, error) {
	return readComponenttypeTypeScope(buf, off, outerCoreTypes, outerCoreModules, &componentTypeScope{types: outerTypes})
}

func readComponenttypeTypeScope(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType, parent *componentTypeScope) (int, error) {
	_, off, err := readComponenttypeDescTypeScope(buf, off, outerCoreTypes, outerCoreModules, parent)
	return off, err
}

func readComponenttypeDescTypeScope(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType, parent *componentTypeScope) (ComponentDesc, int, error) {
	count, next, err := readBoundedVecCount(buf, off, 1)
	if err != nil {
		return ComponentDesc{}, off, err
	}
	off = next
	var imports, exports externNameSet
	scope := coreTypeScope{outer: outerCoreTypes, outerModules: outerCoreModules}
	typeScope := nestedTypeScope(parent)
	desc := ComponentDesc{Exports: make(map[string]byte), ResourceExports: make(map[string]uint32)}
	for i := range count {
		declStart := off
		if off, err = readComponentDeclScopes(buf, off, &imports, &exports, &scope, &typeScope); err != nil {
			return ComponentDesc{}, off, fmt.Errorf("componentdecl[%d]: %w", i, err)
		}
		if buf[declStart] == 0x04 {
			name, _, next, nameErr := readNameAttributes(buf, declStart+1)
			if nameErr == nil {
				sort, _, _, _, sortErr := readExterndesc(buf, next)
				if sortErr == nil {
					desc.Exports[name] = sort
				}
			}
		}
	}
	desc.resourceDepth = max(0, typeScope.resourceDepth-1)
	for identity, names := range typeScope.exportResources {
		for name := range names {
			desc.ResourceExports[name] = identity
		}
	}
	return desc, off, nil
}
