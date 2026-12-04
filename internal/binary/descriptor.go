package binary

import (
	"fmt"
	"strings"

	"github.com/wago-org/component-model/internal/leb128"
	corewasm "github.com/wago-org/wago/src/core/compiler/wasm"
)

func isLabel(name string) bool {
	if len(name) == 0 || !isASCIILetter(name[0]) {
		return false
	}
	var letterCase byte
	afterHyphen := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c == '-':
			if afterHyphen {
				return false
			}
			letterCase = 0
			afterHyphen = true
			continue
		case '0' <= c && c <= '9':
		case isASCIILetter(c):
			currentCase := 'A' | (c & 0x20)
			if letterCase != 0 && letterCase != currentCase {
				return false
			}
			letterCase = currentCase
		default:
			return false
		}
		afterHyphen = false
	}
	return !afterHyphen
}

func isASCIILetter(c byte) bool {
	lower := c | 0x20
	return 'a' <= lower && lower <= 'z'
}

func validateLabels[T any](items []T, nameOf func(T) string, kind string) error {
	var seen map[string]string
	if len(items) > 1 {
		seen = make(map[string]string)
	}
	for _, item := range items {
		name := nameOf(item)
		if name == "" {
			return fmt.Errorf("%s name cannot be empty", kind)
		}
		if !isLabel(name) {
			return fmt.Errorf("%s name %q is not in kebab case", kind, name)
		}
		if seen != nil {
			key := strings.ToLower(strings.ReplaceAll(name, "-", ""))
			if prev, exists := seen[key]; exists {
				return fmt.Errorf("%s name %q conflicts with previous name %q", kind, name, prev)
			}
			seen[key] = name
		}
	}
	return nil
}

func labelName(name string) string { return name }

// TypeDesc represents a full component type descriptor, capturing the complete
// structure of a deftype. It is built by walking the component binary, mirroring
// the exact byte-consumption of the existing walker but also recording the
// semantic structure for use by the Canonical ABI and other tools.
type TypeDesc interface {
	isTypeDesc() // marker method for type safety

	// Kind returns the human-readable kind string for this descriptor
	// (e.g. "func", "record", "u32"). This is the single source of truth
	// for Type.Kind; there is no separate walk that derives it.
	Kind() string
}

// TypeRef is either a reference to a primitive type (encoded as a byte name)
// or an index into the type table.
type TypeRef struct {
	// Exactly one of these must be set.
	Primitive string
	TypeIndex *uint32
	// Definition carries a resolved value type when it crosses type scopes.
	Definition *TypeDesc
}

// PrimitiveDesc represents a primitive value type (bool, s32, u64, string, etc.).
type PrimitiveDesc struct {
	Prim string // "bool", "s8", "u8", "s16", "u16", "s32", "u32", "s64", "u64", "f32", "f64", "char", "string"
}

func (PrimitiveDesc) isTypeDesc()    {}
func (p PrimitiveDesc) Kind() string { return p.Prim }

// RecordDesc represents a record type (struct-like) with named fields.
type RecordDesc struct {
	Fields []RecordField
}

func (RecordDesc) isTypeDesc()  {}
func (RecordDesc) Kind() string { return "record" }

type RecordField struct {
	Name string
	Type TypeRef
}

// VariantDesc represents a discriminated union.
type VariantDesc struct {
	Cases []VariantCase
}

func (VariantDesc) isTypeDesc()  {}
func (VariantDesc) Kind() string { return "variant" }

type VariantCase struct {
	Name string
	Type *TypeRef // optional (nil means no payload)
}

// ListDesc represents a list (unbounded array).
type ListDesc struct {
	Element TypeRef
}

func (ListDesc) isTypeDesc()  {}
func (ListDesc) Kind() string { return "list" }

// FixedLengthListDesc represents an inline list with an exact element count.
type FixedLengthListDesc struct {
	Element TypeRef
	Length  uint32
}

func (FixedLengthListDesc) isTypeDesc()  {}
func (FixedLengthListDesc) Kind() string { return "fixed-length-list" }

// MapDesc represents an ordered sequence of key and value pairs.
type MapDesc struct{ Key, Value TypeRef }

func (MapDesc) isTypeDesc()  {}
func (MapDesc) Kind() string { return "map" }

// Pair is the canonical memory representation of one map entry.
func (m MapDesc) Pair() TupleDesc { return TupleDesc{Elements: []TypeRef{m.Key, m.Value}} }

// TupleDesc represents a tuple (unnamed record).
type TupleDesc struct {
	Elements []TypeRef
}

func (TupleDesc) isTypeDesc()  {}
func (TupleDesc) Kind() string { return "tuple" }

// FlagsDesc represents a flags type (set of named booleans).
type FlagsDesc struct {
	Names []string
}

func (FlagsDesc) isTypeDesc()  {}
func (FlagsDesc) Kind() string { return "flags" }

// EnumDesc represents an enum type.
type EnumDesc struct {
	Cases []string
}

func (EnumDesc) isTypeDesc()  {}
func (EnumDesc) Kind() string { return "enum" }

// OptionDesc represents an optional value.
type OptionDesc struct {
	Element TypeRef
}

func (OptionDesc) isTypeDesc()  {}
func (OptionDesc) Kind() string { return "option" }

// ResultDesc represents a result type (success or error).
type ResultDesc struct {
	Ok  *TypeRef // optional
	Err *TypeRef // optional
}

func (ResultDesc) isTypeDesc()  {}
func (ResultDesc) Kind() string { return "result" }

// OwnDesc represents owned handle to a resource.
type OwnDesc struct {
	ResourceType uint32
}

func (OwnDesc) isTypeDesc()  {}
func (OwnDesc) Kind() string { return "own" }

// BorrowDesc represents a borrowed handle to a resource.
type BorrowDesc struct {
	ResourceType uint32
}

func (BorrowDesc) isTypeDesc()  {}
func (BorrowDesc) Kind() string { return "borrow" }

// StreamDesc represents a `stream<T>` (or bare `stream` with no element)
// async-ABI type. Element is nil for the bare form. Phase 0 treats a stream
// value as an opaque i32 handle throughout the ABI layer (like own/borrow);
// Element is recorded for completeness but not otherwise consumed until
// stream/future runtime support lands.
type StreamDesc struct {
	Element *TypeRef // nil if the stream carries no element type
}

func (StreamDesc) isTypeDesc()  {}
func (StreamDesc) Kind() string { return "stream" }

// FutureDesc represents a `future<T>` (or bare `future` with no element)
// async-ABI type. Element is nil for the bare form. Same opaque-handle
// treatment as StreamDesc.
type FutureDesc struct {
	Element *TypeRef // nil if the future carries no element type
}

func (FutureDesc) isTypeDesc()  {}
func (FutureDesc) Kind() string { return "future" }

// FuncDesc represents a function type.
type FuncDesc struct {
	Params  []FuncParam
	Results FuncResults
	// Async is true for an `async func` component-func type (deftype tag 0x43,
	// vs the synchronous 0x40). The separate async canonical option (0x06)
	// is allowed only when the function type is async.
	Async bool
}

func (FuncDesc) isTypeDesc()  {}
func (FuncDesc) Kind() string { return "func" }

type FuncParam struct {
	Name string
	Type TypeRef
}

// FuncResults captures the two forms of result lists:
// - Unnamed: a single unnamed result (tag 0x00)
// - Named: zero or more named results (tag 0x01)
type FuncResults struct {
	Unnamed *TypeRef     // non-nil if tag was 0x00
	Named   []FuncResult // non-empty if tag was 0x01
}

