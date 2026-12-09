package abi

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"

	bintype "github.com/wago-org/component-model/internal/binary"
)

// Realloc is the guest memory allocator used when lowering strings/lists into
// linear memory. It behaves like the WebAssembly memory.grow/realloc: given an
// existing (origPtr, origSize), it allocates newSize bytes aligned to align,
// returning the new pointer (unaligned when align == 1); for a fresh grow,
// origPtr and origSize are 0.
//
// It is a struct rather than a bare func so it can carry the call context WITHOUT
// a per-call closure: the Call func is built once at bind time (it captures only
// the core cabi_realloc function), and Ctx is filled in per call. A zero Call
// means the module exports no cabi_realloc, and grow fails loud. Passed by value
// through the lower/store tree; it stays on the stack (nothing retains it).
type Realloc struct {
	Ctx      context.Context
	Encoding StringEncoding
	Call     func(ctx context.Context, origPtr, origSize, align, newSize uint32) (uint32, error)
	Memory   interface {
		Bytes() ([]byte, bool)
	}
	view *[]byte
}

const maxListElements = 1 << 20

func checkedRange(memLen int, ptr, size uint32) (start, end int, err error) {
	end64 := uint64(ptr) + uint64(size)
	if end64 > uint64(memLen) {
		return 0, 0, fmt.Errorf("buffer overflow: ptr=%d size=%d mem_len=%d", ptr, size, memLen)
	}
	return int(ptr), int(end64), nil
}

func checkedByteLength(length, elemSize uint32) (uint32, error) {
	byteLen := uint64(length) * uint64(elemSize)
	if byteLen > math.MaxUint32 {
		return 0, fmt.Errorf("canonical ABI list byte length overflow: length=%d elem_size=%d", length, elemSize)
	}
	return uint32(byteLen), nil
}

// Grow performs one allocation, threading Ctx into the cached Call.
func (r Realloc) Grow(origPtr, origSize, align, newSize uint32) (uint32, error) {
	if r.Call == nil {
		return 0, fmt.Errorf("component/abi: memory allocation requires a \"cabi_realloc\" export on the core module, which is not present")
	}
	return r.Call(r.Ctx, origPtr, origSize, align, newSize)
}

// growMemory renews the slice if cabi_realloc grew linear memory. Existing
// slices can become stale even for addresses below the old memory limit.
func (r Realloc) growMemory(mem []byte, origPtr, origSize, align, size uint32) (uint32, []byte, error) {
	ptr, err := r.Grow(origPtr, origSize, align, size)
	if err != nil {
		return 0, nil, err
	}
	mem = r.currentMemory(mem)
	if r.Memory != nil {
		var ok bool
		mem, ok = r.Memory.Bytes()
		if !ok {
			return 0, nil, fmt.Errorf("cannot read linear memory after realloc")
		}
		if r.view != nil {
			*r.view = mem
		}
	}
	return ptr, mem, nil
}

func (r Realloc) currentMemory(fallback []byte) []byte {
	if r.view != nil {
		return *r.view
	}
	return fallback
}

// ReallocFunc adapts a context-free allocator into a Realloc (the ctx is
// ignored). For simple in-memory allocators -- notably tests -- that don't need
// the call context.
func ReallocFunc(fn func(origPtr, origSize, align, newSize uint32) (uint32, error)) Realloc {
	if fn == nil {
		return Realloc{}
	}
	return Realloc{Call: func(_ context.Context, o, os, a, n uint32) (uint32, error) { return fn(o, os, a, n) }}
}

// Load reads a value of the given type from memory at the given pointer.
// This mirrors the canonical ABI load() function.
func Load(mem []byte, ptr uint32, t bintype.TypeDesc, resolve Resolver) (Value, error) {
	return UTF8.Load(mem, ptr, t, resolve)
}

func (encoding StringEncoding) Load(mem []byte, ptr uint32, t bintype.TypeDesc, resolve Resolver) (Value, error) {
	budget := NewTransferLoadBudget()
	return memoryLoader{StringEncoding: encoding, budget: &budget}.load(mem, ptr, t, resolve)
}

// LoadBudget bounds the materialized host values in a single guest transfer.
// Aliased guest pointers do not reduce the cost of lifting repeated values.
type LoadBudget struct {
	remaining uint64
}

func NewTransferLoadBudget() LoadBudget {
	return LoadBudget{remaining: 64 << 20}
}

func (b *LoadBudget) reserve(bytes uint64) error {
	if b == nil {
		return nil
	}
	if bytes > b.remaining {
		return fmt.Errorf("canonical ABI copy budget exhausted")
	}
	b.remaining -= bytes
	return nil
}

// ReserveValues accounts for space used by a collection of boxed ABI values.
func (b *LoadBudget) ReserveValues(count uint64) error {
	if b == nil {
		return nil
	}
	// A boxed value occupies up to two machine words in the slice and can
	// retain a separate scalar, string header, or collection header.
	const bytesPerValue = 40
	if count > math.MaxUint64/bytesPerValue {
		return fmt.Errorf("canonical ABI copy budget exhausted")
	}
	return b.reserve(count * bytesPerValue)
}

func (b *LoadBudget) Load(encoding StringEncoding, mem []byte, ptr uint32, t bintype.TypeDesc, resolve Resolver) (Value, error) {
	return memoryLoader{StringEncoding: encoding, budget: b}.load(mem, ptr, t, resolve)
}

type memoryLoader struct {
	StringEncoding
	budget        *LoadBudget
	byteListTuple bool
}

// LoadArgumentTuple lifts a spilled host argument tuple. With byteLists, its
// direct list<u8> fields are owned byte slices instead of boxed element slices.
func (encoding StringEncoding) LoadArgumentTuple(mem []byte, ptr uint32, t bintype.TupleDesc, resolve Resolver, byteLists bool) (Value, error) {
	budget := NewTransferLoadBudget()
	return memoryLoader{StringEncoding: encoding, budget: &budget, byteListTuple: byteLists}.load(mem, ptr, t, resolve)
}

// IsByteList reports whether t is the canonical variable-length list<u8>.
func IsByteList(t bintype.TypeDesc, resolve Resolver) bool {
	list, ok := t.(bintype.ListDesc)
	if !ok {
		return false
	}
	element, err := resolveType(&list.Element, resolve)
	primitive, ok := element.(bintype.PrimitiveDesc)
	return err == nil && ok && primitive.Prim == "u8"
}

