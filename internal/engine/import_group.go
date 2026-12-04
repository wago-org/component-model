package engine

import (
	"context"
	"errors"

	core "github.com/wago-org/wago"
)

// ForwardedCoreExport names a source export and its name in a core import group.
type ForwardedCoreExport struct {
	Kind                 core.ImportKind
	Module, Name, Export string
}

// ForwardImportGroup constructs a core import namespace without mapping a
// core instance. The caller must use it exclusively as an import namespace.
func ForwardImportGroup(ctx context.Context, runtime Runtime, entries []ForwardedCoreExport) (Module, error) {
	r, ok := runtime.(*runtimeAdapter)
	if !ok {
		return nil, nil
	}
	resolve := resolverFromContext(ctx)
	if resolve == nil {
		return nil, nil
	}
	group := &importGroup{funcs: make(map[string]Function, len(entries))}
	var created map[*hostFunction]*core.HostFuncRef
	var contextSource *hostContextSource
	for _, entry := range entries {
		mod := resolve(entry.Module)
		if mod == nil {
			return nil, group.Close(ctx)
		}
		if entry.Kind != core.ImportFunc {
			if !group.forwardObject(mod, entry) {
				return nil, group.Close(ctx)
			}
			continue
		}
		fn := mod.ExportedFunction(entry.Name)
		owner := forwardedCoreHost(mod, entry.Name)
		switch f := fn.(type) {
		case *wasmFunction:
			if f == nil {
				return nil, group.Close(ctx)
			}
		case *hostFunction:
			if !canForwardHostFunction(f) {
				return nil, group.Close(ctx)
			}
			if owner == nil {
				owner = created[f]
			}
			if owner == nil {
				def := f.Definition()
				params, paramsOK := coreNumericTypes(def.ParamTypes())
				results, resultsOK := coreNumericTypes(def.ResultTypes())
				if !paramsOK || !resultsOK {
					return nil, group.Close(ctx)
				}
				if contextSource == nil {
					contextSource = &hostContextSource{values: ctx, callers: r.callers}
				}
				var err error
				owner, err = r.funcrefs.New(adaptHostFunction(f, contextSource), core.FuncSig{
					Params: params, Results: results,
				})
				if err != nil {
					return nil, errors.Join(err, group.Close(ctx))
				}
				group.owned = append(group.owned, owner)
				if created == nil {
					created = make(map[*hostFunction]*core.HostFuncRef)
				}
				created[f] = owner
			}
		default:
			return nil, group.Close(ctx)
		}
		group.funcs[entry.Export] = fn
		if owner != nil {
			if group.hosts == nil {
				group.hosts = make(map[string]*core.HostFuncRef)
			}
			group.hosts[entry.Export] = owner
		}
	}
	return group, nil
}

func coreNumericTypes(values []ValueType) ([]core.ValType, bool) {
	types := make([]core.ValType, len(values))
	for i, v := range values {
		switch v {
		case ValueTypeI32:
			types[i] = core.ValI32
		case ValueTypeI64:
			types[i] = core.ValI64
		case ValueTypeF32:
			types[i] = core.ValF32
		case ValueTypeF64:
			types[i] = core.ValF64
		default:
			return nil, false
		}
	}
	return types, true
}

func canForwardHostFunction(hf *hostFunction) bool {
	if hf == nil {
		return false
	}
	switch hf.fn.(type) {
	case GoStackFunc, FlatIntegerDelegateFunc, GoVoidFunc, GoI32UnaryFunc, GoI32ConsumerFunc:
		return true
	}
	return false
}

func forwardedCoreHost(mod Module, name string) *core.HostFuncRef {
	switch m := mod.(type) {
	case *module:
		return m.forwardedHosts[name]
	case *importGroup:
		return m.hosts[name]
	}
	return nil
}

type importGroup struct {
	funcs   map[string]Function
	objects map[string]any
	hosts   map[string]*core.HostFuncRef
	owned   []*core.HostFuncRef
}

func (*importGroup) Name() string                            { return "" }
func (*importGroup) Memory() Memory                          { return nil }
func (m *importGroup) ExportedFunction(name string) Function { return m.funcs[name] }
func (m *importGroup) ExportedMemory(name string) Memory {
	mem, _ := m.objects[name].(*memory)
	if mem == nil {
		return nil
	}
	return mem
}
func (m *importGroup) ExportedGlobal(name string) Global {
	g, _ := m.objects[name].(*global)
	if g == nil {
		return nil
	}
	return g
}
func (m *importGroup) ExportedTag(name string) *Tag {
	tag, _ := m.objects[name].(*Tag)
	return tag
}

func exportedCoreTable(mod Module, name string) *core.Table {
	switch m := mod.(type) {
	case *module:
		table, err := m.in.ExportedTable(name)
		if err == nil {
			return table
		}
	case *importGroup:
		table, _ := m.objects[name].(*core.Table)
		return table
	}
	return nil
}

func (m *importGroup) forwardObject(mod Module, entry ForwardedCoreExport) bool {
	var object any
	switch entry.Kind {
	case core.ImportMemory:
		mem, ok := mod.ExportedMemory(entry.Name).(*memory)
		if !ok || mem == nil {
			return false
		}
		object = mem
	case core.ImportGlobal:
		g, ok := mod.ExportedGlobal(entry.Name).(*global)
		if !ok || g == nil {
			return false
		}
		object = g
	case core.ImportTable:
		table := exportedCoreTable(mod, entry.Name)
		if table == nil {
			return false
		}
		object = table
	case core.ImportTag:
		tag := ExportedTag(mod, entry.Name)
		if tag == nil {
			return false
		}
		object = tag
	default:
		return false
	}
	if m.objects == nil {
		m.objects = make(map[string]any)
	}
	m.objects[entry.Export] = object
	return true
}

func (m *importGroup) ExportedFunctionDefinitions() map[string]FunctionDefinition {
	defs := make(map[string]FunctionDefinition, len(m.funcs))
	for name, fn := range m.funcs {
		defs[name] = fn.Definition()
	}
	return defs
}

func (m *importGroup) Close(context.Context) error {
	var err error
	for i := len(m.owned) - 1; i >= 0; i-- {
		err = errors.Join(err, m.owned[i].Close())
	}
	m.owned = nil
	return err
}