type FuncResult struct {
	Name string
	Type TypeRef
}

// InstanceDesc represents an instance type (collection of exports).
type InstanceDesc struct {
	Exports          map[string]TypeRef         // function export name -> type
	CoreModules      map[string]*CoreModuleType // core module export name -> required type
	Types            []TypeDesc                 // declaration order in the local type space
	TypeExports      map[string]uint32          // type export name -> local type
	InstanceExports  map[string]uint32          // instance export name -> local type
	OtherExports     map[string]byte            // component, instance, and value exports
	localAliases     map[uint32]uint32
	outerAliases     map[uint32]uint32
	enclosingAliases map[uint32]instanceTypeAlias
	resourceDepth    int // farthest resource scope outside this instance type
	outerComponent   *Component
	// ExternalValid records whether every type used by this instance type's
	// exports has an externally-visible name. Instance type definitions defer
	// this check until the type is attached to an import or export.
	ExternalValid bool
	ExternalError string
}

func (InstanceDesc) isTypeDesc()  {}
func (InstanceDesc) Kind() string { return "instance" }

type instanceTypeAlias struct{ count, index uint32 }

// ComponentDesc represents a component type (collection of declarations).
type ComponentDesc struct {
	resourceDepth   int // farthest resource scope outside this component type
	Exports         map[string]byte
	ResourceExports map[string]uint32
}

func (ComponentDesc) isTypeDesc()  {}
func (ComponentDesc) Kind() string { return "component" }

// ResourceDesc represents a resource type.
type ResourceDesc struct {
	Rep  TypeRef // representation type (usually a primitive)
	Dtor *uint32 // optional destructor function index
}

func (ResourceDesc) isTypeDesc()  {}
func (ResourceDesc) Kind() string { return "resource" }

// readValTypeRef consumes a valtype and returns a TypeRef.
func readValTypeRef(buf []byte, off int) (TypeRef, int, error) {
	v, n, err := leb128.LoadInt33AsInt64(buf[off:])
	if err != nil {
		return TypeRef{}, off, fmt.Errorf("valtype: %w", err)
	}
	off += int(n)
	if v < 0 {
		b := byte(v & 0x7f)
		if !isPrimValtype(b) {
			return TypeRef{}, off, fmt.Errorf("valtype: invalid primitive code %#x", b)
		}
		return TypeRef{Primitive: primName(b)}, off, nil
	}
	// Positive value is a type index
	idx := uint32(v)
	return TypeRef{TypeIndex: &idx}, off, nil
}

// readOptValTypeRef consumes an optional valtype and returns a TypeRef.
// Returns nil if the option tag is 0x00 (none).
func readOptValTypeRef(buf []byte, off int) (*TypeRef, int, error) {
	if off >= len(buf) {
		return nil, off, ErrTruncatedBinary
	}
	tag := buf[off]
	off++
	switch tag {
	case 0x00:
		return nil, off, nil
	case 0x01:
		ref, off, err := readValTypeRef(buf, off)
		return &ref, off, err
	default:
		return nil, off, fmt.Errorf("optional valtype: invalid tag %#x", tag)
	}
}

type labelValueType struct {
	Name string
	Type TypeRef
}

// Decode straight into the named fields, parameters, or results that own the
// labels so component instantiation doesn't copy a temporary vector.
func readLabelValtypeVecDesc[T ~struct {
	Name string
	Type TypeRef
}](buf []byte, off int, kind string) ([]T, int, error) {
	count, next, err := readBoundedVecCount(buf, off, 1)
	if err != nil {
		return nil, off, err
	}
	off = next
	result := make([]T, count)
	for i := range count {
		name, newOff, err := readLabel(buf, off)
		if err != nil {
			return nil, newOff, err
		}
		ref, newOff, err := readValTypeRef(buf, newOff)
		if err != nil {
			return nil, newOff, err
		}
		result[i] = T(labelValueType{Name: name, Type: ref})
		off = newOff
	}
	return result, off, validateLabels(result, func(v T) string { return labelValueType(v).Name }, kind)
}

// readLabelVecDesc reads a vec(label) and returns the slice of names.
func readLabelVecDesc(buf []byte, off int) ([]string, int, error) {
	count, next, err := readBoundedVecCount(buf, off, 1)
	if err != nil {
		return nil, off, err
	}
	off = next
	result := make([]string, count)
	for i := range count {
		name, newOff, err := readLabel(buf, off)
		if err != nil {
			return nil, newOff, err
		}
		result[i] = name
		off = newOff
	}
	return result, off, nil
}

// readValtypeVecDesc reads a vec(valtype) and returns the slice of TypeRefs.
func readValtypeVecDesc(buf []byte, off int) ([]TypeRef, int, error) {
	count, next, err := readBoundedVecCount(buf, off, 1)
	if err != nil {
		return nil, off, err
	}
	off = next
	result := make([]TypeRef, count)
	for i := range count {
		ref, newOff, err := readValTypeRef(buf, off)
		if err != nil {
			return nil, newOff, err
		}
		result[i] = ref
		off = newOff
	}
	return result, off, nil
}

// readRecordDesc reads a record type: vec(label valtype).
func readRecordDesc(buf []byte, off int) (RecordDesc, int, error) {
	fields, off, err := readLabelValtypeVecDesc[RecordField](buf, off, "record field")
	if err != nil {
		return RecordDesc{}, off, err
	}
	if len(fields) == 0 {
		return RecordDesc{}, off, fmt.Errorf("record type must have at least one field")
	}
	return RecordDesc{Fields: fields}, off, nil
}

// readVariantCaseDesc reads one variant case: label option(valtype) option(refines:u32).
func readVariantCaseDesc(buf []byte, off int) (VariantCase, int, error) {
	name, newOff, err := readLabel(buf, off)
	if err != nil {
		return VariantCase{}, newOff, err
	}
	off = newOff

	typ, newOff, err := readOptValTypeRef(buf, off)
	if err != nil {
		return VariantCase{}, newOff, err
	}
	off = newOff

	// option(refines:u32) — currently always absent in practice
	if off >= len(buf) {
		return VariantCase{}, off, ErrTruncatedBinary
	}
	switch buf[off] {
	case 0x00:
		off++
	case 0x01:
		off++
		_, m, e := leb128.LoadUint32(buf[off:])
		if e != nil {
			return VariantCase{}, off, e
		}
		off += int(m)
	default:
		return VariantCase{}, off, fmt.Errorf("variant case refines: invalid tag %#x", buf[off])
	}

	return VariantCase{Name: name, Type: typ}, off, nil
}

// readVariantDesc reads a variant type: vec(case).
func readVariantDesc(buf []byte, off int) (VariantDesc, int, error) {
	count, next, err := readBoundedVecCount(buf, off, 1)
	if err != nil {
		return VariantDesc{}, off, err
	}
	off = next
	if count == 0 {
		return VariantDesc{}, off, fmt.Errorf("variant type must have at least one case")
	}
	cases := make([]VariantCase, count)
	for i := range count {
		c, newOff, err := readVariantCaseDesc(buf, off)
		if err != nil {
			return VariantDesc{}, newOff, err
		}
		cases[i] = c
		off = newOff
	}
	return VariantDesc{Cases: cases}, off, validateLabels(cases, func(c VariantCase) string { return c.Name }, "variant case")
}

