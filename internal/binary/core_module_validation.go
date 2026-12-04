package binary

import (
	"fmt"

	corewasm "github.com/wago-org/wago/src/core/compiler/wasm"
)

// validateCoreModuleArguments checks component-instantiation arguments whose
// declared sort is core module. Core module values are matched structurally:
// imports are contravariant and exports are covariant.
func validateCoreModuleArguments(c *Component) error {
	for instanceIndex, instance := range c.Instances {
		if instance.Kind != 0x00 || int(instance.ComponentIdx) >= len(c.NestedComponents) {
			continue
		}
		nested := c.NestedComponents[instance.ComponentIdx]
		args := make(map[string]InstantiateArg, len(instance.Args))
		for _, arg := range instance.Args {
			args[arg.Name] = arg
		}
		for _, imported := range nested.Imports {
			if imported.ExternType != 0x00 {
				continue
			}
			expected, ok := nested.CoreModuleType(imported.ExternIndex)
			if !ok {
				return fmt.Errorf("component instance %d import %q: core module type %d is unresolved", instanceIndex, imported.Name, imported.ExternIndex)
			}
			arg, ok := args[imported.Name]
			if !ok {
				return fmt.Errorf("component instance %d: missing core module argument %q", instanceIndex, imported.Name)
			}
			if arg.Sort != 0x00 || arg.CoreSort != 0x11 {
				return fmt.Errorf("component instance %d argument %q: expected core module", instanceIndex, imported.Name)
			}
			if int(arg.SortIdx) >= len(c.CoreModuleSpace) {
				return fmt.Errorf("component instance %d argument %q: core module index %d out of bounds", instanceIndex, imported.Name, arg.SortIdx)
			}
			moduleEntry := c.CoreModuleSpace[arg.SortIdx]
			if moduleEntry.Kind != CoreModuleFromDefinition {
				// Imported, aliased, and re-exported modules are validated when
				// their concrete provider is bound by the parent graph.
				continue
			}
			actual, err := decodedCoreModule(c, moduleEntry.Index)
			if err != nil {
				return fmt.Errorf("component instance %d argument %q: decode core module: %w", instanceIndex, imported.Name, err)
			}
			if err := coreModuleSubtype(actual, expected); err != nil {
				return fmt.Errorf("component instance %d argument %q: %w", instanceIndex, imported.Name, err)
			}
		}
	}
	return nil
}

func validateCoreInstanceArguments(c *Component) error {
	for instanceIndex, instance := range c.CoreInstances {
		if instance.Kind != 0x00 || uint64(instance.ModuleIdx) >= uint64(len(c.CoreModuleSpace)) {
			continue
		}
		moduleEntry := c.CoreModuleSpace[instance.ModuleIdx]
		if moduleEntry.Kind != CoreModuleFromDefinition {
			continue
		}
		required, err := decodedCoreModule(c, moduleEntry.Index)
		if err != nil {
			return fmt.Errorf("core instance %d: decode module: %w", instanceIndex, err)
		}
		args := make(map[string]uint32, len(instance.Args))
		for _, arg := range instance.Args {
			args[arg.Name] = arg.InstanceIdx
		}
		for _, imported := range required.Imports {
			argument, found := args[imported.Module]
			if !found {
				return fmt.Errorf("core instance %d: missing module instantiation argument %q", instanceIndex, imported.Module)
			}
			if !coreInstanceExportsKnown(c, argument) {
				continue
			}
			actualModule, actualType, found, err := coreInstanceExportExtern(c, argument, imported.Name, 0)
			if err != nil {
				return fmt.Errorf("core instance %d import %q: %w", instanceIndex, imported.Module+"::"+imported.Name, err)
			}
			if !found {
				return fmt.Errorf("core instance %d argument %q does not export an item named %q", instanceIndex, imported.Module, imported.Name)
			}
			if actualModule != nil && !coreExternSubtype(actualModule, actualType, required, imported.Type) {
				return fmt.Errorf("core instance %d: type mismatch for import %q", instanceIndex, imported.Module+"::"+imported.Name)
			}
		}
	}
	return nil
}

func coreInstanceExportsKnown(c *Component, index uint32) bool {
	instance, local := coreInstanceDefinition(c, index, 0)
	if !local {
		return false
	}
	if instance.Kind == 0x01 {
		return true
	}
	return uint64(instance.ModuleIdx) < uint64(len(c.CoreModuleSpace)) &&
		c.CoreModuleSpace[instance.ModuleIdx].Kind == CoreModuleFromDefinition
}

