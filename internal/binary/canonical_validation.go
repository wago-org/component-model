package binary

import (
	"fmt"

	corewasm "github.com/wago-org/wago/src/core/compiler/wasm"
)

func validateCanonicalOptions(canon Canon) error {
	if canon.Kind != CanonKindLift && canon.Kind != CanonKindLower {
		return nil
	}

	var encoding byte = 0xff
	var memory, realloc, postReturn bool
	for _, option := range canon.Opts {
		switch option.Kind {
		case 0x00, 0x01, 0x02:
			if encoding != 0xff {
				return fmt.Errorf("canonical string encoding options %#x and %#x conflict", encoding, option.Kind)
			}
			encoding = option.Kind
		case 0x03:
			if memory {
				return fmt.Errorf("canonical option `memory` is specified more than once")
			}
			memory = true
		case 0x04:
			if realloc {
				return fmt.Errorf("canonical option `realloc` is specified more than once")
			}
			realloc = true
		case 0x05:
			if postReturn {
				return fmt.Errorf("canonical option `post-return` is specified more than once")
			}
			postReturn = true
		}
	}
	if realloc && !memory {
		return fmt.Errorf("canonical option `realloc` requires `memory` to also be specified")
	}
	if canon.Kind == CanonKindLower && postReturn {
		return fmt.Errorf("canonical option `post-return` cannot be specified for lowerings")
	}
	return nil
}

func validateCanonicalABI(c *Component, canon Canon) error {
	if canon.Kind != CanonKindLift && canon.Kind != CanonKindLower {
		return nil
	}
	var fd FuncDesc
	if canon.Kind == CanonKindLift {
		desc, err := c.ResolveType(canon.TypeIdx)
		if err != nil {
			return nil
		}
		var ok bool
		fd, ok = desc.(FuncDesc)
		if !ok {
			return nil
		}
	} else {
		typeIndex, known := c.localFuncType(canon.FuncIdx)
		if !known {
			return nil
		}
		desc, err := c.ResolveType(typeIndex)
		if err != nil {
			return nil
		}
		var ok bool
		fd, ok = desc.(FuncDesc)
		if !ok {
			return nil
		}
	}

	if canonicalUsesAsync(canon) {
		// An async lift returns task results separately from its core entry
		// point. Check its own signature after the full index spaces exist.
		if canon.Kind == CanonKindLift && c.Bytes != nil {
			return validateCanonicalCoreSignatures(c, canon, fd)
		}
		return nil
	}

	paramWidth, paramMemory, err := canonicalParamFacts(c, fd)
	if err != nil {
		return nil
	}
	resultWidth, resultMemory, err := canonicalResultFacts(c, fd)
	if err != nil {
		return nil
	}
	hasMemory, hasRealloc := false, false
	for _, option := range canon.Opts {
		switch option.Kind {
		case 0x03:
			hasMemory = true
			if uint64(option.Idx) >= uint64(coreMemoryCount(c)) {
				return fmt.Errorf("canonical memory index %d out of bounds", option.Idx)
			}
		case 0x04:
			hasRealloc = true
		}
	}
	if (paramMemory || resultMemory || paramWidth > 16 || resultWidth > 1) && !hasMemory {
		return fmt.Errorf("canonical option `memory` is required")
	}
	reallocRequired := canon.Kind == CanonKindLift && (paramMemory || paramWidth > 16) ||
		canon.Kind == CanonKindLower && resultMemory
	if reallocRequired && !hasRealloc {
		return fmt.Errorf("canonical option `realloc` is required")
	}
	if c.Bytes == nil {
		return nil
	}
	return validateCanonicalCoreSignatures(c, canon, fd)
}