// readResultListDesc reads a functype result list.
func readResultListDesc(buf []byte, off int) (FuncResults, int, error) {
	if off >= len(buf) {
		return FuncResults{}, off, ErrTruncatedBinary
	}
	tag := buf[off]
	off++
	switch tag {
	case 0x00:
		ref, off, err := readValTypeRef(buf, off)
		if err != nil {
			return FuncResults{}, off, err
		}
		return FuncResults{Unnamed: &ref}, off, nil
	case 0x01:
		results, off, err := readLabelValtypeVecDesc[FuncResult](buf, off, "function result")
		if err != nil {
			return FuncResults{}, off, err
		}
		return FuncResults{Named: results}, off, nil
	default:
		return FuncResults{}, off, fmt.Errorf("result list: invalid tag %#x", tag)
	}
}

// readFunctypeDesc reads a functype: params then result list.
func readFunctypeDesc(buf []byte, off int) (FuncDesc, int, error) {
	params, off, err := readLabelValtypeVecDesc[FuncParam](buf, off, "function parameter")
	if err != nil {
		return FuncDesc{}, off, fmt.Errorf("functype params: %w", err)
	}
	results, off, err := readResultListDesc(buf, off)
	if err != nil {
		return FuncDesc{}, off, fmt.Errorf("functype results: %w", err)
	}

	return FuncDesc{Params: params, Results: results}, off, nil
}

// readDefvaltypeDesc consumes a defvaltype body (tag already read) and returns
// a TypeDesc. If a construct is not yet fully represented in the descriptor
// model, it returns an error rather than silently dropping structure.
func readDefvaltypeDesc(buf []byte, off int, tag byte) (TypeDesc, int, error) {
	if isPrimValtype(tag) {
		return PrimitiveDesc{Prim: primName(tag)}, off, nil
	}
	var desc TypeDesc
	var err error
	switch tag {
	case 0x72: // record
		d, off2, e := readRecordDesc(buf, off)
		desc, off, err = d, off2, e
	case 0x71: // variant
		d, off2, e := readVariantDesc(buf, off)
		desc, off, err = d, off2, e
	case 0x70: // list: one valtype
		elem, off2, e := readValTypeRef(buf, off)
		desc, off, err = ListDesc{Element: elem}, off2, e
	case 0x6f: // tuple: vec(valtype)
		elems, off2, e := readValtypeVecDesc(buf, off)
		if e == nil && len(elems) == 0 {
			e = fmt.Errorf("tuple type must have at least one type")
		}
		desc, off, err = TupleDesc{Elements: elems}, off2, e
	case 0x6e: // flags: vec(label)
		names, off2, e := readLabelVecDesc(buf, off)
		if e == nil {
			switch {
			case len(names) == 0:
				e = fmt.Errorf("flags must have at least one entry")
			case len(names) > 32:
				e = fmt.Errorf("cannot have more than 32 flags")
			default:
				e = validateLabels(names, labelName, "flag")
			}
		}
		desc, off, err = FlagsDesc{Names: names}, off2, e
	case 0x6d: // enum: vec(label)
		cases, off2, e := readLabelVecDesc(buf, off)
		if e == nil {
			if len(cases) == 0 {
				e = fmt.Errorf("enum type must have at least one variant")
			} else {
				e = validateLabels(cases, labelName, "enum tag")
			}
		}
		desc, off, err = EnumDesc{Cases: cases}, off2, e
	case 0x6b: // option: one valtype
		elem, off2, e := readValTypeRef(buf, off)
		desc, off, err = OptionDesc{Element: elem}, off2, e
	case 0x6a: // result: opt(valtype) opt(valtype)
		ok, off2, e := readOptValTypeRef(buf, off)
		if e != nil {
			return nil, off2, e
		}
		errType, off3, e := readOptValTypeRef(buf, off2)
		if e != nil {
			return nil, off3, e
		}
		desc, off, err = ResultDesc{Ok: ok, Err: errType}, off3, nil
	case 0x69: // own: typeidx
		idx, off2, e := leb128.LoadUint32(buf[off:])
		if e != nil {
			return nil, off, e
		}
		desc, off, err = OwnDesc{ResourceType: idx}, off+int(off2), nil
	case 0x68: // borrow: typeidx
		idx, off2, e := leb128.LoadUint32(buf[off:])
		if e != nil {
			return nil, off, e
		}
		desc, off, err = BorrowDesc{ResourceType: idx}, off+int(off2), nil
	case 0x67: // fixed-length list: valtype length:u32
		elem, next, e := readValTypeRef(buf, off)
		if e != nil {
			return nil, next, e
		}
		length, width, e := leb128.LoadUint32(buf[next:])
		desc, off, err = FixedLengthListDesc{Element: elem, Length: length}, next+int(width), e
	case 0x66: // stream: option(valtype) -- 0x00 none, 0x01 <valtype> some.
		// Verified via `wasm-tools dump`: `66 01 7d` decodes as
		// Stream(Some(Primitive(U8))).
		elem, off2, e := readOptValTypeRef(buf, off)
		if e == nil && elem != nil && elem.Primitive == "char" {
			// `stream<char>` is a temporary spec-level limitation (a stream
			// element must be re-encodable independent of its neighbors,
			// which char's UTF-8 validation can't guarantee mid-stream);
			// test/async/validate-no-stream-char.wast vendors it as
			// assert_invalid. See
			// https://github.com/WebAssembly/component-model/pull/607.
			e = fmt.Errorf("`stream<char>` is not valid")
		}
		desc, off, err = StreamDesc{Element: elem}, off2, e
	case 0x65: // future: option(valtype), same shape as stream.
		// Verified via `wasm-tools dump`: `65 01 79` decodes as
		// Future(Some(Primitive(U32))).
		elem, off2, e := readOptValTypeRef(buf, off)
		desc, off, err = FutureDesc{Element: elem}, off2, e
	case 0x63: // map: key valtype and value valtype
		key, next, e := readValTypeRef(buf, off)
		if e != nil {
			return nil, next, e
		}
		value, next, e := readValTypeRef(buf, next)
		desc, off, err = MapDesc{Key: key, Value: value}, next, e
	default:
		return nil, off, fmt.Errorf("unsupported (M1): defvaltype tag %#x", tag)
	}
	return desc, off, err
}

// readResourcetypeDesc reads a resourcetype: a core:valtype rep then a dtor
// option. The rep is a CORE type (a single byte, i32=0x7f in practice), NOT a
// component valtype -- so 0x7f here means i32, not bool.
func readResourcetypeDesc(buf []byte, off int) (ResourceDesc, int, error) {
	if off >= len(buf) {
		return ResourceDesc{}, off, ErrTruncatedBinary
	}
	repName, err := coreValtypeName(buf[off])
	if err != nil {
		return ResourceDesc{}, off, err
	}
	rep := TypeRef{Primitive: repName}
	off++
	if off >= len(buf) {
		return ResourceDesc{}, off, ErrTruncatedBinary
	}
	dtor := buf[off]
	off++
	var dtorIdx *uint32
	if dtor == 0x01 {
		idx, n, e := leb128.LoadUint32(buf[off:])
		if e != nil {
			return ResourceDesc{}, off, e
		}
		dtorIdx = &idx
		off += int(n)
	} else if dtor != 0x00 {
		return ResourceDesc{}, off, fmt.Errorf("resourcetype: invalid destructor tag %#x", dtor)
	}
	return ResourceDesc{Rep: rep, Dtor: dtorIdx}, off, nil
}