func coreInstanceExportExtern(c *Component, index uint32, name string, depth int) (*corewasm.Module, corewasm.ExternType, bool, error) {
	instance, local := coreInstanceDefinition(c, index, depth)
	if !local {
		return nil, corewasm.ExternType{}, false, nil
	}
	if instance.Kind == 0x01 {
		for _, export := range instance.Exports {
			if export.Name != name {
				continue
			}
			if export.Sort == byte(corewasm.ExternFunc) {
				module, typ, resolved, err := coreFunctionExtern(c, export.CoreSortIdx, depth+1)
				if err != nil || resolved {
					return module, typ, resolved, err
				}
				return nil, corewasm.ExternType{Kind: corewasm.ExternFunc}, true, nil
			}
			// The sort is still authoritative for missing/wrong-sort checks,
			// even when the originating table/memory/global is imported and
			// its full structural payload is not locally recoverable.
			return nil, corewasm.ExternType{Kind: corewasm.ExternKind(export.Sort)}, true, nil
		}
		return nil, corewasm.ExternType{}, false, nil
	}
	if uint64(instance.ModuleIdx) >= uint64(len(c.CoreModuleSpace)) {
		return nil, corewasm.ExternType{}, false, nil
	}
	entry := c.CoreModuleSpace[instance.ModuleIdx]
	if entry.Kind != CoreModuleFromDefinition {
		return nil, corewasm.ExternType{}, false, nil
	}
	module, err := decodedCoreModule(c, entry.Index)
	if err != nil {
		return nil, corewasm.ExternType{}, false, err
	}
	for _, export := range module.Exports {
		if export.Name == name {
			typ, ok := coreModuleExportType(module, export)
			return module, typ, ok, nil
		}
	}
	return module, corewasm.ExternType{}, false, nil
}

func coreInstanceDefinition(c *Component, index uint32, depth int) (CoreInstance, bool) {
	if depth > maxCoreFunctionResolutionDepth {
		return CoreInstance{}, false
	}
	if len(c.coreInstanceSpace) == 0 {
		if uint64(index) < uint64(len(c.CoreInstances)) {
			return c.CoreInstances[index], true
		}
		return CoreInstance{}, false
	}
	if uint64(index) >= uint64(len(c.coreInstanceSpace)) {
		return CoreInstance{}, false
	}
	entry := c.coreInstanceSpace[index]
	switch entry.kind {
	case coreInstanceFromDefinition:
		if uint64(entry.index) < uint64(len(c.CoreInstances)) {
			return c.CoreInstances[entry.index], true
		}
	case coreInstanceFromExport:
		if uint64(entry.index) < uint64(len(c.Exports)) {
			return coreInstanceDefinition(c, c.Exports[entry.index].ExternIndex, depth+1)
		}
	}
	return CoreInstance{}, false
}

func coreFunctionExtern(c *Component, index uint32, depth int) (*corewasm.Module, corewasm.ExternType, bool, error) {
	if depth > maxCoreFunctionResolutionDepth || uint64(index) >= uint64(len(c.CoreFuncSpace)) {
		return nil, corewasm.ExternType{}, false, nil
	}
	entry := c.CoreFuncSpace[index]
	if entry.Kind != CoreFuncFromAlias || uint64(entry.Alias) >= uint64(len(c.Aliases)) {
		return nil, corewasm.ExternType{}, false, nil
	}
	alias := c.Aliases[entry.Alias]
	if alias.TargetKind != 0x01 || alias.CoreSort != 0x00 {
		return nil, corewasm.ExternType{}, false, nil
	}
	return coreInstanceExportExtern(c, alias.InstanceIdx, alias.Name, depth+1)
}

func decodedCoreModule(c *Component, index uint32) (*corewasm.Module, error) {
	if uint64(index) >= uint64(len(c.CoreModules)) {
		return nil, fmt.Errorf("core module index %d out of bounds", index)
	}
	module := &c.CoreModules[index]
	if module.decoded != nil {
		return module.decoded, nil
	}
	moduleBytes, err := embeddedCoreModuleBytes(c, *module)
	if err != nil {
		return nil, err
	}
	module.decoded, err = corewasm.DecodeModule(moduleBytes)
	return module.decoded, err
}

// CoreModuleType resolves a component core type index when its declaration is
// present in this component.
func (c *Component) CoreModuleType(index uint32) (*CoreModuleType, bool) {
	if uint64(index) < uint64(len(c.coreModuleTypeSpace)) {
		module := c.coreModuleTypeSpace[index]
		return module, module != nil
	}

	for i := range c.CoreTypes {
		coreType := &c.CoreTypes[i]
		if coreType.Index == index && coreType.Kind == CoreTypeModule && coreType.Module != nil {
			return coreType.Module, true
		}
	}
	return nil, false
}

func embeddedCoreModuleBytes(c *Component, module CoreModule) ([]byte, error) {
	end := module.Offset + module.Size
	if module.Offset < 0 || module.Size < 0 || end < module.Offset || end > len(c.Bytes) {
		return nil, fmt.Errorf("core module byte range [%d:%d) is out of bounds", module.Offset, end)
	}
	return c.Bytes[module.Offset:end], nil
}

