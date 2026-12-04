package binary

import "fmt"

func (s *componentDecodeState) validateComponentInstance(instance Instance) error {
	if instance.Kind == 0x00 {
		if instance.ComponentIdx >= s.componentCount {
			return fmt.Errorf("component index %d out of bounds", instance.ComponentIdx)
		}
		for _, arg := range instance.Args {
			if !s.componentSortIndexValid(arg.Sort, arg.CoreSort, arg.SortIdx) {
				return fmt.Errorf("argument %q index %d out of bounds", arg.Name, arg.SortIdx)
			}
		}
		return nil
	}
	for _, export := range instance.Exports {
		if !s.componentSortIndexValid(export.Sort, export.CoreSort, export.SortIdx) {
			return fmt.Errorf("export %q index %d out of bounds", export.Name, export.SortIdx)
		}
	}
	return nil
}

func (s *componentDecodeState) componentSortIndexValid(sort, coreSort byte, index uint32) bool {
	switch sort {
	case 0x00:
		return s.coreSortIndexValid(coreSort, index)
	case 0x01:
		return uint64(index) < uint64(len(s.component.ComponentFuncSpace))
	case 0x02:
		return uint64(index) < uint64(len(s.component.ValueSpace))
	case 0x03:
		return uint64(index) < uint64(len(s.component.TypeSpace))
	case 0x04:
		return index < s.componentCount
	case 0x05:
		return uint64(index) < uint64(len(s.component.ComponentInstanceSpace))
	default:
		return false
	}
}

func (s *componentDecodeState) validateCoreInstance(instance CoreInstance) error {
	if instance.Kind == 0x00 {
		if uint64(instance.ModuleIdx) >= uint64(len(s.component.CoreModuleSpace)) {
			return fmt.Errorf("module index %d out of bounds", instance.ModuleIdx)
		}
		for _, arg := range instance.Args {
			if arg.InstanceIdx >= s.coreInstanceCount {
				return fmt.Errorf("argument %q instance index %d out of bounds", arg.Name, arg.InstanceIdx)
			}
		}
		return nil
	}
	for _, export := range instance.Exports {
		if !s.coreSortIndexValid(export.Sort, export.CoreSortIdx) {
			return fmt.Errorf("export %q index %d out of bounds", export.Name, export.CoreSortIdx)
		}
	}
	return nil
}

func (s *componentDecodeState) coreSortIndexValid(sort byte, index uint32) bool {
	switch sort {
	case 0x00:
		return uint64(index) < uint64(len(s.component.CoreFuncSpace))
	case 0x01:
		return index < s.coreTableCount
	case 0x02:
		return index < s.coreMemoryCount
	case 0x03:
		return index < s.coreGlobalCount
	case 0x04:
		return index < s.coreTagCount
	case 0x10:
		return uint64(index) < uint64(len(s.component.coreTypeSpace))
	case 0x11:
		return uint64(index) < uint64(len(s.component.CoreModuleSpace))
	case 0x12:
		return index < s.coreInstanceCount
	default:
		return false
	}
}

func (s *componentDecodeState) addCoreSort(sort byte) {
	switch sort {
	case 0x01:
		s.coreTableCount++
	case 0x02:
		s.coreMemoryCount++
	case 0x03:
		s.coreGlobalCount++
	case 0x04:
		s.coreTagCount++
	case 0x12:
		s.coreInstanceCount++
	}
}

func validateImportIndex(c *Component, im Import) error {
	var want string
	switch im.ExternType {
	case 0x01:
		want = "func"
	case 0x04:
		want = "component"
	case 0x05:
		want = "instance"
	case 0x03:
		if !im.TypeEqBound {
			return nil
		}
		if uint64(im.TypeEqIndex) >= uint64(len(c.TypeSpace)) {
			return fmt.Errorf("type index %d out of bounds", im.TypeEqIndex)
		}
		return nil
	default:
		return nil
	}

	desc, err := c.ResolveType(im.ExternIndex)
	if err != nil {
		return err
	}
	valid := false
	switch want {
	case "func":
		_, valid = desc.(FuncDesc)
	case "component":
		_, valid = desc.(ComponentDesc)
	case "instance":
		_, valid = desc.(InstanceDesc)
	}
	if !valid {
		return fmt.Errorf("type index %d is not a %s type", im.ExternIndex, want)
	}
	return nil
}

