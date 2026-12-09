package instance

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
)

// This file is the engine-side surface an OUT-OF-TREE host implementation
// registers through -- the same surface wazy's own WASI 0.2 implementation
// uses. Everything here was previously unexported and reachable only from
// inside this package; a host living in another module needs all of it, so
// each is a thin exported form of the internal original rather than a
// parallel path. The component package re-exports these.

// HandleTable is one component instance's resource handle table: the thing
// that maps a guest-visible handle to the host representation behind it.
// A host func that mints an own<T>/borrow<T> nested inside a composite
// result must do so through this table (the engine translates only
// top-level handles automatically), which is what WithResourcesHook exists
// to hand over.
type HandleTable = handleTable

// WithDeclaredImport registers a host function using its component signature.
func WithDeclaredImport(iface, name string, fn HostFunc) Option {
	return func(c *config) {
		c.registerImport(iface, name, &hostImport{fn: fn, declared: true})
	}
}

// WithDeclaredAsyncImport registers an async host function using its
// component signature.
func WithDeclaredAsyncImport(iface, name string, fn AsyncHostFunc) Option {
	return func(c *config) {
		c.registerImport(iface, name, &hostImport{asyncFn: fn, declared: true})
	}
}

// WithDeclaredImportModes uses the component signature for both handlers.
func WithDeclaredImportModes(iface, name string, syncFn HostFunc, asyncFn AsyncHostFunc) Option {
	return func(c *config) {
		c.registerImport(iface, name, &hostImport{fn: syncFn, asyncFn: asyncFn, declared: true})
	}
}

// WithStrictHostImports requires the component's host bindings before linking.
// This is the default; use WithAllowUnboundImports to opt out.
func WithStrictHostImports() Option {
	return func(c *config) { c.strictHostImports = true }
}

// WithAllowUnboundImports permits instantiating components with unbound host
// imports. Unbound lowers trap only if the guest calls them.
func WithAllowUnboundImports() Option {
	return func(c *config) { c.strictHostImports = false }
}

// WithMaxHandles caps the number of live resource, stream, future, and subtask
// handles in one component instance. Zero prevents handle allocation.
func WithMaxHandles(max uint32) Option {
	return func(c *config) {
		if max > maxHandleTableEntries {
			if c.registrationErr == nil {
				c.registrationErr = fmt.Errorf("component: handle table limit %d exceeds %d", max, maxHandleTableEntries)
			}
			return
		}
		c.maxHandlesSet = true
		c.maxHandles = max
	}
}

// WithRegistrationError records a host registration error to be reported at
// instantiation time.
func WithRegistrationError(err error) Option {
	if err == nil {
		return nil
	}
	return func(c *config) {
		if c.registrationErr == nil {
			c.registrationErr = err
		}
	}
}

// WithOptions bundles multiple options into a single Option.
func WithOptions(opts ...Option) Option {
	copied := append([]Option(nil), opts...)
	return func(c *config) {
		for _, opt := range copied {
			if opt != nil {
				opt(c)
			}
		}
	}
}

// WithImportCustom registers fn as the host implementation of iface/name
// with a hand-built signature: fd describes the WIT types and resolve maps
// its TypeRefs back to descriptors (both from a TypeTable).
//
// This is the general form of WithImport. WithImport synthesizes a FuncDesc
// from a flat list of types, which cannot express a composite whose children
// are themselves composites; passing the FuncDesc directly can express any
// WIT type, at the cost of building the type table yourself.
func WithImportCustom(iface, name string, fn HostFunc, fd binary.FuncDesc, resolve abi.Resolver) Option {
	return withImportCustom(iface, name, fn, fd, resolve)
}

// WithCoreModule supplies a core WebAssembly module exported by an imported
// component instance. The module is structurally checked before execution.
func WithCoreModule(iface, name string, wasm []byte) Option {
	return withCoreModule(iface, name, wasm)
}

// WithResourceTag declares that the resource named `name`, exported by the
// imported interface `iface`, is the resource this host implementation tags
// as `tag` when it mints handles.
//
// This is not optional for a resource-bearing interface. The guest's own
// generated bindings drop handles through a canon resource.drop carrying the
// component binary's type index, while the host mints them under a
// caller-chosen tag; without this mapping the two numberings disagree and the
// first drop trips the handle table's cross-type check.
func WithResourceTag(iface, name string, tag uint32) Option {
	return withResourceTag(iface, name, tag)
}

// WithResourcesHook registers a callback invoked once per instantiation with
// that instance's HandleTable, before any host func can run. A host
// implementation needs it to mint handles for own<T>/borrow<T> nested inside
// composite results, which the automatic top-level translation does not
// cover.
func WithResourcesHook(hook func(*HandleTable)) Option {
	return withResourcesHook(hook)
}

// WithHostResourceDtor registers the Go destructor run when the guest drops
// an owned handle of the host resource tagged `tag` -- the hook for releasing
// whatever the rep names.
func WithHostResourceDtor(tag uint32, fn func(ctx context.Context, rep uint32) error) Option {
	return withHostResourceDtor(tag, fn)
}

// WithHostState attaches an opaque, intentionally shared value to every
// Instance built with this option. Use WithHostStateFactory for mutable state
// that must be isolated per instantiation.
//
// key should be a package-private type, not a bare string, so two independent
// host implementations cannot collide.
func WithHostState(key, value any) Option {
	return func(c *config) {
		if c.hostState == nil {
			c.hostState = map[any]any{}
		}
		c.hostState[key] = value
	}
}