// LiftByteList copies guest bytes into storage owned by the host.
func LiftByteList(mem []byte, ptr, length uint32) ([]byte, error) {
	if length > maxListElements {
		return nil, fmt.Errorf("list element count %d exceeds limit %d", length, maxListElements)
	}
	start, end, err := checkedRange(len(mem), ptr, length)
	if err != nil {
		return nil, fmt.Errorf("byte list buffer: %w", err)
	}
	return bytes.Clone(mem[start:end]), nil
}

func loadByteList(mem []byte, offset uint32) (Value, error) {
	ptr, err := readU32LE(mem, offset)
	if err != nil {
		return nil, err
	}
	lengthOffset, err := checkedAdd(offset, 4)
	if err != nil {
		return nil, err
	}
	length, err := readU32LE(mem, lengthOffset)
	if err != nil {
		return nil, err
	}
	return LiftByteList(mem, ptr, length)
}

func (encoding memoryLoader) load(mem []byte, ptr uint32, t bintype.TypeDesc, resolve Resolver) (Value, error) {
	// Check alignment and bounds
	align, err := Alignment(t, resolve)
	if err != nil {
		return nil, err
	}
	if align != 0 && ptr%align != 0 {
		return nil, fmt.Errorf("load: pointer %d not aligned to %d", ptr, align)
	}

	size, err := Size(t, resolve)
	if err != nil {
		return nil, err
	}
	if _, _, err := checkedRange(len(mem), ptr, size); err != nil {
		return nil, fmt.Errorf("load: buffer overflow: ptr=%d size=%d mem_len=%d", ptr, size, len(mem))
	}

	return encoding.loadValue(mem, ptr, t, resolve)
}

func (encoding memoryLoader) loadValue(mem []byte, ptr uint32, t bintype.TypeDesc, resolve Resolver) (Value, error) {
	switch desc := t.(type) {
	case bintype.PrimitiveDesc:
		return encoding.loadPrimitive(mem, ptr, desc.Prim)

	case bintype.ListDesc:
		elemType, err := resolveType(&desc.Element, resolve)
		if err != nil {
			return nil, err
		}
		return encoding.loadList(mem, ptr, elemType, resolve)
	case bintype.FixedLengthListDesc:
		elemType, err := resolveType(&desc.Element, resolve)
		if err != nil {
			return nil, err
		}
		return encoding.loadListFromRange(mem, ptr, desc.Length, elemType, resolve)
	case bintype.MapDesc:
		return encoding.loadList(mem, ptr, desc.Pair(), resolve)

	case bintype.RecordDesc:
		return encoding.loadRecord(mem, ptr, desc, resolve)

	case bintype.VariantDesc:
		return encoding.loadVariant(mem, ptr, desc, resolve)

	case bintype.TupleDesc:
		return encoding.loadTuple(mem, ptr, desc, resolve)

	case bintype.FlagsDesc:
		return loadFlags(mem, ptr, desc)

	case bintype.EnumDesc:
		return loadEnum(mem, ptr, desc)

	case bintype.OptionDesc:
		elemType, err := resolveType(&desc.Element, resolve)
		if err != nil {
			return nil, err
		}
		return encoding.loadOption(mem, ptr, elemType, resolve)

	case bintype.ResultDesc:
		return encoding.loadResult(mem, ptr, desc, resolve)

	case bintype.OwnDesc, bintype.BorrowDesc, bintype.StreamDesc, bintype.FutureDesc:
		// stream/future values are opaque i32 handles, same load as own/borrow.
		return loadInt(mem, ptr, 4, false)

	default:
		return nil, fmt.Errorf("load: unsupported type %T", t)
	}
}

func (encoding memoryLoader) loadPrimitive(mem []byte, ptr uint32, prim string) (Value, error) {
	switch prim {
	case "bool":
		v, err := loadInt(mem, ptr, 1, false)
		if err != nil {
			return nil, err
		}
		return v.(uint32) != 0, nil

	case "u8":
		return loadInt(mem, ptr, 1, false)
	case "u16":
		return loadInt(mem, ptr, 2, false)
	case "u32":
		return loadInt(mem, ptr, 4, false)

	case "s8":
		return loadInt(mem, ptr, 1, true)
	case "s16":
		return loadInt(mem, ptr, 2, true)
	case "s32":
		return loadInt(mem, ptr, 4, true)

	case "u64":
		return loadInt(mem, ptr, 8, false)
	case "s64":
		return loadInt(mem, ptr, 8, true)

	case "f32":
		bits, err := loadInt(mem, ptr, 4, false)
		if err != nil {
			return nil, err
		}
		i32 := uint32(bits.(uint32))
		f := math.Float32frombits(i32)
		return f, nil

	case "f64":
		bits, err := loadInt(mem, ptr, 8, false)
		if err != nil {
			return nil, err
		}
		i64 := uint64(bits.(uint64))
		f := math.Float64frombits(i64)
		return f, nil

	case "char":
		v, err := loadInt(mem, ptr, 4, false)
		if err != nil {
			return nil, err
		}
		i := v.(uint32)
		if i >= 0x110000 {
			return nil, fmt.Errorf("load char: value %d out of range", i)
		}
		if i >= 0xD800 && i <= 0xDFFF {
			return nil, fmt.Errorf("load char: surrogate half %d not allowed", i)
		}
		return rune(i), nil

	case "string":
		return encoding.loadString(mem, ptr)

	case "error-context":
		// Opaque i32 handle -- same load as own/borrow.
		return loadInt(mem, ptr, 4, false)

	default:
		return nil, fmt.Errorf("load: unknown primitive %s", prim)
	}
}

// loadInt reads nbytes from memory at ptr as a little-endian integer.
func loadInt(mem []byte, ptr uint32, nbytes uint32, signed bool) (Value, error) {
	start, end, err := checkedRange(len(mem), ptr, nbytes)
	if err != nil {
		return nil, fmt.Errorf("loadInt: buffer overflow at ptr=%d nbytes=%d mem_len=%d", ptr, nbytes, len(mem))
	}

	bytes := mem[start:end]
	switch nbytes {
	case 1:
		v := uint32(bytes[0])
		if signed {
			if bytes[0]&0x80 != 0 {
				return int32(int8(bytes[0])), nil
			}
		}
		return v, nil

	case 2:
		v := binary.LittleEndian.Uint16(bytes)
		if signed {
			return int32(int16(v)), nil
		}
		return uint32(v), nil

	case 4:
		v := binary.LittleEndian.Uint32(bytes)
		if signed {
			return int32(v), nil
		}
		return v, nil

	case 8:
		v := binary.LittleEndian.Uint64(bytes)
		if signed {
			return int64(v), nil
		}
		return v, nil

	default:
		return nil, fmt.Errorf("loadInt: invalid nbytes %d", nbytes)
	}
}

