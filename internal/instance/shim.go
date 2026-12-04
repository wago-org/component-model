package instance

import (
	"bytes"
	"context"
	"fmt"

	"github.com/wago-org/component-model/internal/binary"
	api "github.com/wago-org/component-model/internal/engine"
	"github.com/wago-org/component-model/internal/leb128"
	core "github.com/wago-org/wago"
)

// An inline core instance regroups exports from existing instances. Groups
// used only as imports can forward the original core objects directly. A real
// passthrough module provides the instance context for consumers that call
// the group's exports directly or need a caller-dependent host function.

// shimSort is the core:sort of one passthrough item, matching the
// core-wasm-binary importdesc/exportdesc discriminator (funcs 0x00, tables
// 0x01, memories 0x02, globals 0x03, tags 0x04).
type shimSort byte

const (
	shimSortFunc   shimSort = 0x00
	shimSortTable  shimSort = 0x01
	shimSortMemory shimSort = 0x02
	shimSortGlobal shimSort = 0x03
	shimSortTag    shimSort = 0x04
)

// shimItem is one passthrough entry: import (fromModule, fromName) and
// re-export it as exportName. Params/Results are only meaningful (and
// required) when Sort == shimSortFunc; tables are always declared funcref
// with no bounds (min 0, no max -- always satisfiable against any real
// table, see buildPassthroughShim), and memories are always declared with no
// bounds either, for the same reason.
//
// GlobalType/GlobalMutable are meaningful (and required) when Sort ==
// shimSortGlobal. Unlike a table or memory, a global import is NOT satisfied
// by a permissive declaration: store.go's resolveImports requires the declared
// value type and mutability to match the source global EXACTLY, so both are
// read off the live source global by the caller (see resolveInlineExportItem)
// and reproduced verbatim here.
type shimItem struct {
	Sort          shimSort
	FromModule    string
	FromName      string
	ExportName    string
	Params        []api.ValueType // Sort == shimSortFunc only
	Results       []api.ValueType // Sort == shimSortFunc only
	GlobalType    api.ValueType   // Sort == shimSortGlobal only
	GlobalMutable bool            // Sort == shimSortGlobal only
	TagParams     []api.ValueType // Sort == shimSortTag only
}

// Only import consumers may use a group without a native instance.
// A core function alias can instead be lifted, used as an allocator, or passed
// to another adapter that invokes it directly.
func planImportGroups(comp *binary.Component) []bool {
	for _, exported := range comp.Exports {
		if exported.ExternType == 0 && exported.CoreSort == 0x12 {
			return nil
		}
	}
	importGroups := make([]bool, len(comp.CoreInstances))
	for index, instance := range comp.CoreInstances {
		importGroups[index] = instance.Kind == 0x01
	}
	for _, alias := range comp.Aliases {
		if alias.Sort != 0 || alias.TargetKind != 0x01 {
			continue
		}
		if alias.CoreSort == 0x12 {
			return nil
		}
		if uint64(alias.InstanceIdx) < uint64(len(importGroups)) {
			importGroups[alias.InstanceIdx] = false
		}
	}
	return importGroups
}

func forwardImportGroup(ctx context.Context, r api.Runtime, items []shimItem) (api.Module, error) {
	bindings := make([]api.ForwardedCoreExport, len(items))
	for i, item := range items {
		var kind core.ImportKind
		switch item.Sort {
		case shimSortFunc:
			kind = core.ImportFunc
		case shimSortMemory:
			kind = core.ImportMemory
		case shimSortTable:
			kind = core.ImportTable
		case shimSortGlobal:
			kind = core.ImportGlobal
		case shimSortTag:
			kind = core.ImportTag
		default:
			return nil, nil
		}
		bindings[i] = api.ForwardedCoreExport{Kind: kind, Module: item.FromModule, Name: item.FromName, Export: item.ExportName}
	}
	return api.ForwardImportGroup(ctx, r, bindings)
}

