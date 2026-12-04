package component

import (
	"context"
	"errors"
	"fmt"

	"github.com/wago-org/wago"
	"github.com/wago-org/wago/plugin"
)

// Runtime embeds the Component Model in a Go application. It owns a Wago
// runtime with the Component Model provider loaded. Close it when finished.
type Runtime struct {
	runtime *wago.Runtime
	service *plugin.Ref[Service]
}

const embedderID = PluginID + "/embedder"

type embedder struct{ runtime *Runtime }

func (e embedder) Register(reg *wago.Registrar) error {
	ref, err := plugin.Require(reg, Contract)
	if err != nil {
		return err
	}
	e.runtime.service = ref
	return nil
}

// NewRuntime starts a Component Model runtime with the supplied Wago options.
// Applications using a reviewed plugin graph can consume Contract directly.
func NewRuntime(ctx context.Context, opts ...wago.RuntimeOption) (*Runtime, error) {
	return NewRuntimeWithLimits(ctx, CoreLimits{}, opts...)
}

// CoreLimits caps the number of live core instances and their combined
// declared maximum linear memory across an embedded Runtime. A zero field
// uses the provider default (64 instances and 20 GiB).
type CoreLimits struct {
	Instances   uint32
	MemoryBytes uint64
}

// NewRuntimeWithLimits starts an embedded Component Model runtime using
// explicit core instance and memory limits.
func NewRuntimeWithLimits(ctx context.Context, limits CoreLimits, opts ...wago.RuntimeOption) (*Runtime, error) {
	if ctx == nil {
		return nil, fmt.Errorf("component: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	provider := Provider()
	for i := range provider.Definition.Authorities {
		request := &provider.Definition.Authorities[i]
		if request.Name != wago.AuthorityCoreInstanceInstantiate {
			continue
		}
		if limits.Instances != 0 {
			request.Scope.MaxInstances = limits.Instances
		}
		if limits.MemoryBytes != 0 {
			request.Scope.MaxMemoryBytes = limits.MemoryBytes
		}
		break
	}
	dependency := wago.PluginRequirement{ID: PluginID, Version: "^0.1.0"}
	consumer := wago.PluginProvider{
		Definition: wago.PluginDefinition{
			ID: embedderID, Version: "1.0.0", Name: "Component Model embedder",
			Provenance: provider.Definition.Provenance,
			Requires:   []wago.PluginRequirement{dependency},
			Consumes: []wago.ContractRequirement{{
				ID: Contract.ID(), Major: Contract.Major(), Mode: wago.ContractRequired,
			}},
		},
	}

	selections := make([]wago.PluginSelection, 0, 2)
	for _, definition := range []wago.PluginDefinition{provider.Definition, consumer.Definition} {
		digest, err := wago.DefinitionDigest(definition)
		if err != nil {
			return nil, err
		}
		selections = append(selections, wago.PluginSelection{ID: definition.ID, DefinitionDigest: digest})
	}
	for _, request := range provider.Definition.Authorities {
		selections[0].Grants = append(selections[0].Grants, wago.AuthorityGrant{Name: request.Name, Scope: request.Scope})
	}
	selections[1].Direct = true
	selections[1].Dependencies = map[string]string{PluginID: dependency.Version}
	selections[1].Contracts = []wago.ContractBinding{{
		ID: Contract.ID(), Major: Contract.Major(), Providers: []string{PluginID},
	}}

	rt := &Runtime{runtime: wago.NewRuntime(opts...)}
	consumer.New = func() wago.Plugin { return embedder{rt} }
	set := wago.PluginSet{Providers: []wago.PluginProvider{provider, consumer}, Selections: selections}
	if err := rt.runtime.LoadPlugins(ctx, set); err != nil {
		return nil, errors.Join(err, rt.Close())
	}
	return rt, nil
}

// Close shuts down the runtime and releases its resources.
func (r *Runtime) Close() error { return r.runtime.Close() }

// WithInstance instantiates wasm, calls fn, and closes the instance before
// returning. The instance is available for calls during fn.
func (r *Runtime) WithInstance(ctx context.Context, wasm []byte, fn func(*Instance) error, opts ...Option) error {
	return r.service.With(func(service Service) error {
		return service.WithInstance(ctx, wasm, fn, opts...)
	})
}

// Call instantiates a component and invokes one synchronous or asynchronous
// export. Use "interface#member" for an interface function. Use WithInstance
// for multiple calls, custom imports, or results that contain resources.
func (r *Runtime) Call(ctx context.Context, wasm []byte, export string, args ...Value) (values []Value, err error) {
	err = r.WithInstance(ctx, wasm, func(in *Instance) error {
		values, err = in.Invoke(ctx, export, args...)
		return err
	})
	return values, err
}