// WithHostStateFactory creates and attaches a fresh opaque value each time the
// option is applied by Instantiate or NewHarness.
func WithHostStateFactory(key any, newState func() any) Option {
	if newState == nil {
		return nil
	}
	return func(c *config) {
		if c.hostState == nil {
			c.hostState = map[any]any{}
		}
		c.hostState[key] = newState()
	}
}

// WithOptionsFactory builds a coherent fresh bundle of options per
// instantiation. Stateful hosts can ensure imports, resource hooks,
// destructors, and HostState all close over the same new object.
func WithOptionsFactory(newOptions func() []Option) Option {
	if newOptions == nil {
		return nil
	}
	return func(c *config) {
		for _, opt := range newOptions() {
			if opt != nil {
				opt(c)
			}
		}
	}
}

type interfaceOptionFactory struct {
	matches func(string) bool
	options func() []Option
}

// WithInterfaceOptions creates a bundle when the component or one of its
// embedded components imports an interface with the given name prefix.
func WithInterfaceOptions(prefix string, newOptions func() []Option) Option {
	return WithMatchingInterfaceOptions(func(name string) bool { return strings.HasPrefix(name, prefix) }, newOptions)
}

func WithMatchingInterfaceOptions(matches func(string) bool, newOptions func() []Option) Option {
	if matches == nil || newOptions == nil {
		return nil
	}
	return func(c *config) {
		c.interfaceOptions = append(c.interfaceOptions, interfaceOptionFactory{matches, newOptions})
	}
}

func (c *config) applyInterfaceOptions(comp *binary.Component, importNames []string) {
	for i := 0; i < len(c.interfaceOptions); i++ {
		gate := c.interfaceOptions[i]
		var matched bool
		if importNames != nil {
			matched = slices.ContainsFunc(importNames, gate.matches)
		} else {
			matched = importsMatchingInterface(comp, gate.matches)
		}
		if matched {
			for _, opt := range gate.options() {
				if opt != nil {
					opt(c)
				}
			}
		}
	}
}

// appendInterfaceImportNames preserves the declaration walk and short-circuit
// order used by importsMatchingInterface for each independent predicate.
func appendInterfaceImportNames(names []string, comp *binary.Component) []string {
	for _, imported := range comp.Imports {
		if imported.ExternType == 0x05 {
			names = append(names, imported.Name)
			if imported.Implements != "" {
				names = append(names, imported.Implements)
			}
		}
	}
	for _, nested := range comp.NestedComponents {
		names = appendInterfaceImportNames(names, nested)
	}
	return names
}

func importsMatchingInterface(comp *binary.Component, matches func(string) bool) bool {
	for _, im := range comp.Imports {
		if im.ExternType != 0x05 {
			continue
		}
		if matches(im.Name) || im.Implements != "" && matches(im.Implements) {
			return true
		}
	}
	for _, sub := range comp.NestedComponents {
		if importsMatchingInterface(sub, matches) {
			return true
		}
	}
	return false
}

// HostState returns the value registered under key by WithHostState, or nil.
func (in *Instance) HostState(key any) any {
	if in.hostState == nil {
		return nil
	}
	return in.hostState[key]
}

// InstanceExports returns the names of the interfaces this component
// instance exports, as they appear in the binary (version suffix included).
//
// A host implementation needs this to find an export whose exact versioned
// name it cannot know in advance: a component exporting
// wasi:http/incoming-handler@0.2.3 and one exporting @0.2.0 are the same
// interface to a host that wants to drive it. The caller matches on the
// versionless prefix and uses the full name it finds here to Call.
func (in *Instance) InstanceExports() []string {
	out := make([]string, 0, len(in.instanceExports))
	for name := range in.instanceExports {
		out = append(out, name)
	}
	return out
}

// FunctionExports returns the names accepted by Invoke in lexical order.
// Members of exported instances use qualified names such as "api#math#add".
func (in *Instance) FunctionExports() []string {
	names := make([]string, 0, len(in.exports))
	for name := range in.exports {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Resources returns this instance's handle table.
//
// WithResourcesHook covers the registration-time need (a host func minting a
// handle nested in a result). This covers the other direction: a host that
// DRIVES an exported interface must mint the own<T>/borrow<T> handles it
// passes in, and only has the Instance to work from -- which is exactly what
// wasi:http's server side does to hand the guest an incoming-request.
func (in *Instance) Resources() *HandleTable { return in.resources }

// Harness builds a host implementation's registered funcs without
// instantiating a component, so they can be called directly. It backs the
// public component/componenttest package -- see that package's doc for why
// this exists.
type Harness struct {
	cfg       *config
	resources *handleTable
}

// NewHarness applies opts and runs the resource hooks, exactly as
// Instantiate would before any host func executes.
func NewHarness(opts []Option) *Harness {
	c := newConfig(opts)
	res := newHandleTable()
	res.setResourceNames(c.resourceTags)
	runResourceHooks(c, res)
	return &Harness{cfg: c, resources: res}
}

// Func returns the HostFunc registered for iface/name, or nil. iface is
// matched by its Component Model compatibility version, matching registration.
func (h *Harness) Func(iface, name string) HostFunc {
	hi, ok := h.cfg.imports[mkImportKey(iface, name)]
	if !ok {
		return nil
	}
	return hi.fn
}

// Resources returns the handle table the hooks were given -- the same one a
// real instantiation would hand out, so handles minted by a host func under
// test can be resolved here.
func (h *Harness) Resources() *HandleTable { return h.resources }

// Registered returns every import these options registered, as
// interface name -> func names. Interface names use their normalized Component
// Model compatibility version, matching how registration keys them.
func (h *Harness) Registered() map[string][]string {
	out := map[string][]string{}
	for key := range h.cfg.imports {
		out[key.iface] = append(out[key.iface], key.name)
	}
	return out
}