func validateCanonicalCoreSignatures(c *Component, canon Canon, function FuncDesc) error {
	params, results, err := canonicalCoreSignature(c, function, canon)
	if err != nil {
		return nil
	}
	if canon.Kind == CanonKindLift {
		if uint64(canon.CoreFuncIdx) >= uint64(len(c.CoreFuncSpace)) {
			return fmt.Errorf("canonical core function index %d out of bounds", canon.CoreFuncIdx)
		}
		actual, known, err := coreFunctionSignature(c, canon.CoreFuncIdx, 0)
		if err != nil {
			return err
		}
		if known && !sameCoreSignature(actual, params, results) {
			return fmt.Errorf("canon lift core function %d has signature %v -> %v, want %v -> %v", canon.CoreFuncIdx, actual.Params, actual.Results, params, results)
		}
	}
	async := canonicalUsesAsync(canon)
	for _, option := range canon.Opts {
		if async {
			if option.Kind != 0x07 {
				continue
			}
		} else if option.Kind != 0x04 && option.Kind != 0x05 {
			continue
		}
		if uint64(option.Idx) >= uint64(len(c.CoreFuncSpace)) {
			return fmt.Errorf("canonical core function option index %d out of bounds", option.Idx)
		}
		actual, known, err := coreFunctionSignature(c, option.Idx, 0)
		if err != nil {
			return err
		}
		if !known {
			continue
		}
		switch option.Kind {
		case 0x04:
			wantParams := []corewasm.ValType{corewasm.I32, corewasm.I32, corewasm.I32, corewasm.I32}
			wantResults := []corewasm.ValType{corewasm.I32}
			if !sameCoreSignature(actual, wantParams, wantResults) {
				return fmt.Errorf("canonical option `realloc` core function %d has signature %v -> %v, want %v -> %v", option.Idx, actual.Params, actual.Results, wantParams, wantResults)
			}
		case 0x05:
			if !sameCoreSignature(actual, results, nil) {
				return fmt.Errorf("canonical option `post-return` core function %d has signature %v -> %v, want %v -> []", option.Idx, actual.Params, actual.Results, results)
			}
		case 0x07:
			wantParams := []corewasm.ValType{corewasm.I32, corewasm.I32, corewasm.I32}
			wantResults := []corewasm.ValType{corewasm.I32}
			if !sameCoreSignature(actual, wantParams, wantResults) {
				return fmt.Errorf("canonical option `callback` core function %d has signature %v -> %v, want %v -> %v", option.Idx, actual.Params, actual.Results, wantParams, wantResults)
			}
		}
	}
	return nil
}

func canonicalUsesAsync(canon Canon) bool {
	for _, option := range canon.Opts {
		if option.Kind == 0x06 {
			return true
		}
	}
	return false
}

func canonicalCoreSignature(c *Component, function FuncDesc, canon Canon) ([]corewasm.ValType, []corewasm.ValType, error) {
	var params, results []corewasm.ValType
	for _, param := range function.Params {
		flat, err := canonicalFlatRef(c, param.Type, 0)
		if err != nil {
			return nil, nil, err
		}
		params = appendCanonicalFlat(params, flat)
	}
	if function.Results.Unnamed != nil {
		flat, err := canonicalFlatRef(c, *function.Results.Unnamed, 0)
		if err != nil {
			return nil, nil, err
		}
		results = appendCanonicalFlat(results, flat)
	} else {
		for _, result := range function.Results.Named {
			flat, err := canonicalFlatRef(c, result.Type, 0)
			if err != nil {
				return nil, nil, err
			}
			results = appendCanonicalFlat(results, flat)
		}
	}
	lift := canon.Kind == CanonKindLift
	async := canonicalUsesAsync(canon)
	paramLimit := 16
	if async && !lift {
		paramLimit = 4
	}
	if len(params) > paramLimit {
		params = []corewasm.ValType{corewasm.I32}
	}
	if async {
		if !lift {
			if len(results) != 0 {
				params = append(params, corewasm.I32)
			}
			return params, []corewasm.ValType{corewasm.I32}, nil
		}
		for _, option := range canon.Opts {
			if option.Kind == 0x07 {
				return params, []corewasm.ValType{corewasm.I32}, nil
			}
		}
		return params, nil, nil
	}
	if len(results) > 1 {
		if lift {
			results = []corewasm.ValType{corewasm.I32}
		} else {
			params = append(params, corewasm.I32)
			results = nil
		}
	}
	return params, results, nil
}

func canonicalFlatRef(c *Component, ref TypeRef, depth int) ([]corewasm.ValType, error) {
	if depth > maxTypeAliasDepth {
		return nil, fmt.Errorf("canonical ABI type nesting exceeds %d", maxTypeAliasDepth)
	}
	if ref.Primitive != "" {
		return canonicalFlatPrimitive(ref.Primitive)
	}
	var desc TypeDesc
	if ref.Definition != nil {
		desc = *ref.Definition
	} else if ref.TypeIndex != nil {
		var err error
		desc, err = c.ResolveType(*ref.TypeIndex)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, fmt.Errorf("empty canonical ABI type reference")
	}
	return canonicalFlatType(c, desc, depth+1)
}