// coreValtypeName maps a core:valtype byte to its name. Core numeric types use
// a different table than component primvaltypes (e.g. 0x7f is i32 in core wasm
// but bool in the component model).
func coreValtypeName(b byte) (string, error) {
	switch b {
	case 0x7f:
		return "i32", nil
	case 0x7e:
		return "i64", nil
	case 0x7d:
		return "f32", nil
	case 0x7c:
		return "f64", nil
	case 0x7b:
		return "v128", nil
	default:
		return "", fmt.Errorf("resourcetype: invalid core rep valtype %#x", b)
	}
}

// readInstanceDeclDesc consumes one instancedecl.
func readInstanceDeclDesc(buf []byte, off int) (int, error) {
	return readInstanceDecl(buf, off, nil, nil)
}

func readInstanceDecl(buf []byte, off int, instance *InstanceDesc, exports *externNameSet) (int, error) {
	return readInstanceDeclScoped(buf, off, instance, exports, nil)
}

type componentTypeScope struct {
	types             []TypeDesc
	typeIdentity      []uint32
	importResources   map[uint32]map[string]struct{}
	exportResources   map[uint32]map[string]struct{}
	resourceDepth     int
	aliasedResources  map[uint32]int
	componentBoundary bool
	parent            *componentTypeScope
	captured          map[uint32]capturedTypeIndex
	nesting           uint8
	inputVisible      map[uint32]struct{}
	outputVisible     map[uint32]struct{}
	deferVisibility   bool
	visibilityErr     error
}

type capturedTypeIndex struct {
	scope *componentTypeScope
	index uint32
}

func nestedTypeScope(parent *componentTypeScope) componentTypeScope {
	scope := componentTypeScope{parent: parent, nesting: 1}
	if parent != nil {
		scope.nesting += parent.nesting
	}
	return scope
}

func (s *componentTypeScope) resolve(index uint32) TypeDesc {
	if s == nil || uint64(index) >= uint64(len(s.types)) {
		return nil
	}
	return s.types[index]
}

func (s *componentTypeScope) appendType(desc TypeDesc, identity uint32) uint32 {
	index := uint32(len(s.types))
	for len(s.typeIdentity) < len(s.types) {
		s.typeIdentity = append(s.typeIdentity, uint32(len(s.typeIdentity)))
	}
	s.types = append(s.types, desc)
	if identity == ^uint32(0) {
		identity = index
	}
	s.typeIdentity = append(s.typeIdentity, identity)
	return index
}

// A depth of zero has no resource reference. A depth of one names a resource
// in this scope, and each step outward adds one. Instance and component
// types bind their own resource declarations, so those do not escape.
func (s *componentTypeScope) resourceTypeDepth(index uint32, seen map[uint32]bool) int {
	if depth, ok := s.aliasedResources[index]; ok {
		return depth
	}
	if seen[index] {
		return 0
	}
	seen[index] = true
	return s.descResourceDepth(s.resolve(index), seen)
}

func (s *componentTypeScope) descResourceDepth(desc TypeDesc, seen map[uint32]bool) int {
	switch d := desc.(type) {
	case ResourceDesc:
		return 1
	case OwnDesc:
		return s.resourceTypeDepth(d.ResourceType, seen)
	case BorrowDesc:
		return s.resourceTypeDepth(d.ResourceType, seen)
	case InstanceDesc:
		return d.resourceDepth
	case ComponentDesc:
		return d.resourceDepth
	}
	depth := 0
	typeDescReferencesResourceWithRef(desc, func(ref TypeRef) bool {
		if ref.Definition != nil {
			depth = max(depth, s.descResourceDepth(*ref.Definition, seen))
		} else if ref.TypeIndex != nil {
			depth = max(depth, s.resourceTypeDepth(*ref.TypeIndex, seen))
		}
		return false
	})
	return depth
}

func (s *componentTypeScope) recordAliasedResource(index uint32, depth int) {
	if depth > 0 {
		if s.aliasedResources == nil {
			s.aliasedResources = make(map[uint32]int)
		}
		s.aliasedResources[index] = depth
	}
}

func (s *componentTypeScope) identity(index uint32) uint32 {
	if s != nil && uint64(index) < uint64(len(s.typeIdentity)) {
		return s.typeIdentity[index]
	}
	return index
}

func (s *componentTypeScope) nameResource(name string, index uint32, imported bool) {
	identity := s.identity(index)
	resources := &s.exportResources
	if imported {
		resources = &s.importResources
	}
	if *resources == nil {
		*resources = make(map[uint32]map[string]struct{})
	}
	names := (*resources)[identity]
	if names == nil {
		names = make(map[string]struct{})
		(*resources)[identity] = names
	}
	names[name] = struct{}{}
}

func (s *componentTypeScope) validateResourceFunction(name string, typeIndex uint32, imported bool) error {
	role, resourceName, annotated := annotatedResourceName(name)
	if !annotated {
		return nil
	}
	resources := s.exportResources
	if imported {
		resources = s.importResources
	}
	if role == "[static" {
		for _, knownNames := range resources {
			if _, found := knownNames[resourceName]; found {
				return nil
			}
		}
		return fmt.Errorf("%s resource %q does not have a name in this context", role[1:], resourceName)
	}
	fn, ok := s.resolve(typeIndex).(FuncDesc)
	if !ok {
		return fmt.Errorf("annotated function %q does not name a function type", name)
	}
	resourceIndex, ok := resourceFunctionTypeInScope(s, fn, role == "[constructor")
	if !ok {
		return fmt.Errorf("annotated function %q has an incompatible resource signature", name)
	}
	knownNames, found := resources[s.identity(resourceIndex)]
	if !found {
		return fmt.Errorf("resource used in function does not have a name in this context")
	}
	if _, found := knownNames[resourceName]; !found {
		for knownName := range knownNames {
			return fmt.Errorf("function does not match expected resource name %q", knownName)
		}
	}
	return nil
}

func (s *componentTypeScope) validateExtern(sort byte, index uint32, imported bool) error {
	if s == nil {
		return nil
	}
	desc := s.resolve(index)
	if desc == nil {
		return nil
	}
	if s.nesting != 0 && sort != 0x00 {
		s.resourceDepth = max(s.resourceDepth, s.resourceTypeDepth(index, make(map[uint32]bool)))
	}
	var valid bool
	var name string
	switch sort {
	case 0x01:
		_, valid = desc.(FuncDesc)
		name = "function"
	case 0x04:
		_, valid = desc.(ComponentDesc)
		name = "component"
	case 0x05:
		_, valid = desc.(InstanceDesc)
		name = "instance"
	default:
		return nil
	}
	if !valid {
		return fmt.Errorf("type index %d is not a %s type", index, name)
	}
	return s.recordVisibilityError(s.validateVisibilityType(index, imported, make(map[uint32]struct{})))
}