// readU32LE reads an unsigned, little-endian 4-byte integer at ptr, exactly
// like loadInt(mem, ptr, 4, false) but returning a raw uint32 instead of a
// boxed Value. Factored out for loadString's own ptr/len fields, which are
// consumed as unboxed uint32s one line later (see loadString) -- boxing them
// into Value only to immediately type-assert back out is a wasted allocation
// on every string load, the hottest allocation on the string round-trip
// path. Error text matches loadInt's for the same failure so callers
// (including loadString) see identical messages.
func readU32LE(mem []byte, ptr uint32) (uint32, error) {
	const nbytes = 4
	start, end, err := checkedRange(len(mem), ptr, nbytes)
	if err != nil {
		return 0, fmt.Errorf("loadInt: buffer overflow at ptr=%d nbytes=%d mem_len=%d", ptr, nbytes, len(mem))
	}
	return binary.LittleEndian.Uint32(mem[start:end]), nil
}

// loadString reads a canonical string header and loads its contents.
func (encoding memoryLoader) loadString(mem []byte, ptr uint32) (Value, error) {
	// String is stored as: [ptr:4/8][len:4/8]
	// For now, assuming 32-bit pointers (4 bytes each)
	ptrSize := uint32(4)

	strPtr, err := readU32LE(mem, ptr)
	if err != nil {
		return nil, err
	}
	lenPtr, err := checkedAdd(ptr, ptrSize)
	if err != nil {
		return nil, fmt.Errorf("loadString: %w", err)
	}
	strLen, err := readU32LE(mem, lenPtr)
	if err != nil {
		return nil, err
	}

	if encoding.budget != nil {
		units := strLen
		if encoding.StringEncoding == Latin1UTF16 {
			units &^= utf16Tag
		}
		bytes := uint64(units)
		if encoding.StringEncoding != UTF8 {
			bytes *= 4 // UTF-8 output and growth headroom during conversion
		}
		if err := encoding.budget.reserve(bytes); err != nil {
			return nil, err
		}
	}
	s, err := encoding.loadStringFromRange(mem, strPtr, strLen)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (encoding memoryLoader) loadList(mem []byte, ptr uint32, elemType bintype.TypeDesc, resolve Resolver) (Value, error) {
	// List is stored as: [ptr:4/8][len:4/8]
	// For now, assuming 32-bit pointers (4 bytes each)
	ptrSize := uint32(4)

	listPtr, err := readU32LE(mem, ptr)
	if err != nil {
		return nil, err
	}
	lenPtr, err := checkedAdd(ptr, ptrSize)
	if err != nil {
		return nil, fmt.Errorf("loadList: %w", err)
	}
	listLen, err := readU32LE(mem, lenPtr)
	if err != nil {
		return nil, err
	}

	return encoding.loadListFromRange(mem, listPtr, listLen, elemType, resolve)
}

// loadListFromRange reads `length` elements of elemType starting at ptr.
// This mirrors the canonical ABI's load_list_from_range() (definitions.py).
// It is factored out of loadList so that the flat-ABI path (liftFlatList,
// where ptr/len arrive as two separate core values instead of already being
// packed together in memory) can reuse the exact same element-loading loop
// instead of a second implementation.
func (encoding memoryLoader) loadListFromRange(mem []byte, ptr, length uint32, elemType bintype.TypeDesc, resolve Resolver) ([]Value, error) {
	elemSize, err := sizeUnchecked(elemType, resolve)
	if err != nil {
		return nil, err
	}

	elemAlign, err := alignmentUnchecked(elemType, resolve)
	if err != nil {
		return nil, err
	}

	// Check bounds
	byteLen, err := checkedByteLength(length, elemSize)
	if err != nil {
		return nil, fmt.Errorf("loadListFromRange: %w", err)
	}
	if length > maxListElements {
		return nil, fmt.Errorf("loadListFromRange: list element count %d exceeds limit %d", length, maxListElements)
	}
	if _, _, err := checkedRange(len(mem), ptr, byteLen); err != nil {
		return nil, fmt.Errorf("loadListFromRange: list buffer overflow at ptr=%d len=%d mem_len=%d", ptr, byteLen, len(mem))
	}

	// Check alignment
	if elemAlign != 0 && ptr%elemAlign != 0 {
		return nil, fmt.Errorf("loadListFromRange: list pointer %d not aligned to %d", ptr, elemAlign)
	}

	if err := encoding.budget.ReserveValues(uint64(length)); err != nil {
		return nil, err
	}
	result := make([]Value, length)
	elemPtr := ptr
	for i := range length {
		v, err := encoding.loadValue(mem, elemPtr, elemType, resolve)
		if err != nil {
			return nil, fmt.Errorf("loadListFromRange[%d]: %w", i, err)
		}
		result[i] = v
		if i+1 < length {
			elemPtr, err = checkedAdd(elemPtr, elemSize)
			if err != nil {
				return nil, fmt.Errorf("loadListFromRange[%d]: %w", i, err)
			}
		}
	}
	return result, nil
}

func (encoding memoryLoader) loadRecord(mem []byte, ptr uint32, desc bintype.RecordDesc, resolve Resolver) (Value, error) {
	if err := encoding.budget.ReserveValues(uint64(len(desc.Fields))); err != nil {
		return nil, err
	}
	result := make([]Value, len(desc.Fields))
	offset := ptr

	for i, field := range desc.Fields {
		fieldType, err := resolveType(&field.Type, resolve)
		if err != nil {
			return nil, fmt.Errorf("loadRecord: field %s: %w", field.Name, err)
		}

		fieldAlign, err := alignmentUnchecked(fieldType, resolve)
		if err != nil {
			return nil, err
		}
		offset, err = checkedAlign(offset, fieldAlign)
		if err != nil {
			return nil, fmt.Errorf("loadRecord: field %s: %w", field.Name, err)
		}

		v, err := encoding.loadValue(mem, offset, fieldType, resolve)
		if err != nil {
			return nil, fmt.Errorf("loadRecord: field %s: %w", field.Name, err)
		}
		result[i] = v

		fieldSize, err := sizeUnchecked(fieldType, resolve)
		if err != nil {
			return nil, err
		}
		offset, err = checkedAdd(offset, fieldSize)
		if err != nil {
			return nil, fmt.Errorf("loadRecord: field %s: %w", field.Name, err)
		}
	}

	return result, nil
}

func (encoding memoryLoader) loadVariant(mem []byte, ptr uint32, desc bintype.VariantDesc, resolve Resolver) (Value, error) {
	// Read discriminant
	discType := DiscriminantType(len(desc.Cases))
	discSize, err := sizePrimitive(discType)
	if err != nil {
		return nil, err
	}

	discVal, err := loadInt(mem, ptr, discSize, false)
	if err != nil {
		return nil, err
	}
	caseIdx := discVal.(uint32)

	if int(caseIdx) >= len(desc.Cases) {
		return nil, fmt.Errorf("loadVariant: case index %d out of range [0,%d)", caseIdx, len(desc.Cases))
	}

	// Compute offset to payload
	offset, err := checkedAdd(ptr, discSize)
	if err != nil {
		return nil, fmt.Errorf("loadVariant: %w", err)
	}
	maxCaseAlign, err := MaxCaseAlignment(desc.Cases, resolve)
	if err != nil {
		return nil, err
	}
	offset, err = checkedAlign(offset, maxCaseAlign)
	if err != nil {
		return nil, fmt.Errorf("loadVariant: %w", err)
	}

	// Load payload if present
	c := desc.Cases[caseIdx]
	var payload Value
	if c.Type != nil {
		caseType, err := resolveType(c.Type, resolve)
		if err != nil {
			return nil, err
		}
		payload, err = encoding.loadValue(mem, offset, caseType, resolve)
		if err != nil {
			return nil, fmt.Errorf("loadVariant case %d: %w", caseIdx, err)
		}
	}

	return VariantValue{Disc: caseIdx, Payload: payload}, nil
}

func (encoding memoryLoader) loadTuple(mem []byte, ptr uint32, desc bintype.TupleDesc, resolve Resolver) (Value, error) {
	if err := encoding.budget.ReserveValues(uint64(len(desc.Elements))); err != nil {
		return nil, err
	}
	result := make([]Value, len(desc.Elements))
	offset := ptr
	fields := encoding
	fields.byteListTuple = false

	for i, elemRef := range desc.Elements {
		elemType, err := resolveType(&elemRef, resolve)
		if err != nil {
			return nil, fmt.Errorf("loadTuple: element %d: %w", i, err)
		}

		elemAlign, err := Alignment(elemType, resolve)
		if err != nil {
			return nil, err
		}
		offset, err = checkedAlign(offset, elemAlign)
		if err != nil {
			return nil, fmt.Errorf("loadTuple: element %d: %w", i, err)
		}

		var v Value
		if encoding.byteListTuple && IsByteList(elemType, resolve) {
			v, err = loadByteList(mem, offset)
		} else {
			v, err = fields.loadValue(mem, offset, elemType, resolve)
		}
		if err != nil {
			return nil, fmt.Errorf("loadTuple: element %d: %w", i, err)
		}
		result[i] = v

		elemSize, err := Size(elemType, resolve)
		if err != nil {
			return nil, err
		}
		offset, err = checkedAdd(offset, elemSize)
		if err != nil {
			return nil, fmt.Errorf("loadTuple: element %d: %w", i, err)
		}
	}

	return result, nil
}

func loadFlags(mem []byte, ptr uint32, desc bintype.FlagsDesc) (Value, error) {
	flagsSize, err := sizeFlagsNumLabels(len(desc.Names))
	if err != nil {
		return nil, err
	}

	bits, err := loadInt(mem, ptr, flagsSize, false)
	if err != nil {
		return nil, err
	}

	return bits, nil
}

func loadEnum(mem []byte, ptr uint32, desc bintype.EnumDesc) (Value, error) {
	enumSize, err := sizeEnumNumCases(len(desc.Cases))
	if err != nil {
		return nil, err
	}

	caseIdx, err := loadInt(mem, ptr, enumSize, false)
	if err != nil {
		return nil, err
	}

	idx := caseIdx.(uint32)
	if int(idx) >= len(desc.Cases) {
		return nil, fmt.Errorf("loadEnum: case index %d out of range [0,%d)", idx, len(desc.Cases))
	}

	return idx, nil
}

func (encoding memoryLoader) loadOption(mem []byte, ptr uint32, elemType bintype.TypeDesc, resolve Resolver) (Value, error) {
	// Option is a variant with discriminant (0=none, 1=some)
	// Read discriminant (u8)
	disc, err := loadInt(mem, ptr, 1, false)
	if err != nil {
		return nil, err
	}

	discIdx := disc.(uint32)
	offset, err := checkedAdd(ptr, 1)
	if err != nil {
		return nil, fmt.Errorf("loadOption: %w", err)
	}

	// Align to element type alignment
	elemAlign, err := Alignment(elemType, resolve)
	if err != nil {
		return nil, err
	}
	offset, err = checkedAlign(offset, elemAlign)
	if err != nil {
		return nil, fmt.Errorf("loadOption: %w", err)
	}

	switch discIdx {
	case 0:
		// None - represented as nil Value
		return nil, nil
	case 1:
		// Some
		return encoding.loadValue(mem, offset, elemType, resolve)
	default:
		return nil, fmt.Errorf("loadOption: invalid discriminant %d", discIdx)
	}
}

func (encoding memoryLoader) loadResult(mem []byte, ptr uint32, desc bintype.ResultDesc, resolve Resolver) (Value, error) {
	// Result is a variant with discriminant (0=ok, 1=err)
	disc, err := loadInt(mem, ptr, 1, false)
	if err != nil {
		return nil, err
	}

	discIdx := disc.(uint32)
	offset, err := checkedAdd(ptr, 1)
	if err != nil {
		return nil, fmt.Errorf("loadResult: %w", err)
	}

	// Compute max alignment of both arms
	maxAlign := uint32(1)
	if desc.Ok != nil {
		okType, err := resolveType(desc.Ok, resolve)
		if err != nil {
			return nil, err
		}
		okAlign, err := Alignment(okType, resolve)
		if err != nil {
			return nil, err
		}
		if okAlign > maxAlign {
			maxAlign = okAlign
		}
	}
	if desc.Err != nil {
		errType, err := resolveType(desc.Err, resolve)
		if err != nil {
			return nil, err
		}
		errAlign, err := Alignment(errType, resolve)
		if err != nil {
			return nil, err
		}
		if errAlign > maxAlign {
			maxAlign = errAlign
		}
	}
	offset, err = checkedAlign(offset, maxAlign)
	if err != nil {
		return nil, fmt.Errorf("loadResult: %w", err)
	}

	switch discIdx {
	case 0:
		// Ok
		var payload Value
		if desc.Ok != nil {
			okType, err := resolveType(desc.Ok, resolve)
			if err != nil {
				return nil, err
			}
			payload, err = encoding.loadValue(mem, offset, okType, resolve)
			if err != nil {
				return nil, fmt.Errorf("loadResult ok: %w", err)
			}
		}
		return ResultValue{IsErr: false, Payload: payload}, nil
	case 1:
		// Err
		var payload Value
		if desc.Err != nil {
			errType, err := resolveType(desc.Err, resolve)
			if err != nil {
				return nil, err
			}
			payload, err = encoding.loadValue(mem, offset, errType, resolve)
			if err != nil {
				return nil, fmt.Errorf("loadResult err: %w", err)
			}
		}
		return ResultValue{IsErr: true, Payload: payload}, nil
	default:
		return nil, fmt.Errorf("loadResult: invalid discriminant %d", discIdx)
	}
}

// Store writes a value of the given type to memory at the given pointer.
// This mirrors the canonical ABI store() function.
func Store(mem []byte, ptr uint32, t bintype.TypeDesc, v Value, resolve Resolver, realloc Realloc) error {
	return StoreIn(&mem, ptr, t, v, resolve, realloc)
}

// StoreIn updates the caller's memory view along with the guest value, so
// adjacent stores can safely reuse it if a nested payload grows the memory.
func StoreIn(mem *[]byte, ptr uint32, t bintype.TypeDesc, v Value, resolve Resolver, realloc Realloc) error {
	// Check alignment and bounds
	align, err := Alignment(t, resolve)
	if err != nil {
		return err
	}
	if align != 0 && ptr%align != 0 {
		return fmt.Errorf("store: pointer %d not aligned to %d", ptr, align)
	}

	size, err := Size(t, resolve)
	if err != nil {
		return err
	}
	if _, _, err := checkedRange(len(*mem), ptr, size); err != nil {
		return fmt.Errorf("store: buffer overflow: ptr=%d size=%d mem_len=%d", ptr, size, len(*mem))
	}

	if realloc.Memory != nil {
		realloc.view = mem
	}
	return storeValue(*mem, ptr, t, v, resolve, realloc)
}

func storeValue(mem []byte, ptr uint32, t bintype.TypeDesc, v Value, resolve Resolver, realloc Realloc) error {
	mem = realloc.currentMemory(mem)
	switch desc := t.(type) {
	case bintype.PrimitiveDesc:
		return storePrimitive(mem, ptr, desc.Prim, v, realloc)

	case bintype.ListDesc:
		elemType, err := resolveType(&desc.Element, resolve)
		if err != nil {
			return err
		}
		return storeList(mem, ptr, v, elemType, resolve, realloc)
	case bintype.FixedLengthListDesc:
		return storeFixedLengthList(mem, ptr, v, desc, resolve, realloc)
	case bintype.MapDesc:
		return storeList(mem, ptr, v, desc.Pair(), resolve, realloc)

	case bintype.RecordDesc:
		return storeRecord(mem, ptr, v, desc, resolve, realloc)

	case bintype.VariantDesc:
		return storeVariant(mem, ptr, v, desc, resolve, realloc)

	case bintype.TupleDesc:
		return storeTuple(mem, ptr, v, desc, resolve, realloc)

	case bintype.FlagsDesc:
		return storeFlags(mem, ptr, v, desc)

	case bintype.EnumDesc:
		return storeEnum(mem, ptr, v, desc)

	case bintype.OptionDesc:
		elemType, err := resolveType(&desc.Element, resolve)
		if err != nil {
			return err
		}
		return storeOption(mem, ptr, v, elemType, resolve, realloc)

	case bintype.ResultDesc:
		return storeResult(mem, ptr, v, desc, resolve, realloc)

	case bintype.OwnDesc, bintype.BorrowDesc, bintype.StreamDesc, bintype.FutureDesc:
		// stream/future values are opaque i32 handles, same store as
		// own/borrow.
		if h, ok := v.(uint32); ok {
			return storeInt(mem, ptr, h, 4)
		}
		return fmt.Errorf("store: handle expected uint32, got %T", v)

	default:
		return fmt.Errorf("store: unsupported type %T", t)
	}
}

// intByteSize returns the byte size for a fixed-width integer primitive name.
func intByteSize(prim string) uint32 {
	switch prim {
	case "u8", "s8":
		return 1
	case "u16", "s16":
		return 2
	default: // u32, s32
		return 4
	}
}

func storePrimitive(mem []byte, ptr uint32, prim string, v Value, realloc Realloc) error {
	switch prim {
	case "bool":
		b, ok := v.(bool)
		if !ok {
			return fmt.Errorf("store bool: expected bool, got %T", v)
		}
		var val uint32
		if b {
			val = 1
		}
		return storeInt(mem, ptr, val, 1)

	case "u8", "u16", "u32":
		if u, ok := v.(uint32); ok {
			return storeInt(mem, ptr, u, intByteSize(prim))
		}
		return fmt.Errorf("store %s: expected uint32, got %T", prim, v)

	case "s8", "s16", "s32":
		if i, ok := v.(int32); ok {
			return storeInt(mem, ptr, uint32(i), intByteSize(prim))
		}
		return fmt.Errorf("store %s: expected int32, got %T", prim, v)

	case "u64":
		if u, ok := v.(uint64); ok {
			return storeInt(mem, ptr, u, 8)
		}
		return fmt.Errorf("store u64: expected uint64, got %T", v)

	case "s64":
		if i, ok := v.(int64); ok {
			return storeInt(mem, ptr, uint64(i), 8)
		}
		return fmt.Errorf("store s64: expected int64, got %T", v)

	case "f32":
		if f, ok := v.(float32); ok {
			bits := math.Float32bits(f)
			return storeInt(mem, ptr, uint32(bits), 4)
		}
		return fmt.Errorf("store f32: expected float32, got %T", v)

	case "f64":
		if f, ok := v.(float64); ok {
			bits := math.Float64bits(f)
			return storeInt(mem, ptr, bits, 8)
		}
		return fmt.Errorf("store f64: expected float64, got %T", v)

	case "char":
		if r, ok := v.(rune); ok {
			if r < 0 || r >= 0x110000 {
				return fmt.Errorf("store char: value %d out of range", r)
			}
			if r >= 0xD800 && r <= 0xDFFF {
				return fmt.Errorf("store char: surrogate half %d not allowed", r)
			}
			return storeInt(mem, ptr, uint32(r), 4)
		}
		return fmt.Errorf("store char: expected rune, got %T", v)

	case "string":
		if s, ok := v.(string); ok {
			return storeString(mem, ptr, s, realloc)
		}
		return fmt.Errorf("store string: expected string, got %T", v)

	case "error-context":
		// Opaque i32 handle -- same store as own/borrow.
		if h, ok := v.(uint32); ok {
			return storeInt(mem, ptr, h, 4)
		}
		return fmt.Errorf("store error-context: expected uint32 handle, got %T", v)

	default:
		return fmt.Errorf("store: unknown primitive %s", prim)
	}
}

// storeInt writes an integer to memory in little-endian format.
func storeInt(mem []byte, ptr uint32, v any, nbytes uint32) error {
	start, end, err := checkedRange(len(mem), ptr, nbytes)
	if err != nil {
		return fmt.Errorf("storeInt: buffer overflow at ptr=%d nbytes=%d mem_len=%d", ptr, nbytes, len(mem))
	}

	var u64Val uint64
	switch val := v.(type) {
	case uint32:
		u64Val = uint64(val)
	case int32:
		u64Val = uint64(uint32(val))
	case uint64:
		u64Val = val
	case int64:
		u64Val = uint64(val)
	default:
		return fmt.Errorf("storeInt: unsupported type %T", v)
	}

	bytes := mem[start:end]
	switch nbytes {
	case 1:
		bytes[0] = byte(u64Val & 0xFF)
	case 2:
		binary.LittleEndian.PutUint16(bytes, uint16(u64Val&0xFFFF))
	case 4:
		binary.LittleEndian.PutUint32(bytes, uint32(u64Val&0xFFFFFFFF))
	case 8:
		binary.LittleEndian.PutUint64(bytes, u64Val)
	default:
		return fmt.Errorf("storeInt: invalid nbytes %d", nbytes)
	}
	return nil
}

// storeString writes a string to memory, using realloc for the string data.
func storeString(mem []byte, ptr uint32, s string, realloc Realloc) error {
	ptrSize := uint32(4) // assuming 32-bit pointers

	newPtr, byteLen, err := allocStoreString(mem, s, realloc)
	if err != nil {
		return fmt.Errorf("storeString: %w", err)
	}
	mem = realloc.currentMemory(mem)

	// Store pointer and length
	if err := storeInt(mem, ptr, newPtr, ptrSize); err != nil {
		return fmt.Errorf("storeString: store ptr failed: %w", err)
	}
	lenPtr, err := checkedAdd(ptr, ptrSize)
	if err != nil {
		return fmt.Errorf("storeString: %w", err)
	}
	if err := storeInt(mem, lenPtr, byteLen, ptrSize); err != nil {
		return fmt.Errorf("storeString: store len failed: %w", err)
	}

	return nil
}

func storeList(mem []byte, ptr uint32, v Value, elemType bintype.TypeDesc, resolve Resolver, realloc Realloc) error {
	ptrSize := uint32(4) // assuming 32-bit pointers

	newPtr, length, err := allocStoreAnyList(mem, v, elemType, resolve, realloc)
	if err != nil {
		return fmt.Errorf("storeList: %w", err)
	}
	mem = realloc.currentMemory(mem)

	// Store list pointer and length
	if err := storeInt(mem, ptr, newPtr, ptrSize); err != nil {
		return err
	}
	lenPtr, err := checkedAdd(ptr, ptrSize)
	if err != nil {
		return fmt.Errorf("storeList: %w", err)
	}
	return storeInt(mem, lenPtr, length, ptrSize)
}

// allocStoreAnyList stores a list value that is EITHER the general
// []Value shape or, for list<u8> only, a raw []byte -- see byteListValue.
func allocStoreAnyList(mem []byte, v Value, elemType bintype.TypeDesc, resolve Resolver, realloc Realloc) (uint32, uint32, error) {
	if b, ok := byteListValue(v, elemType); ok {
		return allocStoreBytes(mem, b, realloc)
	}
	list, ok := v.([]Value)
	if !ok {
		return 0, 0, fmt.Errorf("expected []Value (or []byte for list<u8>), got %T", v)
	}
	return allocStoreList(mem, list, elemType, resolve, realloc)
}

// byteListValue reports whether v is a raw []byte being stored as a
// `list<u8>`. Value's general shape for a list is []Value (one interface per
// element), which for a byte list costs a machine word per BYTE -- ~16x the
// data on 64-bit. Since a host func producing bytes (a file read, an HTTP
// body, a header value) already holds a []byte, letting it hand that over
// directly turns the whole lowering into one copy. []Value stays valid
// everywhere; this is a fast path, not a replacement.
func byteListValue(v Value, elemType bintype.TypeDesc) ([]byte, bool) {
	b, ok := v.([]byte)
	if !ok {
		return nil, false
	}
	p, isPrim := elemType.(bintype.PrimitiveDesc)
	return b, isPrim && p.Prim == "u8"
}

// allocStoreBytes is allocStoreList's list<u8> fast path: one realloc and one
// copy, with no per-element dispatch. u8's size and alignment are both 1, so
// the layout is identical to what the generic path would have produced.
func allocStoreBytes(mem []byte, b []byte, realloc Realloc) (uint32, uint32, error) {
	if uint64(len(b)) > math.MaxUint32 {
		return 0, 0, fmt.Errorf("list byte length %d exceeds memory32", len(b))
	}
	byteLen := uint32(len(b))
	newPtr, mem, err := realloc.growMemory(mem, 0, 0, 1, byteLen)
	if err != nil {
		return 0, 0, fmt.Errorf("realloc failed: %w", err)
	}
	start, end, rangeErr := checkedRange(len(mem), newPtr, byteLen)
	if rangeErr != nil {
		return 0, 0, fmt.Errorf("allocated memory out of bounds: ptr=%d size=%d", newPtr, byteLen)
	}
	copy(mem[start:end], b)
	return newPtr, byteLen, nil
}

// allocStoreList allocates room for len(list) elements of elemType via
// realloc, stores each element into the allocated region, and returns
// (dataPtr, length). This mirrors the canonical ABI's
// store_list_into_range() (definitions.py). It is shared by storeList (the
// Store/Load path, which additionally writes the (ptr,len) pair into memory
// at a record/list slot) and lowerFlatList (the flat ABI path, which returns
// (ptr,len) directly as core values) so there is exactly one implementation
// of "allocate + store list elements".
func allocStoreList(mem []byte, list []Value, elemType bintype.TypeDesc, resolve Resolver, realloc Realloc) (uint32, uint32, error) {
	if realloc.Memory != nil && realloc.view == nil {
		realloc.view = &mem
	}
	// Allocate memory for list elements
	elemSize, err := Size(elemType, resolve)
	if err != nil {
		return 0, 0, err
	}

	elemAlign, err := Alignment(elemType, resolve)
	if err != nil {
		return 0, 0, err
	}

	if uint64(len(list)) > math.MaxUint32 {
		return 0, 0, fmt.Errorf("list element count %d exceeds memory32", len(list))
	}
	byteLen, err := checkedByteLength(uint32(len(list)), elemSize)
	if err != nil {
		return 0, 0, err
	}
	newPtr, mem, err := realloc.growMemory(mem, 0, 0, elemAlign, byteLen)
	if err != nil {
		return 0, 0, fmt.Errorf("realloc failed: %w", err)
	}
	if elemAlign != 0 && newPtr%elemAlign != 0 {
		return 0, 0, fmt.Errorf("realloc return: %s pointer %d not aligned to %d", elemType.Kind(), newPtr, elemAlign)
	}

	if _, _, err := checkedRange(len(mem), newPtr, byteLen); err != nil {
		return 0, 0, fmt.Errorf("allocated memory out of bounds: ptr=%d size=%d", newPtr, byteLen)
	}

	// Store each element
	elemPtr := newPtr
	for i, elem := range list {
		if err := storeValue(mem, elemPtr, elemType, elem, resolve, realloc); err != nil {
			return 0, 0, fmt.Errorf("[%d]: %w", i, err)
		}
		if i+1 < len(list) {
			elemPtr, err = checkedAdd(elemPtr, elemSize)
			if err != nil {
				return 0, 0, fmt.Errorf("[%d]: %w", i, err)
			}
		}
	}

	return newPtr, uint32(len(list)), nil
}

func storeFixedLengthList(mem []byte, ptr uint32, v Value, desc bintype.FixedLengthListDesc, resolve Resolver, realloc Realloc) error {
	list, ok := v.([]Value)
	if !ok {
		return fmt.Errorf("storeFixedLengthList: expected []Value, got %T", v)
	}
	if uint64(len(list)) != uint64(desc.Length) {
		return fmt.Errorf("storeFixedLengthList: expected %d elements, got %d", desc.Length, len(list))
	}
	elemType, err := resolveType(&desc.Element, resolve)
	if err != nil {
		return err
	}
	elemSize, err := Size(elemType, resolve)
	if err != nil {
		return err
	}
	elemPtr := ptr
	for i := range list {
		if err := storeValue(mem, elemPtr, elemType, list[i], resolve, realloc); err != nil {
			return fmt.Errorf("storeFixedLengthList[%d]: %w", i, err)
		}
		if i+1 < len(list) {
			elemPtr, err = checkedAdd(elemPtr, elemSize)
			if err != nil {
				return fmt.Errorf("storeFixedLengthList[%d]: %w", i, err)
			}
		}
	}
	return nil
}

func storeRecord(mem []byte, ptr uint32, v Value, desc bintype.RecordDesc, resolve Resolver, realloc Realloc) error {
	fields, ok := v.([]Value)
	if !ok {
		return fmt.Errorf("storeRecord: expected []Value, got %T", v)
	}

	if len(fields) != len(desc.Fields) {
		return fmt.Errorf("storeRecord: expected %d fields, got %d", len(desc.Fields), len(fields))
	}

	offset := ptr
	for i, field := range desc.Fields {
		fieldType, err := resolveType(&field.Type, resolve)
		if err != nil {
			return fmt.Errorf("storeRecord: field %s: %w", field.Name, err)
		}

		fieldAlign, err := Alignment(fieldType, resolve)
		if err != nil {
			return err
		}
		offset, err = checkedAlign(offset, fieldAlign)
		if err != nil {
			return fmt.Errorf("storeRecord: field %s: %w", field.Name, err)
		}

		if err := storeValue(mem, offset, fieldType, fields[i], resolve, realloc); err != nil {
			return fmt.Errorf("storeRecord: field %s: %w", field.Name, err)
		}

		fieldSize, err := Size(fieldType, resolve)
		if err != nil {
			return err
		}
		offset, err = checkedAdd(offset, fieldSize)
		if err != nil {
			return fmt.Errorf("storeRecord: field %s: %w", field.Name, err)
		}
	}

	return nil
}

func storeVariant(mem []byte, ptr uint32, v Value, desc bintype.VariantDesc, resolve Resolver, realloc Realloc) error {
	vv, ok := v.(VariantValue)
	if !ok {
		return fmt.Errorf("storeVariant: expected VariantValue, got %T", v)
	}

	if int(vv.Disc) >= len(desc.Cases) {
		return fmt.Errorf("storeVariant: case index %d out of range [0,%d)", vv.Disc, len(desc.Cases))
	}

	// Store discriminant
	discType := DiscriminantType(len(desc.Cases))
	discSize, err := sizePrimitive(discType)
	if err != nil {
		return err
	}

	if err := storeInt(mem, ptr, vv.Disc, discSize); err != nil {
		return err
	}

	// Compute offset to payload
	offset, err := checkedAdd(ptr, discSize)
	if err != nil {
		return fmt.Errorf("storeVariant: %w", err)
	}
	maxCaseAlign, err := MaxCaseAlignment(desc.Cases, resolve)
	if err != nil {
		return err
	}
	offset, err = checkedAlign(offset, maxCaseAlign)
	if err != nil {
		return fmt.Errorf("storeVariant: %w", err)
	}

	// Store payload if present
	c := desc.Cases[vv.Disc]
	if c.Type != nil {
		caseType, err := resolveType(c.Type, resolve)
		if err != nil {
			return err
		}
		if err := storeValue(mem, offset, caseType, vv.Payload, resolve, realloc); err != nil {
			return fmt.Errorf("storeVariant case %d: %w", vv.Disc, err)
		}
	}

	return nil
}

func storeTuple(mem []byte, ptr uint32, v Value, desc bintype.TupleDesc, resolve Resolver, realloc Realloc) error {
	elements, ok := v.([]Value)
	if !ok {
		return fmt.Errorf("storeTuple: expected []Value, got %T", v)
	}

	if len(elements) != len(desc.Elements) {
		return fmt.Errorf("storeTuple: expected %d elements, got %d", len(desc.Elements), len(elements))
	}

	offset := ptr
	for i, elemRef := range desc.Elements {
		elemType, err := resolveType(&elemRef, resolve)
		if err != nil {
			return fmt.Errorf("storeTuple: element %d: %w", i, err)
		}

		elemAlign, err := Alignment(elemType, resolve)
		if err != nil {
			return err
		}
		offset, err = checkedAlign(offset, elemAlign)
		if err != nil {
			return fmt.Errorf("storeTuple: element %d: %w", i, err)
		}

		if err := storeValue(mem, offset, elemType, elements[i], resolve, realloc); err != nil {
			return fmt.Errorf("storeTuple: element %d: %w", i, err)
		}

		elemSize, err := Size(elemType, resolve)
		if err != nil {
			return err
		}
		offset, err = checkedAdd(offset, elemSize)
		if err != nil {
			return fmt.Errorf("storeTuple: element %d: %w", i, err)
		}
	}

	return nil
}

func storeFlags(mem []byte, ptr uint32, v Value, desc bintype.FlagsDesc) error {
	bits, ok := v.(uint32)
	if !ok {
		return fmt.Errorf("storeFlags: expected uint32, got %T", v)
	}

	flagsSize, err := sizeFlagsNumLabels(len(desc.Names))
	if err != nil {
		return err
	}

	return storeInt(mem, ptr, bits, flagsSize)
}

func storeEnum(mem []byte, ptr uint32, v Value, desc bintype.EnumDesc) error {
	caseIdx, ok := v.(uint32)
	if !ok {
		return fmt.Errorf("storeEnum: expected uint32, got %T", v)
	}

	if int(caseIdx) >= len(desc.Cases) {
		return fmt.Errorf("storeEnum: case index %d out of range [0,%d)", caseIdx, len(desc.Cases))
	}

	enumSize, err := sizeEnumNumCases(len(desc.Cases))
	if err != nil {
		return err
	}

	return storeInt(mem, ptr, caseIdx, enumSize)
}

func storeOption(mem []byte, ptr uint32, v Value, elemType bintype.TypeDesc, resolve Resolver, realloc Realloc) error {
	// Option is a variant with discriminant (0=none, 1=some)
	var discIdx uint32
	var payload Value

	if v == nil {
		// None
		discIdx = 0
	} else {
		// Some
		discIdx = 1
		payload = v
	}

	// Store discriminant (u8)
	if err := storeInt(mem, ptr, discIdx, 1); err != nil {
		return err
	}

	// Compute offset to payload
	offset, err := checkedAdd(ptr, 1)
	if err != nil {
		return fmt.Errorf("storeOption: %w", err)
	}
	elemAlign, err := Alignment(elemType, resolve)
	if err != nil {
		return err
	}
	offset, err = checkedAlign(offset, elemAlign)
	if err != nil {
		return fmt.Errorf("storeOption: %w", err)
	}

	// Store payload if some
	if discIdx == 1 {
		if err := storeValue(mem, offset, elemType, payload, resolve, realloc); err != nil {
			return fmt.Errorf("storeOption some: %w", err)
		}
	}

	return nil
}

func storeResult(mem []byte, ptr uint32, v Value, desc bintype.ResultDesc, resolve Resolver, realloc Realloc) error {
	rv, ok := v.(ResultValue)
	if !ok {
		return fmt.Errorf("storeResult: expected ResultValue, got %T", v)
	}

	var discIdx uint32
	if rv.IsErr {
		discIdx = 1
	} else {
		discIdx = 0
	}

	// Store discriminant (u8)
	if err := storeInt(mem, ptr, discIdx, 1); err != nil {
		return err
	}

	// Compute offset to payload
	offset, err := checkedAdd(ptr, 1)
	if err != nil {
		return fmt.Errorf("storeResult: %w", err)
	}
	maxAlign := uint32(1)
	if desc.Ok != nil {
		okType, err := resolveType(desc.Ok, resolve)
		if err != nil {
			return err
		}
		okAlign, err := Alignment(okType, resolve)
		if err != nil {
			return err
		}
		if okAlign > maxAlign {
			maxAlign = okAlign
		}
	}
	if desc.Err != nil {
		errType, err := resolveType(desc.Err, resolve)
		if err != nil {
			return err
		}
		errAlign, err := Alignment(errType, resolve)
		if err != nil {
			return err
		}
		if errAlign > maxAlign {
			maxAlign = errAlign
		}
	}
	offset, err = checkedAlign(offset, maxAlign)
	if err != nil {
		return fmt.Errorf("storeResult: %w", err)
	}

	// Store payload
	if rv.IsErr {
		if desc.Err != nil {
			errType, err := resolveType(desc.Err, resolve)
			if err != nil {
				return err
			}
			if err := storeValue(mem, offset, errType, rv.Payload, resolve, realloc); err != nil {
				return fmt.Errorf("storeResult err: %w", err)
			}
		}
	} else {
		if desc.Ok != nil {
			okType, err := resolveType(desc.Ok, resolve)
			if err != nil {
				return err
			}
			if err := storeValue(mem, offset, okType, rv.Payload, resolve, realloc); err != nil {
				return fmt.Errorf("storeResult ok: %w", err)
			}
		}
	}

	return nil
}
