package abi

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// StringEncoding selects the Canonical ABI string representation in memory.
type StringEncoding uint8

const (
	UTF8 StringEncoding = iota
	UTF16
	Latin1UTF16
)

const maxStringBytes = 1<<28 - 1
const utf16Tag = 1 << 31

func (encoding StringEncoding) loadStringFromRange(mem []byte, ptr, length uint32) (string, error) {
	byteLength, alignment := uint64(length), uint32(1)
	wide := encoding == UTF16 || encoding == Latin1UTF16 && length&utf16Tag != 0
	if encoding != UTF8 {
		alignment = 2
	}
	if wide {
		if encoding == Latin1UTF16 {
			length &^= utf16Tag
		}
		byteLength = uint64(length) * 2
	}
	if ptr%alignment != 0 {
		return "", fmt.Errorf("loadStringFromRange: pointer %d not aligned to %d", ptr, alignment)
	}
	if byteLength > maxStringBytes || uint64(ptr)+byteLength > uint64(len(mem)) {
		return "", fmt.Errorf("loadStringFromRange: string buffer overflow at ptr=%d len=%d mem_len=%d", ptr, byteLength, len(mem))
	}
	data := mem[ptr : uint64(ptr)+byteLength]
	if encoding == UTF8 {
		if !utf8.Valid(data) {
			return "", fmt.Errorf("loadStringFromRange: invalid utf-8 in string at ptr=%d len=%d", ptr, byteLength)
		}
		return string(data), nil
	}
	var out strings.Builder
	out.Grow(len(data))
	if !wide {
		for _, value := range data {
			out.WriteRune(rune(value))
		}
		return out.String(), nil
	}
	for offset := 0; offset < len(data); offset += 2 {
		r := rune(binary.LittleEndian.Uint16(data[offset:]))
		if utf16.IsSurrogate(r) {
			if offset+2 == len(data) {
				return "", fmt.Errorf("loadStringFromRange: incomplete utf-16 surrogate pair")
			}
			offset += 2
			r = utf16.DecodeRune(r, rune(binary.LittleEndian.Uint16(data[offset:])))
			if r == utf8.RuneError {
				return "", fmt.Errorf("loadStringFromRange: invalid utf-16 surrogate pair")
			}
		}
		out.WriteRune(r)
	}
	return out.String(), nil
}

func allocStoreString(mem []byte, s string, realloc Realloc) (uint32, uint32, error) {
	if !utf8.ValidString(s) {
		return 0, 0, fmt.Errorf("invalid UTF-8 Go string")
	}
	encoding := realloc.Encoding
	units, alignment := uint64(len(s)), uint32(1)
	wide := encoding == UTF16
	if encoding != UTF8 {
		units, alignment = 0, 2
		for _, r := range s {
			units++
			if r > 0xff {
				wide = true
			}
			if r > 0xffff {
				units++
			}
		}
	}
	byteLength := units
	if wide {
		byteLength *= 2
	}
	if byteLength > maxStringBytes {
		return 0, 0, fmt.Errorf("canonical ABI string byte length overflow: %d", byteLength)
	}
	size := uint32(byteLength)
	initialSize := size
	if encoding == Latin1UTF16 && wide {
		initialSize = uint32(units)
	}
	ptr, dst, err := reallocString(mem, realloc, 0, 0, alignment, initialSize)
	if err != nil {
		return 0, 0, err
	}
	if initialSize != size {
		ptr, dst, err = reallocString(mem, realloc, ptr, initialSize, alignment, size)
		if err != nil {
			return 0, 0, err
		}
	}
	switch {
	case encoding == UTF8:
		copy(dst, s)
	case wide:
		i := 0
		for _, r := range s {
			if r > 0xffff {
				hi, lo := utf16.EncodeRune(r)
				binary.LittleEndian.PutUint16(dst[i:], uint16(hi))
				i += 2
				r = lo
			}
			binary.LittleEndian.PutUint16(dst[i:], uint16(r))
			i += 2
		}
		if encoding == Latin1UTF16 {
			units |= utf16Tag
		}
	default:
		i := 0
		for _, r := range s {
			dst[i] = byte(r)
			i++
		}
	}
	return ptr, uint32(units), nil
}

func reallocString(mem []byte, realloc Realloc, oldPtr, oldSize, alignment, size uint32) (uint32, []byte, error) {
	ptr, mem, err := realloc.growMemory(mem, oldPtr, oldSize, alignment, size)
	if err != nil {
		return 0, nil, fmt.Errorf("realloc failed: %w", err)
	}
	if ptr%alignment != 0 {
		return 0, nil, fmt.Errorf("allocated string pointer %d not aligned to %d", ptr, alignment)
	}
	start, end, err := checkedRange(len(mem), ptr, size)
	if err != nil {
		return 0, nil, fmt.Errorf("allocated memory out of bounds: ptr=%d size=%d", ptr, size)
	}
	return ptr, mem[start:end], nil
}