func validateCanonIndex(c *Component, canon Canon) error {
	if canon.Kind == CanonKindResourceNew || canon.Kind == CanonKindResourceDrop || canon.Kind == CanonKindResourceRep || canon.Kind == CanonKindResourceDropAsync {
		if uint64(canon.TypeIdx) >= uint64(len(c.TypeSpace)) {
			return fmt.Errorf("type index %d out of bounds", canon.TypeIdx)
		}
		if !isResourceTypeIndex(c, canon.TypeIdx) {
			return fmt.Errorf("type index %d is not a resource type", canon.TypeIdx)
		}
		if canon.Kind == CanonKindResourceNew || canon.Kind == CanonKindResourceRep {
			root := c.ResourceDefIndex(canon.TypeIdx)
			local := uint64(root) < uint64(len(c.TypeSpace)) && c.TypeSpace[root].Kind == TypeSpaceDef
			if !local {
				identity, known := componentResourceIdentity(c, canon.TypeIdx, 0)
				for candidate, entry := range c.TypeSpace {
					if !known || entry.Kind != TypeSpaceDef || identity != fmt.Sprintf("local:%d", candidate) {
						continue
					}
					if desc, err := c.ResolveType(uint32(candidate)); err == nil {
						_, local = desc.(ResourceDesc)
					}
				}
			}
			if !local {
				return fmt.Errorf("type index %d is not a local resource", canon.TypeIdx)
			}
		}
		return nil
	}
	if canon.Kind != CanonKindLift {
		return nil
	}
	desc, err := c.ResolveType(canon.TypeIdx)
	if err != nil {
		return err
	}
	if _, ok := desc.(FuncDesc); !ok {
		return fmt.Errorf("type index %d is not a function type", canon.TypeIdx)
	}
	return nil
}

func validateAliasExports(c *Component) error {
	for index, alias := range c.Aliases {
		switch alias.TargetKind {
		case 0x00:
			if uint64(alias.InstanceIdx) >= uint64(len(c.ComponentInstanceSpace)) {
				return fmt.Errorf("alias %d: instance index %d out of bounds", index, alias.InstanceIdx)
			}
			sort, coreSort, found, known := componentInstanceExportSort(c, alias.InstanceIdx, alias.Name, 0)
			if known && !found {
				return fmt.Errorf("alias %d: instance %d has no export named %q", index, alias.InstanceIdx, alias.Name)
			}
			if found && (sort != alias.Sort || sort == 0x00 && coreSort != alias.CoreSort) {
				return fmt.Errorf("alias %d: instance export %q has the wrong sort", index, alias.Name)
			}
		case 0x01:
			coreInstanceCount := len(c.coreInstanceSpace)
			if coreInstanceCount == 0 {
				coreInstanceCount = len(c.CoreInstances)
			}
			if uint64(alias.InstanceIdx) >= uint64(coreInstanceCount) {
				return fmt.Errorf("alias %d: core instance index %d out of bounds", index, alias.InstanceIdx)
			}
			sort, found, err := coreInstanceExportSort(c, alias.InstanceIdx, alias.Name)
			if err != nil {
				return err
			}
			if coreInstanceLocallyResolvable(c, alias.InstanceIdx) && !found {
				return fmt.Errorf("alias %d: core instance %d has no export named %q", index, alias.InstanceIdx, alias.Name)
			}
			if found && sort != alias.CoreSort {
				return fmt.Errorf("alias %d: core instance export %q has the wrong sort", index, alias.Name)
			}
		}
	}
	return nil
}

func componentInstanceExportSort(c *Component, index uint32, name string, depth int) (sort, coreSort byte, found, known bool) {
	if depth > resolveInstanceMaxDepth || uint64(index) >= uint64(len(c.ComponentInstanceSpace)) {
		return 0, 0, false, false
	}
	entry := c.ComponentInstanceSpace[index]
	switch entry.Kind {
	case ComponentInstanceFromExport:
		if uint64(entry.Export) >= uint64(len(c.Exports)) {
			return 0, 0, false, false
		}
		return componentInstanceExportSort(c, c.Exports[entry.Export].ExternIndex, name, depth+1)
	case ComponentInstanceFromImport:
		if uint64(entry.Import) >= uint64(len(c.Imports)) {
			return 0, 0, false, false
		}
		desc, err := c.ResolveType(c.Imports[entry.Import].ExternIndex)
		instance, ok := desc.(InstanceDesc)
		if err != nil || !ok {
			return 0, 0, false, false
		}
		if _, ok := instance.Exports[name]; ok {
			return 0x01, 0, true, true
		}
		if _, ok := instance.TypeExports[name]; ok {
			return 0x03, 0, true, true
		}
		if _, ok := instance.CoreModules[name]; ok {
			return 0x00, 0x11, true, true
		}
		if sort, ok := instance.OtherExports[name]; ok {
			return sort, 0, true, true
		}
		return 0, 0, false, true
	case ComponentInstanceFromDefinition:
		if uint64(entry.Instance) >= uint64(len(c.Instances)) {
			return 0, 0, false, false
		}
		instance := c.Instances[entry.Instance]
		if instance.Kind == 0x01 {
			for _, export := range instance.Exports {
				if export.Name == name {
					return export.Sort, export.CoreSort, true, true
				}
			}
			return 0, 0, false, true
		}
		return componentDefinitionExportSort(c, instance.ComponentIdx, name)
	default:
		return 0, 0, false, false
	}
}