func (s *componentTypeScope) appendTypeAlias(buf []byte, off int) error {
	if s == nil || off+2 > len(buf) || buf[off] != 0x03 {
		return nil
	}
	var desc TypeDesc
	identity := ^uint32(0)
	if buf[off+1] == 0x02 {
		count, width, err := leb128.LoadUint32(buf[off+2:])
		if err != nil {
			return err
		}
		index, _, err := leb128.LoadUint32(buf[off+2+int(width):])
		if err != nil {
			return err
		}
		source := s
		crossedComponent := false
		for hop := uint32(0); hop < count; hop++ {
			if source == nil {
				return fmt.Errorf("invalid outer alias count %d", count)
			}
			crossedComponent = crossedComponent || source.componentBoundary
			source = source.parent
		}
		if source == nil {
			return fmt.Errorf("invalid outer alias count %d", count)
		}
		if uint64(index) >= uint64(len(source.types)) {
			return fmt.Errorf("outer type index %d out of bounds", index)
		}
		desc = source.types[index]
		resourceDepth := source.resourceTypeDepth(index, make(map[uint32]bool))
		if crossedComponent && resourceDepth != 0 {
			return fmt.Errorf("outer type transitively refers to resources")
		}
		if resourceDepth != 0 {
			s.recordAliasedResource(uint32(len(s.types)), resourceDepth+int(count))
		}
		if count > 0 && desc != nil && resourceDepth == 0 {
			desc, err = source.captureType(index, 1, make(map[uint32]TypeDesc))
			if err != nil {
				return err
			}
			if s.captured == nil {
				s.captured = make(map[uint32]capturedTypeIndex)
			}
			s.captured[uint32(len(s.types))] = capturedTypeIndex{scope: source, index: index}
		} else if count == 0 {
			if origin, ok := s.captured[index]; ok {
				s.captured[uint32(len(s.types))] = origin
			}
		}
		identity = source.identity(index)
	}
	s.appendType(desc, identity)
	return nil
}

// captureType preserves references to the alias's lexical source scope.
func (s *componentTypeScope) captureType(index uint32, depth int, cache map[uint32]TypeDesc) (TypeDesc, error) {
	if depth > maxComponentTypeDepth {
		return nil, fmt.Errorf("type nesting is too deep (maximum %d)", maxComponentTypeDepth)
	}
	if desc, ok := cache[index]; ok {
		return desc, nil
	}
	desc := s.resolve(index)
	if desc == nil {
		return nil, fmt.Errorf("captured type index %d is unavailable", index)
	}
	resolved, err := rebaseTypeReferences(desc, func(child uint32) (TypeDesc, error) {
		return s.captureType(child, depth+1, cache)
	})
	if err == nil {
		cache[index] = resolved
	}
	return resolved, err
}

type coreTypeScope struct {
	types        []CoreTypeKind
	modules      []*CoreModuleType
	outer        []CoreTypeKind
	outerModules []*CoreModuleType
}

func (s *coreTypeScope) validateModuleType(idx uint32) error {
	if int(idx) >= len(s.types) {
		return fmt.Errorf("core type index %d out of bounds", idx)
	}
	if kind := s.types[idx]; kind != 0 && kind != CoreTypeModule {
		return fmt.Errorf("core type index %d is not a module type", idx)
	}
	return nil
}

func (s *coreTypeScope) moduleType(idx uint32) *CoreModuleType {
	if int(idx) >= len(s.modules) {
		return nil
	}
	return s.modules[idx]
}

func readInstanceDeclScoped(buf []byte, off int, instance *InstanceDesc, exports *externNameSet, scope *coreTypeScope) (int, error) {
	return readInstanceDeclScopes(buf, off, instance, exports, scope, nil)
}

func readInstanceDeclScopes(buf []byte, off int, instance *InstanceDesc, exports *externNameSet, scope *coreTypeScope, typeScope *componentTypeScope) (int, error) {
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	tag := buf[off]
	off++
	switch tag {
	case 0x01: // type: a deftype
		var outer []CoreTypeKind
		var outerModules []*CoreModuleType
		if scope != nil {
			outer = scope.types
			outerModules = scope.modules
		}
		td, next, err := readDeftypeDescTypeScope(buf, off, outer, outerModules, typeScope)
		if _, resource := td.(ResourceDesc); err == nil && resource {
			return next, fmt.Errorf("resources can only be defined within a concrete component")
		}
		if instance != nil && err == nil {
			instance.Types = append(instance.Types, td)
		}
		if typeScope != nil && err == nil {
			typeScope.appendType(td, ^uint32(0))
		}
		return next, err
	case 0x04: // export decl: externname externdesc
		name, attrs, next, err := readNameAttributes(buf, off)
		if err != nil {
			return next, err
		}
		sort, idx, hasIdx, next, err := readExterndesc(buf, next)
		if err == nil {
			err = validateNameAttributes(name, attrs, sort)
		}
		if err == nil && exports != nil {
			err = exports.add("export", name)
		}
		if err == nil && sort == 0x00 && scope != nil {
			err = scope.validateModuleType(idx)
		}
		if err == nil && hasIdx && typeScope != nil {
			err = typeScope.validateExtern(sort, idx, false)
		}
		if err == nil && sort == 0x01 && typeScope != nil {
			err = typeScope.validateResourceFunction(name, idx, false)
		}
		if instance != nil && err == nil {
			switch sort {
			case 0x01:
				instance.Exports[name] = TypeRef{TypeIndex: &idx}
			case 0x00:
				if scope != nil {
					instance.CoreModules[name] = scope.moduleType(idx)
				}
			case 0x03:
				local := uint32(len(instance.Types))
				instance.TypeExports[name] = local
				var td TypeDesc
				if hasIdx {
					instance.localAliases[local] = idx
				} else {
					td = ResourceDesc{Rep: TypeRef{Primitive: "s32"}}
				}
				instance.Types = append(instance.Types, td)
			case 0x05:
				if instance.InstanceExports == nil {
					instance.InstanceExports = make(map[string]uint32)
				}
				instance.InstanceExports[name] = idx
				instance.OtherExports[name] = sort
			default:
				instance.OtherExports[name] = sort
			}
		}
		if typeScope != nil && err == nil && sort == 0x03 {
			var td TypeDesc
			identity := ^uint32(0)
			if hasIdx {
				td = typeScope.resolve(idx)
				identity = typeScope.identity(idx)
			} else {
				td = ResourceDesc{Rep: TypeRef{Primitive: "s32"}}
			}
			if hasIdx {
				err = typeScope.recordVisibilityError(typeScope.validateVisibilityType(idx, false, make(map[uint32]struct{})))
				if err != nil {
					return next, err
				}
			}
			local := typeScope.appendType(td, identity)
			if hasIdx {
				typeScope.recordAliasedResource(local, typeScope.resourceTypeDepth(idx, make(map[uint32]bool)))
			}
			typeScope.markVisible(local, false)
			if _, resource := td.(ResourceDesc); resource {
				typeScope.nameResource(name, local, false)
			}
		}
		return next, err
	case 0x02: // alias
		err := validateTypeDeclaratorAlias(buf, off)
		next := off
		if err == nil {
			next, err = readAlias(buf, off)
		}
		if err == nil && scope != nil {
			if kind, module, aliasesCoreType := coreTypeAliasMetadata(buf, off, scope); aliasesCoreType {
				scope.types = append(scope.types, kind)
				scope.modules = append(scope.modules, module)
			}
		}
		if err == nil && instance != nil && buf[off] == 0x03 {
			local := uint32(len(instance.Types))
			instance.Types = append(instance.Types, nil)
			if buf[off+1] == 0x02 { // outer
				count, width, _ := leb128.LoadUint32(buf[off+2:])
				index, _, _ := leb128.LoadUint32(buf[off+2+int(width):])
				switch {
				case count == 0:
					instance.localAliases[local] = index
				case typeScope == nil && count == 1,
					typeScope != nil && count == uint32(typeScope.nesting):
					// Count every enclosing instance type up to the
					// component's type space, including nested interfaces.
					instance.outerAliases[local] = index
				case typeScope != nil && count < uint32(typeScope.nesting):
					if instance.enclosingAliases == nil {
						instance.enclosingAliases = make(map[uint32]instanceTypeAlias)
					}
					instance.enclosingAliases[local] = instanceTypeAlias{count, index}
				}
			}
		}
		if err == nil && typeScope != nil {
			err = typeScope.appendTypeAlias(buf, off)
		}
		return next, err
	case 0x00: // core:type -- a core func/module type defined inline in the
		// instance or component type. It carries no runtime obligation (these
		// type-only validation shapes are opaque tags -- see the package doc);
		// consume its bytes to stay synchronized.
		if off >= len(buf) {
			return off, ErrTruncatedBinary
		}
		next, kinds, module, err := readComponentCoretypeDef(buf, off)
		if err == nil && scope != nil {
			base := len(scope.types)
			scope.types = append(scope.types, kinds...)
			for range kinds {
				scope.modules = append(scope.modules, nil)
			}
			if module != nil {
				scope.modules[base] = module
			}
		}
		return next, err
	default:
		return off, fmt.Errorf("instancedecl: invalid tag %#x", tag)
	}
}