func canonicalFlatPrimitive(primitive string) ([]corewasm.ValType, error) {
	switch primitive {
	case "bool", "u8", "u16", "u32", "s8", "s16", "s32", "char", "error-context":
		return []corewasm.ValType{corewasm.I32}, nil
	case "u64", "s64":
		return []corewasm.ValType{corewasm.I64}, nil
	case "f32":
		return []corewasm.ValType{corewasm.F32}, nil
	case "f64":
		return []corewasm.ValType{corewasm.F64}, nil
	case "string":
		return []corewasm.ValType{corewasm.I32, corewasm.I32}, nil
	default:
		return nil, fmt.Errorf("unknown canonical ABI primitive %q", primitive)
	}
}

func canonicalFlatType(c *Component, desc TypeDesc, depth int) ([]corewasm.ValType, error) {
	flatRef := func(ref TypeRef) ([]corewasm.ValType, error) { return canonicalFlatRef(c, ref, depth) }
	switch typ := desc.(type) {
	case PrimitiveDesc:
		return canonicalFlatPrimitive(typ.Prim)
	case ListDesc, MapDesc:
		return []corewasm.ValType{corewasm.I32, corewasm.I32}, nil
	case FixedLengthListDesc:
		element, err := flatRef(typ.Element)
		if err != nil {
			return nil, err
		}
		var flat []corewasm.ValType
		for range typ.Length {
			flat = appendCanonicalFlat(flat, element)
			if len(flat) > 16 {
				break
			}
		}
		return flat, nil
	case RecordDesc:
		var flat []corewasm.ValType
		for _, field := range typ.Fields {
			part, err := flatRef(field.Type)
			if err != nil {
				return nil, err
			}
			flat = appendCanonicalFlat(flat, part)
		}
		return flat, nil
	case TupleDesc:
		var flat []corewasm.ValType
		for _, element := range typ.Elements {
			part, err := flatRef(element)
			if err != nil {
				return nil, err
			}
			flat = appendCanonicalFlat(flat, part)
		}
		return flat, nil
	case VariantDesc:
		cases := make([][]corewasm.ValType, 0, len(typ.Cases))
		for _, item := range typ.Cases {
			if item.Type == nil {
				continue
			}
			part, err := flatRef(*item.Type)
			if err != nil {
				return nil, err
			}
			cases = append(cases, part)
		}
		return append([]corewasm.ValType{corewasm.I32}, joinCanonicalCases(cases)...), nil
	case OptionDesc:
		element, err := flatRef(typ.Element)
		return append([]corewasm.ValType{corewasm.I32}, element...), err
	case ResultDesc:
		var cases [][]corewasm.ValType
		for _, ref := range []*TypeRef{typ.Ok, typ.Err} {
			if ref == nil {
				cases = append(cases, nil)
				continue
			}
			part, err := flatRef(*ref)
			if err != nil {
				return nil, err
			}
			cases = append(cases, part)
		}
		return append([]corewasm.ValType{corewasm.I32}, joinCanonicalCases(cases)...), nil
	case FlagsDesc:
		flat := make([]corewasm.ValType, (len(typ.Names)+31)/32)
		for i := range flat {
			flat[i] = corewasm.I32
		}
		return flat, nil
	case EnumDesc, OwnDesc, BorrowDesc, StreamDesc, FutureDesc:
		return []corewasm.ValType{corewasm.I32}, nil
	default:
		return nil, fmt.Errorf("type %T has no canonical ABI shape", desc)
	}
}

func appendCanonicalFlat(dst, src []corewasm.ValType) []corewasm.ValType {
	const retained = 17
	if len(dst) >= retained {
		return dst[:retained]
	}
	remaining := retained - len(dst)
	if len(src) > remaining {
		src = src[:remaining]
	}
	return append(dst, src...)
}

func joinCanonicalCases(cases [][]corewasm.ValType) []corewasm.ValType {
	maxWidth := 0
	for _, item := range cases {
		if len(item) > maxWidth {
			maxWidth = len(item)
		}
	}
	if maxWidth > 17 {
		maxWidth = 17
	}
	joined := make([]corewasm.ValType, maxWidth)
	for index := range joined {
		var first corewasm.ValType
		allSame, allI32OrF32, seen := true, true, false
		for _, item := range cases {
			if index >= len(item) {
				continue
			}
			value := item[index]
			if !seen {
				first = value
				seen = true
			} else if value != first {
				allSame = false
			}
			if value != corewasm.I32 && value != corewasm.F32 {
				allI32OrF32 = false
			}
		}
		switch {
		case allSame:
			joined[index] = first
		case allI32OrF32:
			joined[index] = corewasm.I32
		default:
			joined[index] = corewasm.I64
		}
	}
	return joined
}