func componentDefinitionExportSort(c *Component, index uint32, name string) (sort, coreSort byte, found, known bool) {
	if uint64(index) >= uint64(len(c.componentSpace)) {
		return 0, 0, false, false
	}
	entry := c.componentSpace[index]
	switch entry.kind {
	case componentFromDefinition:
		if uint64(entry.index) >= uint64(len(c.NestedComponents)) {
			return 0, 0, false, false
		}
		for _, export := range c.NestedComponents[entry.index].Exports {
			if export.Name == name {
				return export.ExternType, export.CoreSort, true, true
			}
		}
		return 0, 0, false, true
	case componentFromImport:
		if uint64(entry.index) >= uint64(len(c.Imports)) {
			return 0, 0, false, false
		}
		desc, err := c.ResolveType(c.Imports[entry.index].ExternIndex)
		component, ok := desc.(ComponentDesc)
		if err != nil || !ok {
			return 0, 0, false, false
		}
		sort, found := component.Exports[name]
		if found && sort == 0x00 {
			return sort, 0x11, true, true // Core module is the only core extern descriptor.
		}
		return sort, 0, found, true
	default:
		return 0, 0, false, false
	}
}

func coreInstanceLocallyResolvable(c *Component, index uint32) bool {
	instance, local := coreInstanceDefinition(c, index, 0)
	if !local {
		return false
	}
	if instance.Kind == 0x01 {
		return true
	}
	if uint64(instance.ModuleIdx) >= uint64(len(c.CoreModuleSpace)) {
		return false
	}
	module := c.CoreModuleSpace[instance.ModuleIdx]
	return module.Kind == CoreModuleFromDefinition && uint64(module.Index) < uint64(len(c.CoreModules))
}

func validateExportIndex(c *Component, ex Export) error {
	if ex.Ascribed {
		if err := validateExportAscription(c, ex); err != nil {
			return err
		}
	}
	switch ex.ExternType {
	case 0x00:
		switch ex.CoreSort {
		case 0x00:
			if uint64(ex.ExternIndex) >= uint64(len(c.CoreFuncSpace)) {
				return fmt.Errorf("core function index %d out of bounds", ex.ExternIndex)
			}
		case 0x10:
			if uint64(ex.ExternIndex) >= uint64(len(c.coreTypeSpace)) {
				return fmt.Errorf("core type index %d out of bounds", ex.ExternIndex)
			}
		case 0x11:
			if uint64(ex.ExternIndex) >= uint64(len(c.CoreModuleSpace)) {
				return fmt.Errorf("module index %d out of bounds", ex.ExternIndex)
			}
		}
	case 0x01:
		if uint64(ex.ExternIndex) >= uint64(len(c.ComponentFuncSpace)) {
			return fmt.Errorf("function index %d out of bounds", ex.ExternIndex)
		}
	case 0x02:
		if uint64(ex.ExternIndex) >= uint64(len(c.ValueSpace)) {
			return fmt.Errorf("value index %d out of bounds", ex.ExternIndex)
		}
	case 0x03:
		if uint64(ex.ExternIndex) >= uint64(len(c.TypeSpace)) {
			return fmt.Errorf("type index %d out of bounds", ex.ExternIndex)
		}
	case 0x05:
		if uint64(ex.ExternIndex) >= uint64(len(c.ComponentInstanceSpace)) {
			return fmt.Errorf("instance index %d out of bounds", ex.ExternIndex)
		}
	}
	return nil
}

func validateExportAscription(c *Component, ex Export) error {
	if ex.AscribedExternType != ex.ExternType {
		return fmt.Errorf("export sort %#x does not match ascribed sort %#x", ex.ExternType, ex.AscribedExternType)
	}
	if ex.AscribedExternType == 0x02 {
		if uint64(ex.ExternIndex) >= uint64(len(c.ValueSpace)) {
			return fmt.Errorf("value index %d out of bounds", ex.ExternIndex)
		}
		matcher := componentTypeMatcher{expected: c, actual: c}
		if !matcher.matchRef(*ex.AscribedValueType, c.ValueSpace[ex.ExternIndex]) {
			return fmt.Errorf("ascribed type of export does not match the value type")
		}
		return nil
	}
	if ex.AscribedExternType == 0x00 {
		if uint64(ex.AscribedTypeIndex) >= uint64(len(c.coreTypeSpace)) {
			return fmt.Errorf("core type index %d out of bounds", ex.AscribedTypeIndex)
		}
		if c.coreTypeSpace[ex.AscribedTypeIndex] != CoreTypeModule {
			return fmt.Errorf("core type index %d is not a module type", ex.AscribedTypeIndex)
		}
		return nil
	}
	desc, err := c.ResolveType(ex.AscribedTypeIndex)
	if err != nil {
		return err
	}
	valid := false
	switch ex.AscribedExternType {
	case 0x01:
		_, valid = desc.(FuncDesc)
	case 0x04:
		_, valid = desc.(ComponentDesc)
	case 0x05:
		_, valid = desc.(InstanceDesc)
	case 0x03:
		valid = true
	}
	if !valid {
		return fmt.Errorf("type index %d has the wrong kind for export ascription", ex.AscribedTypeIndex)
	}
	if expected, ok := desc.(InstanceDesc); ok {
		if actual, known := componentInstanceDesc(c, ex.ExternIndex); known && !instanceExportSortsMatch(expected, actual) {
			return fmt.Errorf("ascribed type of export is not compatible with the exported instance")
		}
	}
	return nil
}