func validateTypeDeclaratorAlias(buf []byte, off int) error {
	if off >= len(buf) {
		return ErrTruncatedBinary
	}
	sort := buf[off]
	off++
	var coreSort byte
	if sort == 0x00 {
		if off >= len(buf) {
			return ErrTruncatedBinary
		}
		coreSort = buf[off]
		off++
	}
	if off >= len(buf) {
		return ErrTruncatedBinary
	}
	target := buf[off]
	switch target {
	case 0x00: // alias export
		if sort != 0x03 && sort != 0x05 {
			return fmt.Errorf("aliases in a component or instance type may only refer to types or instances")
		}
	case 0x01: // alias core export
		return fmt.Errorf("aliases in a component or instance type may only refer to types or instances")
	case 0x02: // alias outer
		if sort != 0x03 && !(sort == 0x00 && coreSort == 0x10) {
			return fmt.Errorf("outer aliases in a component or instance type may only refer to types")
		}
	}
	return nil
}

func coreTypeAliasMetadata(buf []byte, off int, scope *coreTypeScope) (CoreTypeKind, *CoreModuleType, bool) {
	if off+3 > len(buf) || buf[off] != 0x00 || buf[off+1] != 0x10 {
		return 0, nil, false
	}
	if buf[off+2] != 0x02 { // export aliases have no statically known kind
		return 0, nil, true
	}
	count, width, err := leb128.LoadUint32(buf[off+3:])
	if err != nil {
		return 0, nil, true
	}
	idx, _, err := leb128.LoadUint32(buf[off+3+int(width):])
	if err != nil {
		return 0, nil, true
	}
	var source []CoreTypeKind
	var modules []*CoreModuleType
	switch count {
	case 0:
		source = scope.types
		modules = scope.modules
	case 1:
		source = scope.outer
		modules = scope.outerModules
	default:
		return 0, nil, true
	}
	if int(idx) >= len(source) {
		return 0, nil, true
	}
	var module *CoreModuleType
	if int(idx) < len(modules) {
		module = modules[idx]
	}
	return source[idx], module, true
}

// readCoretypeDef consumes one component-level core:type definition. A bare
// 0x50 is the component model's module type; WebAssembly 3.0's colliding
// non-final subtype encoding is disambiguated here by its required 0x00 prefix.
func readCoretypeDef(buf []byte, off int) (int, error) {
	next, _, _, err := readComponentCoretypeDef(buf, off)
	return next, err
}

func readComponentCoretypeDef(buf []byte, off int) (int, []CoreTypeKind, *CoreModuleType, error) {
	if off >= len(buf) {
		return off, nil, nil, ErrTruncatedBinary
	}
	tag := buf[off]
	switch tag {
	case 0x50: // core:moduletype = vec(core:moduledecl)
		off++
		count, next, err := readBoundedVecCount(buf, off, 1)
		if err != nil {
			return off, nil, nil, err
		}
		off = next
		state := coreModuleTypeState{
			imports: make(map[string]struct{}),
			exports: make(map[string]struct{}),
		}
		for i := uint32(0); i < count; i++ {
			if off, err = readCoreModuleDeclWithState(buf, off, &state); err != nil {
				return off, nil, nil, fmt.Errorf("coremoduledecl[%d]: %w", i, err)
			}
		}
		module := &CoreModuleType{Types: state.wasmTypes, Imports: state.importTypes, Exports: state.exportTypes}
		return off, []CoreTypeKind{CoreTypeModule}, module, nil
	case 0x00: // prefixed non-final subtype, required at component level
		if off+1 >= len(buf) {
			return len(buf), nil, nil, ErrTruncatedBinary
		}
		if buf[off+1] != 0x50 {
			return off + 2, nil, nil, fmt.Errorf("core:type: invalid prefixed subtype tag %#x", buf[off+1])
		}
		next, kind, err := readCoreSubtype(buf, off+1)
		return next, []CoreTypeKind{kind}, nil, err
	case 0x4e, 0x4f, 0x60, 0x5f, 0x5e:
		next, kinds, err := readCoreRecType(buf, off)
		return next, kinds, nil, err
	default:
		return off + 1, nil, nil, fmt.Errorf("core:type: invalid tag %#x", tag)
	}
}

type coreModuleTypeState struct {
	types       []CoreTypeKind
	wasmTypes   []corewasm.RecType
	imports     map[string]struct{}
	exports     map[string]struct{}
	importTypes []CoreModuleTypeImport
	exportTypes []CoreModuleTypeExport
}

func readCoreValtypeVec(buf []byte, off int) (int, error) {
	count, next, err := readBoundedVecCount(buf, off, 1)
	if err != nil {
		return off, err
	}
	off = next
	for range count {
		if off, err = readCoreValType(buf, off); err != nil {
			return off, err
		}
	}
	return off, nil
}

func readCoreRecType(buf []byte, off int) (int, []CoreTypeKind, error) {
	if off >= len(buf) {
		return off, nil, ErrTruncatedBinary
	}
	if buf[off] != 0x4e {
		next, kind, err := readCoreSubtype(buf, off)
		return next, []CoreTypeKind{kind}, err
	}
	count, next, err := readBoundedVecCount(buf, off+1, 1)
	if err != nil {
		return off + 1, nil, err
	}
	off = next
	kinds := make([]CoreTypeKind, count)
	for i := range count {
		off, kinds[i], err = readCoreSubtype(buf, off)
		if err != nil {
			return off, nil, fmt.Errorf("subtype[%d]: %w", i, err)
		}
	}
	return off, kinds, nil
}

func readCoreSubtype(buf []byte, off int) (int, CoreTypeKind, error) {
	if off >= len(buf) {
		return off, 0, ErrTruncatedBinary
	}
	if buf[off] == 0x4f || buf[off] == 0x50 {
		var err error
		off++
		count, next, err := readBoundedVecCount(buf, off, 1)
		if err != nil {
			return off, 0, err
		}
		off = next
		for range count {
			_, n, err := leb128.LoadUint32(buf[off:])
			if err != nil {
				return off, 0, err
			}
			off += int(n)
		}
	}
	for off < len(buf) && (buf[off] == 0x4c || buf[off] == 0x4d) {
		off++
		_, n, err := leb128.LoadUint32(buf[off:])
		if err != nil {
			return off, 0, err
		}
		off += int(n)
	}
	return readCoreCompType(buf, off)
}

