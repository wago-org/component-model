package instance

import (
	"fmt"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
)

// WithValue supplies a component's standalone value import.
func WithValue(name string, value abi.Value) Option {
	return func(cfg *config) {
		if cfg.valueImports == nil {
			cfg.valueImports = make(map[string]abi.Value)
		}
		if _, duplicate := cfg.valueImports[name]; duplicate {
			if cfg.registrationErr == nil {
				cfg.registrationErr = fmt.Errorf("component/instance: value import %q was registered twice", name)
			}
			return
		}
		cfg.valueImports[name] = value
	}
}

// ExportedValue reads a value exported at instantiation.
func (in *Instance) ExportedValue(name string) (abi.Value, bool) {
	value, ok := in.valueExports[name]
	return value, ok
}

func instantiateValues(comp *binary.Component, cfg *config) ([]abi.Value, error) {
	if len(comp.ValueSpace) == 0 {
		return nil, nil
	}
	values := make([]abi.Value, len(comp.ValueSpace))
	for _, im := range comp.Imports {
		if im.ExternType != 0x02 {
			continue
		}
		input, ok := cfg.valueImports[im.Name]
		if !ok {
			return nil, missingHostImport(im.Name, "")
		}
		value, err := copyComponentValue(comp, *im.ValueType, input)
		if err != nil {
			return nil, fmt.Errorf("component/instance: value import %q: %w", im.Name, err)
		}
		values[im.ValueIndex] = value
	}
	return values, nil
}

// Ownership of a value moves exactly once. The decoder validates that
// property, including export and start argument uses, before execution.
func (g *graphCore) takeValue(index uint32, children map[int]*Instance) (abi.Value, error) {
	comp := g.instance.comp
	for {
		source, alias := comp.ValueAliases[index]
		if !alias {
			value := g.values[index]
			g.values[index] = nil
			return value, nil
		}
		if source.Inline && len(source.Instances) == 0 {
			if g.inlineTaken[source.Index] {
				return nil, fmt.Errorf("inline value %d was already consumed", source.Index)
			}
			if g.inlineTaken == nil {
				g.inlineTaken = make(map[uint32]bool)
			}
			g.inlineTaken[source.Index] = true
			index = source.Index
			continue
		}
		var owner *Instance
		instances := children
		for _, index := range source.Instances {
			owner = instances[int(index)]
			if owner == nil {
				return nil, fmt.Errorf("value source instance %d is unavailable", index)
			}
			instances = owner.instanceChildren
		}
		if source.Inline {
			value, ok := owner.inlineValues[source.Index]
			if !ok {
				return nil, fmt.Errorf("inline value %d is unavailable or already consumed", source.Index)
			}
			delete(owner.inlineValues, source.Index)
			return value, nil
		}
		value, ok := owner.valueExports[source.Name]
		if !ok {
			return nil, fmt.Errorf("instance value export %q is unavailable or already consumed", source.Name)
		}
		delete(owner.valueExports, source.Name)
		return value, nil
	}
}

func rejectValueHandle(comp *binary.Component, ref binary.TypeRef) error {
	resolve := typeResolver(comp)
	typ, err := resolveTypeRef(&ref, resolve)
	if err != nil {
		return err
	}
	if typeContainsResource(typ, resolve, 0) {
		return fmt.Errorf("component values containing handles are unsupported")
	}
	return nil
}

func copyComponentValue(comp *binary.Component, ref binary.TypeRef, value abi.Value) (abi.Value, error) {
	resolve := typeResolver(comp)
	typ, err := resolveTypeRef(&ref, resolve)
	if err != nil {
		return nil, err
	}
	if typeContainsResource(typ, resolve, 0) {
		return nil, fmt.Errorf("component values containing handles are unsupported")
	}
	// Take an instance-owned snapshot, including slices nested in composite values.
	var memory hostReexportMemory
	var flat [abi.MaxFlatParams]abi.CoreValue
	slots, err := abi.LowerFlatInto(flat[:0], value, typ, resolve, abi.Realloc{Call: memory.allocate, Memory: &memory}, nil)
	if err != nil {
		return nil, err
	}
	return abi.LiftFlat(slots, typ, resolve, memory)
}