// buildPassthroughShim encodes a minimal core wasm binary that imports every
// item in items (by its FromModule/FromName) and re-exports it, unmodified,
// under ExportName. It has no function bodies at all -- every func is
// imported, never locally defined -- so no code section is emitted.
//
// Table items are declared with element type funcref and memory items with
// no explicit bounds; a wasm import validates successfully as long as the
// *declared* bounds are less than or equal to the real exporter's (an
// always-true statement for min=0/no-max), so this is safe regardless of the
// real item's actual size -- see the resolveImports bounds checks in
// internal/wasm/store.go, which this deliberately relies on without needing
// to duplicate their logic here.
//
// # Empty names
//
// ExportName and FromName may be "". A core wasm export/import field name is a
// `name` -- an arbitrary UTF-8 byte sequence, with no non-empty requirement,
// unique only within its module -- so "" is an ordinary name, not a missing
// one. The core spec suite asserts this directly (names.wast: "Test that we can
// use the empty string as a symbol", `(func (export "") ...)`), and wazy's core
// engine passes it: Module.Exports and resolveImports are plain map lookups
// with comma-ok, so "" never aliases "absent".
//
// This is not hypothetical. wit-component really emits it, in two shapes this
// package must instantiate:
//
//   - the "start shim": to run a reactor's `_initialize` after the whole graph
//     is wired, it emits a core module `(import "" "" (func)) (start 0)` fed by
//     an inline-export core instance `(export "" (func $_initialize))` -- so
//     both the import field name and this shim's ExportName are "". Every
//     componentize-go component has one (see the wit-component 0.253 output in
//     issue #25); wasmtime runs them.
//   - the official component-model conformance suite's fused.wast (vendored as
//     testdata/wast/fused/fused.{0,3}.wasm), whose nested components alias a
//     core export literally named "" and re-group it under "".
//
// Only FromModule is required to be non-empty, and that is an internal
// invariant rather than a wasm rule: the graph always names a shim's source by
// a synthesized resolver key (coreInstanceKey / canonGroupKey / a private host
// module name), never by a name the component chose, so "" there means the
// caller built the item wrong.
func buildPassthroughShim(items []shimItem) ([]byte, error) {
	var typeSec, importSec, exportSec bytes.Buffer
	var typeCount, importCount, exportCount uint32
	var funcIdx, tableIdx, memIdx, globalIdx, tagIdx uint32

	for i, it := range items {
		if it.FromModule == "" {
			return nil, fmt.Errorf("component/instance: buildPassthroughShim: item[%d] has an empty source module name", i)
		}

		switch it.Sort {
		case shimSortFunc:
			typeIdx := typeCount
			writeFuncType(&typeSec, it.Params, it.Results)
			typeCount++

			writeName(&importSec, it.FromModule)
			writeName(&importSec, it.FromName)
			importSec.WriteByte(0x00) // importdesc: func
			importSec.Write(leb128.EncodeUint32(typeIdx))
			importCount++

			writeName(&exportSec, it.ExportName)
			exportSec.WriteByte(0x00) // exportdesc: func
			exportSec.Write(leb128.EncodeUint32(funcIdx))
			exportCount++
			funcIdx++

		case shimSortTable:
			writeName(&importSec, it.FromModule)
			writeName(&importSec, it.FromName)
			importSec.WriteByte(0x01) // importdesc: table
			importSec.WriteByte(0x70) // elemtype: funcref
			writeLimits(&importSec, 0)
			importCount++

			writeName(&exportSec, it.ExportName)
			exportSec.WriteByte(0x01) // exportdesc: table
			exportSec.Write(leb128.EncodeUint32(tableIdx))
			exportCount++
			tableIdx++

		case shimSortMemory:
			writeName(&importSec, it.FromModule)
			writeName(&importSec, it.FromName)
			importSec.WriteByte(0x02) // importdesc: memory
			writeLimits(&importSec, 0)
			importCount++

			writeName(&exportSec, it.ExportName)
			exportSec.WriteByte(0x02) // exportdesc: memory
			exportSec.Write(leb128.EncodeUint32(memIdx))
			exportCount++
			memIdx++

		case shimSortGlobal:
			if it.GlobalType == 0 {
				return nil, fmt.Errorf("component/instance: buildPassthroughShim: item[%d] (global %q) has no value type", i, it.FromName)
			}
			writeName(&importSec, it.FromModule)
			writeName(&importSec, it.FromName)
			importSec.WriteByte(0x03)          // importdesc: global
			importSec.WriteByte(it.GlobalType) // globaltype: valtype
			if it.GlobalMutable {
				importSec.WriteByte(0x01) // mut: var
			} else {
				importSec.WriteByte(0x00) // mut: const
			}
			importCount++

			writeName(&exportSec, it.ExportName)
			exportSec.WriteByte(0x03) // exportdesc: global
			exportSec.Write(leb128.EncodeUint32(globalIdx))
			exportCount++
			globalIdx++

		case shimSortTag:
			typeIdx := typeCount
			writeFuncType(&typeSec, it.TagParams, nil)
			typeCount++

			writeName(&importSec, it.FromModule)
			writeName(&importSec, it.FromName)
			importSec.WriteByte(0x04) // importdesc: tag
			importSec.WriteByte(0x00) // tag attribute: exception
			importSec.Write(leb128.EncodeUint32(typeIdx))
			importCount++

			writeName(&exportSec, it.ExportName)
			exportSec.WriteByte(0x04) // exportdesc: tag
			exportSec.Write(leb128.EncodeUint32(tagIdx))
			exportCount++
			tagIdx++

		default:
			return nil, fmt.Errorf("component/instance: buildPassthroughShim: item[%d] has unsupported sort %#x", i, it.Sort)
		}
	}

	var out bytes.Buffer
	out.Write([]byte{0x00, 0x61, 0x73, 0x6d}) // magic
	out.Write([]byte{0x01, 0x00, 0x00, 0x00}) // version 1

	if typeCount > 0 {
		writeSection(&out, 1, prefixCount(typeCount, typeSec.Bytes()))
	}
	writeSection(&out, 2, prefixCount(importCount, importSec.Bytes()))
	writeSection(&out, 7, prefixCount(exportCount, exportSec.Bytes()))

	return out.Bytes(), nil
}