func readCoreCompType(buf []byte, off int) (int, CoreTypeKind, error) {
	if off >= len(buf) {
		return off, 0, ErrTruncatedBinary
	}
	kind := CoreTypeKind(buf[off])
	off++
	var err error
	switch kind {
	case CoreTypeFunc:
		if off, err = readCoreValtypeVec(buf, off); err != nil {
			return off, 0, err
		}
		off, err = readCoreValtypeVec(buf, off)
	case CoreTypeStruct:
		var count uint32
		count, off, err = readBoundedVecCount(buf, off, 1)
		if err == nil {
			for range count {
				off, err = readCoreFieldType(buf, off)
				if err != nil {
					break
				}
			}
		}
	case CoreTypeArray:
		off, err = readCoreFieldType(buf, off)
	default:
		return off, 0, fmt.Errorf("core composite type: invalid tag %#x", byte(kind))
	}
	return off, kind, err
}

func readCoreFieldType(buf []byte, off int) (int, error) {
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	var err error
	if buf[off] == 0x77 || buf[off] == 0x78 {
		off++
	} else if off, err = readCoreValType(buf, off); err != nil {
		return off, err
	}
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	if buf[off] != 0x00 && buf[off] != 0x01 {
		return off + 1, fmt.Errorf("core field type: invalid mutability %#x", buf[off])
	}
	return off + 1, nil
}

func readCoreValType(buf []byte, off int) (int, error) {
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	switch buf[off] {
	case 0x7f, 0x7e, 0x7d, 0x7c, 0x7b:
		return off + 1, nil
	case 0x63, 0x64:
		off++
		if off < len(buf) && buf[off] == 0x62 {
			off++
		}
		_, n, err := leb128.LoadInt33AsInt64(buf[off:])
		return off + int(n), err
	default:
		if buf[off] >= 0x69 && buf[off] <= 0x74 {
			return off + 1, nil
		}
		return off + 1, fmt.Errorf("core value type: invalid tag %#x", buf[off])
	}
}

// readCoreModuleDecl consumes one core:moduledecl inside a core module type:
// an import (0x00), a nested core type (0x01), a core alias (0x02), or an
// export (0x03).
func readCoreModuleDecl(buf []byte, off int) (int, error) {
	return readCoreModuleDeclWithState(buf, off, nil)
}

func readCoreModuleDeclWithState(buf []byte, off int, state *coreModuleTypeState) (int, error) {
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	tag := buf[off]
	off++
	switch tag {
	case 0x00: // import: nm nm core:importdesc
		var err error
		var moduleName, name string
		if moduleName, off, err = readName(buf, off); err != nil {
			return off, err
		}
		if name, off, err = readName(buf, off); err != nil {
			return off, err
		}
		if state != nil {
			fullName := moduleName + ":" + name
			if _, exists := state.imports[fullName]; exists {
				return off, fmt.Errorf("duplicate import name `%s`", fullName)
			}
			state.imports[fullName] = struct{}{}
		}
		next, typ, err := readCoreImportdescForModule(buf, off, state)
		if err == nil && state != nil {
			state.importTypes = append(state.importTypes, CoreModuleTypeImport{Module: moduleName, Name: name, Type: typ})
		}
		return next, err
	case 0x01: // type: core:rectype
		typeDef, width, err := corewasm.DecodeRecTypePrefix(buf[off:])
		next := off + width
		kinds := coreRecTypeKinds(typeDef)
		if err == nil && state != nil {
			state.types = append(state.types, kinds...)
			state.wasmTypes = append(state.wasmTypes, typeDef)
		}
		return next, err
	case 0x02: // alias: core:alias -- sort byte + target; consumed conservatively
		next, err := readCoreModuleAlias(buf, off)
		if err == nil && state != nil {
			// The outer scope is intentionally opaque here. Record the index
			// position while deferring its concrete kind to full validation.
			state.types = append(state.types, 0)
		}
		return next, err
	case 0x03: // export: nm core:importdesc
		var err error
		var name string
		if name, off, err = readName(buf, off); err != nil {
			return off, err
		}
		if state != nil {
			if _, exists := state.exports[name]; exists {
				return off, fmt.Errorf("export name `%s` already defined", name)
			}
			state.exports[name] = struct{}{}
		}
		next, typ, err := readCoreImportdescForModule(buf, off, state)
		if err == nil && state != nil {
			state.exportTypes = append(state.exportTypes, CoreModuleTypeExport{Name: name, Type: typ})
		}
		return next, err
	default:
		return off, fmt.Errorf("coremoduledecl: invalid tag %#x", tag)
	}
}

func coreRecTypeKinds(t corewasm.RecType) []CoreTypeKind {
	kinds := make([]CoreTypeKind, len(t.SubTypes))
	for i := range t.SubTypes {
		switch t.SubTypes[i].Comp.Kind {
		case corewasm.CompFunc:
			kinds[i] = CoreTypeFunc
		case corewasm.CompStruct:
			kinds[i] = CoreTypeStruct
		case corewasm.CompArray:
			kinds[i] = CoreTypeArray
		}
	}
	return kinds
}

func readCoreImportdescForModule(buf []byte, off int, state *coreModuleTypeState) (int, corewasm.ExternType, error) {
	if off >= len(buf) {
		return off, corewasm.ExternType{}, ErrTruncatedBinary
	}
	sort := buf[off]
	typ, width, err := corewasm.DecodeExternTypePrefix(buf[off:])
	next := off + width
	if err == nil {
		err = validateCoreExternType(typ)
	}
	if err != nil || state == nil || (sort != 0x00 && sort != 0x04) {
		return next, typ, err
	}
	idxOff := off + 1
	if sort == 0x04 {
		idxOff++ // tag attribute byte
	}
	idx, _, err := leb128.LoadUint32(buf[idxOff:])
	if err != nil {
		return idxOff, typ, err
	}
	if int(idx) >= len(state.types) {
		return next, typ, fmt.Errorf("type index out of bounds")
	}
	if kind := state.types[idx]; kind != 0 && kind != CoreTypeFunc {
		return next, typ, fmt.Errorf("type index %d is not a function type", idx)
	}
	return next, typ, nil
}

func validateCoreExternType(typ corewasm.ExternType) error {
	switch typ.Kind {
	case corewasm.ExternTable:
		limits := typ.TableType().Limits
		if limits.HasMax && limits.Min > limits.Max {
			return fmt.Errorf("table minimum %d exceeds maximum %d", limits.Min, limits.Max)
		}
	case corewasm.ExternMem:
		memory := typ.MemType()
		limits := memory.Limits
		if limits.HasMax && limits.Min > limits.Max {
			return fmt.Errorf("memory minimum %d exceeds maximum %d", limits.Min, limits.Max)
		}
		maxPages := uint64(1 << 16)
		if limits.Addr64 {
			maxPages = 1 << 48
		}
		if limits.Min > maxPages || limits.HasMax && limits.Max > maxPages {
			return fmt.Errorf("memory size must be at most %d pages", maxPages)
		}
	}
	return nil
}

// readCoreImportdesc consumes every core external type used by module-type
// imports and exports.
func readCoreImportdesc(buf []byte, off int) (int, error) {
	typ, width, err := corewasm.DecodeExternTypePrefix(buf[off:])
	if err == nil {
		err = validateCoreExternType(typ)
	}
	return off + width, err
}

