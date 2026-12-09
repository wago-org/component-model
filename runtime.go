package component

import (
	"context"
	"fmt"

	"github.com/wago-org/wago"
	"github.com/wago-org/wago/plugin"
)

// Runtime embeds the Component Model on top of a caller-owned Wago runtime.
// The caller is responsible for configuring and closing the underlying
// *wago.Runtime.
type Runtime struct {
	runtime *wago.Runtime
	service *plugin.Ref[Service]
}

// RuntimeOption configures an embedded Component Model Runtime.
type RuntimeOption func(*runtimeConfig)

type runtimeConfig struct {
	maxInstances   uint32
	maxMemoryBytes uint64
}

// WithMaxInstances caps the number of live core instances across the Runtime.
// Zero uses the provider default (64 instances).
func WithMaxInstances(n uint32) RuntimeOption {
	return func(c *runtimeConfig) { c.maxInstances = n }
}

// WithMaxMemory caps the combined declared maximum linear memory in bytes
// across live core instances on the Runtime. Zero uses the provider default (20 GiB).
func WithMaxMemory(bytes uint64) RuntimeOption {
	return func(c *runtimeConfig) { c.maxMemoryBytes = bytes }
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

// NewRuntime loads the Component Model provider onto a caller-owned
// *wago.Runtime. The caller configures and closes wagoRT directly.
// Applications using a reviewed plugin graph can consume Contract directly.
func NewRuntime(ctx context.Context, wagoRT *wago.Runtime, opts ...RuntimeOption) (*Runtime, error) {
	if ctx == nil {
		return nil, fmt.Errorf("component: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if wagoRT == nil {
		return nil, fmt.Errorf("component: nil wago runtime")
	}

	var cfg runtimeConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	provider := Provider()
	for i := range provider.Definition.Authorities {
		request := &provider.Definition.Authorities[i]
		if request.Name != wago.AuthorityCoreInstanceInstantiate {
			continue
		}
		if cfg.maxInstances != 0 {
			request.Scope.MaxInstances = cfg.maxInstances
		}
		if cfg.maxMemoryBytes != 0 {
			request.Scope.MaxMemoryBytes = cfg.maxMemoryBytes
		}
		break
	}
	dependency := wago.PluginRequirement{ID: PluginID, Version: "^0.2.0"}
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

	rt := &Runtime{runtime: wagoRT}
	consumer.New = func() wago.Plugin { return embedder{rt} }
	set := wago.PluginSet{Providers: []wago.PluginProvider{provider, consumer}, Selections: selections}
	if err := wagoRT.LoadPlugins(ctx, set); err != nil {
		return nil, err
	}
	return rt, nil
}

// Wago returns the underlying *wago.Runtime supplied to NewRuntime.
func (r *Runtime) Wago() *wago.Runtime {
	if r == nil {
		return nil
	}
	return r.runtime
}

// Close detaches this handle from the underlying *wago.Runtime without closing
// it. The caller remains responsible for closing the *wago.Runtime passed to
// NewRuntime.
func (r *Runtime) Close() error {
	if r == nil {
		return nil
	}
	r.service = nil
	r.runtime = nil
	return nil
}

// WithInstance instantiates wasm, calls fn, and closes the instance before
// returning. The instance is valid for the duration of fn.
func (r *Runtime) WithInstance(ctx context.Context, wasm []byte, fn func(*Instance) error, opts ...Option) error {
	if r == nil || r.service == nil {
		return fmt.Errorf("component: nil runtime")
	}
	return r.service.With(func(service Service) error {
		return service.WithInstance(ctx, wasm, fn, opts...)
	})
}

// Call instantiates wasm and invokes one synchronous or asynchronous export.
// Use "interface#member" for an interface function. Use Compile for repeated
// calls, or WithInstance for multiple calls on the same instance.
func (r *Runtime) Call(ctx context.Context, wasm []byte, export string, args ...Value) (values []Value, err error) {
	err = r.WithInstance(ctx, wasm, func(in *Instance) error {
		values, err = in.Call(ctx, export, args...)
		return err
	})
	return values, err
}