func coreMemoryCount(c *Component) int {
	count := 0
	for _, alias := range c.Aliases {
		if alias.Sort == 0x00 && alias.CoreSort == 0x02 {
			count++
		}
	}
	return count
}

func canonicalParamFacts(c *Component, fd FuncDesc) (width int, memory bool, err error) {
	for _, param := range fd.Params {
		w, m, e := canonicalRefFacts(c, param.Type, 0)
		if e != nil {
			return 0, false, e
		}
		width += w
		memory = memory || m
	}
	return width, memory, nil
}

func canonicalResultFacts(c *Component, fd FuncDesc) (width int, memory bool, err error) {
	if fd.Results.Unnamed != nil {
		return canonicalRefFacts(c, *fd.Results.Unnamed, 0)
	}
	for _, result := range fd.Results.Named {
		w, m, e := canonicalRefFacts(c, result.Type, 0)
		if e != nil {
			return 0, false, e
		}
		width += w
		memory = memory || m
	}
	return width, memory, nil
}

func canonicalRefFacts(c *Component, ref TypeRef, depth int) (int, bool, error) {
	if depth > maxTypeAliasDepth {
		return 0, false, fmt.Errorf("canonical ABI type nesting exceeds %d", maxTypeAliasDepth)
	}
	if ref.Primitive != "" {
		if ref.Primitive == "string" {
			return 2, true, nil
		}
		return 1, false, nil
	}
	var desc TypeDesc
	if ref.Definition != nil {
		desc = *ref.Definition
	} else if ref.TypeIndex != nil {
		var err error
		desc, err = c.ResolveType(*ref.TypeIndex)
		if err != nil {
			return 0, false, err
		}
	} else {
		return 0, false, fmt.Errorf("empty canonical ABI type reference")
	}
	return canonicalTypeFacts(c, desc, depth+1)
}

func canonicalTypeFacts(c *Component, desc TypeDesc, depth int) (int, bool, error) {
	refFacts := func(ref TypeRef) (int, bool, error) { return canonicalRefFacts(c, ref, depth) }
	switch typ := desc.(type) {
	case PrimitiveDesc:
		return canonicalRefFacts(c, TypeRef{Primitive: typ.Prim}, depth)
	case ListDesc, MapDesc:
		return 2, true, nil
	case FixedLengthListDesc:
		w, m, err := refFacts(typ.Element)
		return boundedFlatProduct(w, typ.Length), m, err
	case RecordDesc:
		width, memory := 0, false
		for _, field := range typ.Fields {
			w, m, err := refFacts(field.Type)
			if err != nil {
				return 0, false, err
			}
			width += w
			memory = memory || m
		}
		return width, memory, nil
	case TupleDesc:
		width, memory := 0, false
		for _, element := range typ.Elements {
			w, m, err := refFacts(element)
			if err != nil {
				return 0, false, err
			}
			width += w
			memory = memory || m
		}
		return width, memory, nil
	case VariantDesc:
		return canonicalVariantFacts(c, typ.Cases, depth)
	case OptionDesc:
		w, m, err := refFacts(typ.Element)
		return 1 + w, m, err
	case ResultDesc:
		width, memory := 0, false
		for _, ref := range []*TypeRef{typ.Ok, typ.Err} {
			if ref == nil {
				continue
			}
			w, m, err := refFacts(*ref)
			if err != nil {
				return 0, false, err
			}
			if w > width {
				width = w
			}
			memory = memory || m
		}
		return 1 + width, memory, nil
	case FlagsDesc:
		return (len(typ.Names) + 31) / 32, false, nil
	case EnumDesc:
		return 1, false, nil
	case OwnDesc, BorrowDesc, StreamDesc, FutureDesc:
		return 1, false, nil
	default:
		return 0, false, fmt.Errorf("type %T has no canonical ABI shape", desc)
	}
}

func canonicalVariantFacts(c *Component, cases []VariantCase, depth int) (int, bool, error) {
	width, memory := 0, false
	for _, item := range cases {
		if item.Type == nil {
			continue
		}
		w, m, err := canonicalRefFacts(c, *item.Type, depth)
		if err != nil {
			return 0, false, err
		}
		if w > width {
			width = w
		}
		memory = memory || m
	}
	return 1 + width, memory, nil
}

func boundedFlatProduct(width int, count uint32) int {
	product := uint64(width) * uint64(count)
	if product > 17 {
		return 17
	}
	return int(product)
}