func readCoreRefType(buf []byte, off int) (int, error) {
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	if buf[off] >= 0x69 && buf[off] <= 0x74 {
		return off + 1, nil
	}
	if buf[off] != 0x63 && buf[off] != 0x64 {
		return off + 1, fmt.Errorf("core reference type: invalid tag %#x", buf[off])
	}
	off++
	if off < len(buf) && buf[off] == 0x62 {
		off++
	}
	_, n, err := leb128.LoadInt33AsInt64(buf[off:])
	return off + int(n), err
}

func readCoreLimits(buf []byte, off int, memory bool) (int, error) {
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	flag := buf[off]
	off++
	if memory {
		if flag > 0x07 || flag == 0x02 || flag == 0x06 {
			return off, fmt.Errorf("core memory type: invalid limits flag %#x", flag)
		}
	} else if flag != 0x00 && flag != 0x01 && flag != 0x04 && flag != 0x05 {
		return off, fmt.Errorf("core table type: invalid limits flag %#x", flag)
	}
	wide := flag >= 0x04
	hasMax := flag&0x01 != 0
	if wide {
		_, n, err := leb128.LoadUint64(buf[off:])
		if err != nil {
			return off, err
		}
		off += int(n)
		if hasMax {
			_, n, err = leb128.LoadUint64(buf[off:])
			return off + int(n), err
		}
		return off, nil
	}
	_, n, err := leb128.LoadUint32(buf[off:])
	if err != nil {
		return off, err
	}
	off += int(n)
	if hasMax {
		_, n, err = leb128.LoadUint32(buf[off:])
		return off + int(n), err
	}
	return off, nil
}

// readCoreModuleAlias consumes a core:alias inside a core module type: a sort
// byte then a target (0x00 export: instanceidx + name, 0x01 outer: ct + idx).
func readCoreModuleAlias(buf []byte, off int) (int, error) {
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	if buf[off] != 0x10 { // core type sort
		return off + 1, fmt.Errorf("invalid leading byte (%#x) for outer alias kind", buf[off])
	}
	off++
	if off >= len(buf) {
		return off, ErrTruncatedBinary
	}
	target := buf[off]
	off++
	switch target {
	case 0x01: // outer: ct idx
		_, n, err := leb128.LoadUint32(buf[off:])
		if err != nil {
			return off, err
		}
		off += int(n)
		_, n, err = leb128.LoadUint32(buf[off:])
		if err != nil {
			return off, err
		}
		return off + int(n), nil
	default:
		return off, fmt.Errorf("invalid leading byte (%#x) for outer alias target", target)
	}
}

// skipName consumes a name = vec(byte) (leb length + that many bytes).
func skipName(buf []byte, off int) (int, error) {
	_, off, err := readName(buf, off)
	return off, err
}

func readName(buf []byte, off int) (string, int, error) {
	n, m, err := leb128.LoadUint32(buf[off:])
	if err != nil {
		return "", off, err
	}
	off += int(m)
	if uint64(n) > uint64(len(buf)-off) {
		return "", off, ErrTruncatedBinary
	}
	return string(buf[off : off+int(n)]), off + int(n), nil
}

// readInstancetypeDesc retains an instance type's function exports and local
// type space so canonical lowers can inspect declared function signatures.
func readInstancetypeDesc(buf []byte, off int) (InstanceDesc, int, error) {
	return readInstancetypeDescScoped(buf, off, nil, nil)
}

func readInstancetypeDescScoped(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType) (InstanceDesc, int, error) {
	return readInstancetypeDescScopes(buf, off, outerCoreTypes, outerCoreModules, nil)
}

func readInstancetypeDescScopes(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType, outerTypes []TypeDesc) (InstanceDesc, int, error) {
	return readInstancetypeDescTypeScope(buf, off, outerCoreTypes, outerCoreModules, &componentTypeScope{types: outerTypes})
}

func readInstancetypeDescTypeScope(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType, parent *componentTypeScope) (InstanceDesc, int, error) {
	count, next, err := readBoundedVecCount(buf, off, 1)
	if err != nil {
		return InstanceDesc{}, off, err
	}
	off = next
	desc := InstanceDesc{
		Exports: make(map[string]TypeRef), CoreModules: make(map[string]*CoreModuleType), TypeExports: make(map[string]uint32),
		OtherExports: make(map[string]byte),
		localAliases: make(map[uint32]uint32), outerAliases: make(map[uint32]uint32),
	}
	var exports externNameSet
	scope := coreTypeScope{outer: outerCoreTypes, outerModules: outerCoreModules}
	typeScope := nestedTypeScope(parent)
	typeScope.deferVisibility = true
	for i := range count {
		off, err = readInstanceDeclScopes(buf, off, &desc, &exports, &scope, &typeScope)
		if err != nil {
			return InstanceDesc{}, off, fmt.Errorf("instancedecl[%d]: %w", i, err)
		}
	}
	desc.ExternalValid = typeScope.visibilityErr == nil
	desc.resourceDepth = max(0, typeScope.resourceDepth-1)
	if typeScope.visibilityErr != nil {
		desc.ExternalError = typeScope.visibilityErr.Error()
	}
	return desc, off, nil
}

// readDeftypeDesc consumes one deftype and returns a TypeDesc, OR a kind string
// for backward compatibility. This is the main entry point for building
// descriptors.
func readDeftypeDesc(buf []byte, off int) (TypeDesc, int, error) {
	return readDeftypeDescScoped(buf, off, nil, nil)
}

func readDeftypeDescScoped(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType) (TypeDesc, int, error) {
	return readDeftypeDescScopes(buf, off, outerCoreTypes, outerCoreModules, nil)
}

func readDeftypeDescScopes(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType, outerTypes []TypeDesc) (TypeDesc, int, error) {
	return readDeftypeDescTypeScope(buf, off, outerCoreTypes, outerCoreModules, &componentTypeScope{types: outerTypes})
}

func readDeftypeDescTypeScope(buf []byte, off int, outerCoreTypes []CoreTypeKind, outerCoreModules []*CoreModuleType, parent *componentTypeScope) (TypeDesc, int, error) {
	if parent != nil && parent.nesting >= maxComponentTypeDepth {
		return nil, off, fmt.Errorf("type nesting is too deep (maximum %d)", maxComponentTypeDepth)
	}
	if off >= len(buf) {
		return nil, off, ErrTruncatedBinary
	}
	tag := buf[off]
	off++
	switch {
	case tag == 0x40:
		d, off, err := readFunctypeDesc(buf, off)
		return d, off, err
	case tag == 0x43: // async func: same grammar as 0x40, marked async.
		d, off, err := readFunctypeDesc(buf, off)
		d.Async = true
		return d, off, err
	case tag == 0x41:
		d, off, err := readComponenttypeDescTypeScope(buf, off, outerCoreTypes, outerCoreModules, parent)
		return d, off, err
	case tag == 0x42:
		d, off, err := readInstancetypeDescTypeScope(buf, off, outerCoreTypes, outerCoreModules, parent)
		return d, off, err
	case tag == 0x3f:
		d, off, err := readResourcetypeDesc(buf, off)
		return d, off, err
	case isPrimValtype(tag):
		return PrimitiveDesc{Prim: primName(tag)}, off, nil
	default:
		d, off, err := readDefvaltypeDesc(buf, off, tag)
		return d, off, err
	}
}
