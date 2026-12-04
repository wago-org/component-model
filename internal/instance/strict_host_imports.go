package instance

import (
	"fmt"

	"github.com/wago-org/component-model/internal/binary"
)

func validateStrictHostImports(comp *binary.Component, cfg *config) error {
	for _, imported := range comp.Imports {
		switch imported.ExternType {
		case 0x01: // func
			if cfg.hostInterfaceFunc(imported, "") == nil {
				return missingHostImport(imported.Name, "")
			}
		case 0x02: // value
			if _, ok := cfg.valueImports[imported.Name]; !ok {
				return missingHostImport(imported.Name, "")
			}
		case 0x00: // core module
			if _, ok := cfg.hostCoreModule(imported, ""); !ok {
				return missingHostImport(imported.Name, "")
			}
		case 0x05: // instance
			if cfg.hostInterfaceFunc(imported, "") != nil {
				return fmt.Errorf("component/instance: host import %q: expected instance found func", imported.Name)
			}
			td, err := comp.ResolveType(imported.ExternIndex)
			if err != nil {
				return err
			}
			iface, ok := td.(binary.InstanceDesc)
			if !ok {
				return fmt.Errorf("component/instance: host import %q has type %T, want instance", imported.Name, td)
			}
			if err := validateStrictInstanceImports(comp, cfg, imported, iface, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateStrictInstanceImports(comp *binary.Component, cfg *config, imported binary.Import, iface binary.InstanceDesc, depth int) error {
	if depth >= 64 {
		return fmt.Errorf("component/instance: host import %q exceeds instance nesting depth 64", imported.Name)
	}
	for name := range iface.Exports {
		if cfg.hostInterfaceFunc(imported, name) == nil {
			return missingHostImport(imported.Name, name)
		}
	}
	for name := range iface.TypeExports {
		canonical, _, outer := iface.CanonicalResourceExport(name)
		if outer || canonical != name {
			continue // equality bounds require no separate host registration
		}
		if _, ok := cfg.hostResourceTag(imported, name); ok {
			continue
		}
		if cfg.hostInterfaceFunc(imported, name) != nil {
			return fmt.Errorf("component/instance: host import %q export %q: expected resource found func", imported.Name, name)
		}
		return missingHostImport(imported.Name, name)
	}
	// The ordinary core module validator already checks the top-level members.
	if depth > 0 {
		for name, required := range iface.CoreModules {
			module, ok := cfg.hostCoreModule(imported, name)
			if !ok {
				return missingHostImport(imported.Name, name)
			}
			if err := binary.ValidateCoreModuleBytes(module, required); err != nil {
				return fmt.Errorf("component/instance: host core module %q %q: %w", imported.Name, name, err)
			}
		}
	}
	for name, sort := range iface.OtherExports {
		if sort != 0x05 {
			return fmt.Errorf("component/instance: host import %q export %q has unsupported sort %#x", imported.Name, name, sort)
		}
		nested, err := comp.ResolveInstanceExport(iface, name)
		if err != nil {
			return err
		}
		child := imported.NestedInstance(name)
		if err := validateStrictInstanceImports(comp, cfg, child, nested, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func missingHostImport(iface, member string) error {
	if member == "" {
		return fmt.Errorf("component/instance: host import %q was not found", iface)
	}
	return fmt.Errorf("component/instance: host import %q export %q was not found", iface, member)
}