// ValidateCoreModuleBytes verifies that a concrete core module satisfies a
// component-declared core module type. Imports are contravariant and exports
// are covariant, matching Component Model module subtyping.
func ValidateCoreModuleBytes(moduleBytes []byte, required *CoreModuleType) error {
	if required == nil {
		return fmt.Errorf("core module type is unresolved")
	}
	actual, err := corewasm.DecodeModule(moduleBytes)
	if err != nil {
		return fmt.Errorf("decode core module: %w", err)
	}
	return coreModuleSubtype(actual, required)
}

func coreModuleSubtype(actual *corewasm.Module, required *CoreModuleType) error {
	requiredModule := &corewasm.Module{Types: required.Types}
	requiredImports := make(map[string]CoreModuleTypeImport, len(required.Imports))
	for _, imported := range required.Imports {
		requiredImports[imported.Module+"\x00"+imported.Name] = imported
	}
	for _, imported := range actual.Imports {
		requiredImport, ok := requiredImports[imported.Module+"\x00"+imported.Name]
		if !ok {
			return fmt.Errorf("missing expected import `%s::%s`", imported.Module, imported.Name)
		}
		// A supplied module may require less than the declared module type:
		// values satisfying the declared import must satisfy the actual import.
		if !coreExternSubtype(requiredModule, requiredImport.Type, actual, imported.Type) {
			return fmt.Errorf("type mismatch in import `%s::%s`", imported.Module, imported.Name)
		}
	}

	actualExports := make(map[string]corewasm.ExternType, len(actual.Exports))
	for _, exported := range actual.Exports {
		typ, ok := coreModuleExportType(actual, exported)
		if ok {
			actualExports[exported.Name] = typ
		}
	}
	for _, requiredExport := range required.Exports {
		actualExport, ok := actualExports[requiredExport.Name]
		if !ok {
			return fmt.Errorf("missing expected export `%s`", requiredExport.Name)
		}
		if !coreExternSubtype(actual, actualExport, requiredModule, requiredExport.Type) {
			return fmt.Errorf("type mismatch in export `%s`", requiredExport.Name)
		}
	}
	return nil
}

func coreModuleExportType(module *corewasm.Module, exported corewasm.Export) (corewasm.ExternType, bool) {
	index := exported.Index.Index
	switch exported.Index.Kind {
	case corewasm.ExternFunc:
		typeIndex, ok := module.FuncTypeIndex(index)
		return corewasm.NewFuncExternType(typeIndex), ok
	case corewasm.ExternTable:
		table, ok := module.TableType(index)
		return corewasm.NewTableExternType(table), ok
	case corewasm.ExternMem:
		memory, ok := module.MemoryType(index)
		return corewasm.NewMemExternType(memory), ok
	case corewasm.ExternGlobal:
		global, ok := module.GlobalTypeByIndex(index)
		return corewasm.NewGlobalExternType(global), ok
	case corewasm.ExternTag:
		tag, ok := coreModuleTagType(module, index)
		return corewasm.NewTagExternType(tag), ok
	default:
		return corewasm.ExternType{}, false
	}
}

func coreModuleTagType(module *corewasm.Module, index uint32) (corewasm.TagType, bool) {
	for _, imported := range module.Imports {
		if imported.Type.Kind != corewasm.ExternTag {
			continue
		}
		if index == 0 {
			return imported.Type.TagType(), true
		}
		index--
	}
	if int(index) >= len(module.Tags) {
		return corewasm.TagType{}, false
	}
	return module.Tags[index], true
}

func coreExternSubtype(actualModule *corewasm.Module, actual corewasm.ExternType, requiredModule *corewasm.Module, required corewasm.ExternType) bool {
	if actual.Kind != required.Kind {
		return false
	}
	switch actual.Kind {
	case corewasm.ExternFunc:
		actualKey, actualOK := actualModule.StructuralTypeKeyChecked(actual.FuncType().Index)
		requiredKey, requiredOK := requiredModule.StructuralTypeKeyChecked(required.FuncType().Index)
		return actualOK && requiredOK && actualKey == requiredKey
	case corewasm.ExternTable:
		a, r := actual.TableType(), required.TableType()
		return a.Ref == r.Ref && coreLimitsSubtype(a.Limits, r.Limits)
	case corewasm.ExternMem:
		a, r := actual.MemType(), required.MemType()
		return a.Shared == r.Shared && coreLimitsSubtype(a.Limits, r.Limits)
	case corewasm.ExternGlobal:
		a, r := actual.GlobalType(), required.GlobalType()
		return a == r
	case corewasm.ExternTag:
		actualKey, actualOK := actualModule.StructuralTypeKeyChecked(actual.TagType().Type.Index)
		requiredKey, requiredOK := requiredModule.StructuralTypeKeyChecked(required.TagType().Type.Index)
		return actualOK && requiredOK && actualKey == requiredKey
	default:
		return false
	}
}

func coreLimitsSubtype(actual, required corewasm.Limits) bool {
	if actual.Addr64 != required.Addr64 || actual.Min < required.Min {
		return false
	}
	if !required.HasMax {
		return true
	}
	return actual.HasMax && actual.Max <= required.Max
}
