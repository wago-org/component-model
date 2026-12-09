package component

import (
	"slices"
	"strings"

	"github.com/wago-org/component-model/internal/binary"
)

// ImportKind describes the item a component requests from its host environment.
type ImportKind string

const (
	ImportCoreModule ImportKind = "core module"
	ImportFunction   ImportKind = "function"
	ImportValue      ImportKind = "value"
	ImportType       ImportKind = "type"
	ImportComponent  ImportKind = "component"
	ImportInstance   ImportKind = "instance"
)

var importKinds = [...]ImportKind{
	0x00: ImportCoreModule,
	0x01: ImportFunction,
	0x02: ImportValue,
	0x03: ImportType,
	0x04: ImportComponent,
	0x05: ImportInstance,
}

func importKindOf(sort byte) ImportKind {
	if int(sort) < len(importKinds) {
		return importKinds[sort]
	}
	return ""
}

// Import describes one top-level import. Use Name when registering a host
// binding. Implements carries the optional WIT identity for an aliased name.
type Import struct {
	Name          string
	Kind          ImportKind
	Implements    string
	VersionSuffix string
	ExternalID    *string
}

// InspectImports reads top-level import metadata in declaration order without
// decoding or compiling the nested modules.
func InspectImports(wasm []byte) ([]Import, error) {
	imports, err := binary.ReadImports(wasm)
	if err != nil {
		return nil, err
	}
	return componentImports(imports), nil
}

func componentImports(imports []binary.Import) []Import {
	if len(imports) == 0 {
		return nil
	}
	result := make([]Import, len(imports))
	for i, item := range imports {
		result[i] = Import{
			Name: item.Name, Kind: importKindOf(item.ExternType), Implements: item.Implements,
			VersionSuffix: item.VersionSuffix, ExternalID: copyExternalID(item.ExternalID),
		}
	}
	return result
}

// ImportMember describes one member of an imported instance.
type ImportMember struct {
	Name string
	Kind ImportKind
}

func componentImportMembers(decoded *binary.Component, path string) []ImportMember {
	root, suffix, nested := strings.Cut(path, "#")
	for index, entry := range decoded.ComponentInstanceSpace {
		if entry.Kind != binary.ComponentInstanceFromImport || decoded.Imports[entry.Import].Name != root {
			continue
		}
		var members []string
		if nested {
			members = strings.Split(suffix, "#")
		}
		desc, ok := decoded.DeclaredInstanceType(uint32(index), members)
		if !ok {
			return nil
		}
		return importMembers(desc)
	}
	return nil
}

func importMembers(desc binary.InstanceDesc) []ImportMember {
	members := make([]ImportMember, 0, len(desc.Exports)+len(desc.TypeExports)+len(desc.CoreModules)+len(desc.OtherExports))
	for name := range desc.Exports {
		members = append(members, ImportMember{Name: name, Kind: ImportFunction})
	}
	for name := range desc.TypeExports {
		members = append(members, ImportMember{Name: name, Kind: ImportType})
	}
	for name := range desc.CoreModules {
		members = append(members, ImportMember{Name: name, Kind: ImportCoreModule})
	}
	for name, sort := range desc.OtherExports {
		members = append(members, ImportMember{Name: name, Kind: importKindOf(sort)})
	}
	slices.SortFunc(members, func(a, b ImportMember) int { return strings.Compare(a.Name, b.Name) })
	return members
}

// ExportNames returns the component's top-level export names in declaration
// order. It reads metadata without compiling or running the component.
func ExportNames(wasm []byte) ([]string, error) {
	exports, err := binary.ReadExports(wasm)
	if err != nil {
		return nil, err
	}
	return exportNames(exports), nil
}

func exportNames(exports []binary.Export) []string {
	names := make([]string, len(exports))
	for i, export := range exports {
		names[i] = export.Name
	}
	return names
}

// InterfaceExport describes an exported interface's callable name and WIT
// identity. An implements annotation can supply a WIT identity for a plain name.
type InterfaceExport struct {
	Name       string
	Interface  string
	ExternalID *string
	// VersionSuffix restores the full interface version when appended to Interface.
	VersionSuffix string
}

// InterfaceExports reads top-level interface exports in declaration order.
func InterfaceExports(wasm []byte) ([]InterfaceExport, error) {
	exports, err := binary.ReadExports(wasm)
	if err != nil {
		return nil, err
	}
	return interfaceExports(exports), nil
}

func interfaceExports(exports []binary.Export) []InterfaceExport {
	var interfaces []InterfaceExport
	for _, export := range exports {
		if export.ExternType != 0x05 {
			continue
		}
		id := export.Implements
		if id == "" {
			id = export.Name
		}
		interfaces = append(interfaces, InterfaceExport{
			Name: export.Name, Interface: id, ExternalID: copyExternalID(export.ExternalID), VersionSuffix: export.VersionSuffix,
		})
	}
	return interfaces
}

func copyExternalID(externalID *string) *string {
	if externalID == nil {
		return nil
	}
	id := *externalID
	return &id
}
