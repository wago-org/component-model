package binary

import "fmt"

// validateCoreTags checks the identity-bearing tag references that can be
// resolved entirely within this component. Imported core instances remain a
// runtime graph concern because their concrete exports are supplied later.
func validateCoreTags(c *Component) error {
	tagCount := uint32(0)
	for _, alias := range c.Aliases {
		if alias.Sort != 0x00 || alias.CoreSort != 0x04 || alias.TargetKind != 0x01 {
			continue
		}
		kind, known, err := coreInstanceExportSort(c, alias.InstanceIdx, alias.Name)
		if err != nil {
			return err
		}
		if known && kind != 0x04 {
			return fmt.Errorf("export `%s` for core instance %d is not a tag", alias.Name, alias.InstanceIdx)
		}
		tagCount++
	}

	for _, instance := range c.CoreInstances {
		if instance.Kind != 0x01 {
			continue
		}
		for _, exported := range instance.Exports {
			if exported.Sort == 0x04 && exported.CoreSortIdx >= tagCount {
				return fmt.Errorf("unknown tag %d: tag index out of bounds", exported.CoreSortIdx)
			}
		}
	}
	return nil
}

func coreInstanceExportSort(c *Component, instanceIndex uint32, name string) (byte, bool, error) {
	instance, local := coreInstanceDefinition(c, instanceIndex, 0)
	if !local {
		return 0, false, nil
	}
	if instance.Kind == 0x01 {
		for _, exported := range instance.Exports {
			if exported.Name == name {
				return exported.Sort, true, nil
			}
		}
		return 0, false, nil
	}
	if int(instance.ModuleIdx) >= len(c.CoreModuleSpace) {
		return 0, false, nil
	}
	moduleEntry := c.CoreModuleSpace[instance.ModuleIdx]
	if moduleEntry.Kind != CoreModuleFromDefinition || int(moduleEntry.Index) >= len(c.CoreModules) {
		return 0, false, nil
	}
	module, err := decodedCoreModule(c, moduleEntry.Index)
	if err != nil {
		return 0, false, fmt.Errorf("decode core module %d: %w", instance.ModuleIdx, err)
	}
	for _, exported := range module.Exports {
		if exported.Name == name {
			return byte(exported.Index.Kind), true, nil
		}
	}
	return 0, false, nil
}