// writeFuncType appends a functype (0x60 vec(valtype) vec(valtype)) to buf.
func writeFuncType(buf *bytes.Buffer, params, results []api.ValueType) {
	buf.WriteByte(0x60)
	buf.Write(leb128.EncodeUint32(uint32(len(params))))
	buf.Write(params)
	buf.Write(leb128.EncodeUint32(uint32(len(results))))
	buf.Write(results)
}

// writeLimits appends a no-max limits (0x00 min) to buf -- the only shape
// buildPassthroughShim ever needs (see its doc: a declared bound of min=0/no
// max always validates against any real table or memory, regardless of its
// actual size).
func writeLimits(buf *bytes.Buffer, min uint32) {
	buf.WriteByte(0x00)
	buf.Write(leb128.EncodeUint32(min))
}

// writeName appends a wasm name (vec(byte): LEB128 length + raw utf8) to buf.
func writeName(buf *bytes.Buffer, name string) {
	buf.Write(leb128.EncodeUint32(uint32(len(name))))
	buf.WriteString(name)
}

// prefixCount prepends a LEB128-encoded element count to a section's already-
// encoded body, as every core wasm vec-shaped section requires.
func prefixCount(count uint32, body []byte) []byte {
	var out bytes.Buffer
	out.Write(leb128.EncodeUint32(count))
	out.Write(body)
	return out.Bytes()
}

// writeSection appends a full section (id + LEB128 size + body) to out.
func writeSection(out *bytes.Buffer, id byte, body []byte) {
	out.WriteByte(id)
	out.Write(leb128.EncodeUint32(uint32(len(body))))
	out.Write(body)
}
