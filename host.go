package component

import (
	"context"

	"github.com/wago-org/component-model/internal/instance"
)

// Imports collects host bindings (functions, resources, core modules, values)
// for a component, mirroring wago.Imports. Pass it to Compile or WithInstance
// via WithImports (or to wasi via wasi.WithImports).
type Imports struct {
	opts []Option
}

// NewImports returns an empty component import set.
func NewImports() *Imports { return &Imports{} }

// HostFunc binds a Go function to iface/name using the signature declared in
// the component. See WithHostFunc for supported Go function signatures.
func (im *Imports) HostFunc(iface, name string, fn any) *Imports {
	im.opts = append(im.opts, WithHostFunc(iface, name, fn))
	return im
}

// AsyncFunc binds both synchronous and asynchronous lowering handlers for a
// WIT async import using the component's declared signature.
func (im *Imports) AsyncFunc(iface, name string, syncFn HostFunc, asyncFn AsyncHostFunc) *Imports {
	im.opts = append(im.opts, WithAsyncFunc(iface, name, syncFn, asyncFn))
	return im
}

// Resource registers an imported resource identity and optional Go destructor.
func (im *Imports) Resource(iface, name string, tag uint32, dtor func(ctx context.Context, rep uint32) error) *Imports {
	im.opts = append(im.opts, WithResourceTag(iface, name, tag))
	if dtor != nil {
		im.opts = append(im.opts, WithHostResourceDtor(tag, dtor))
	}
	return im
}

// CoreModule binds a core WebAssembly module import. For a direct core module
// import, pass its import name as iface and "" as name.
func (im *Imports) CoreModule(iface, name string, wasm []byte) *Imports {
	im.opts = append(im.opts, WithCoreModule(iface, name, wasm))
	return im
}

// Value binds a standalone component value import by name.
func (im *Imports) Value(name string, value Value) *Imports {
	im.opts = append(im.opts, WithValue(name, value))
	return im
}

// Add appends raw component options to this import set.
func (im *Imports) Add(opts ...Option) *Imports {
	im.opts = append(im.opts, opts...)
	return im
}

// Interface returns a scoped view for registering multiple members under the
// same WIT interface name.
func (im *Imports) Interface(iface string) *InterfaceImports {
	return &InterfaceImports{imports: im, iface: iface}
}

// Option returns a single Option containing all bindings currently in im.
func (im *Imports) Option() Option {
	if im == nil {
		return nil
	}
	return WithOptions(im.opts...)
}

// InterfaceImports registers members belonging to one WIT interface on an
// Imports set.
type InterfaceImports struct {
	imports *Imports
	iface   string
}

// HostFunc binds a Go function member on this interface.
func (i *InterfaceImports) HostFunc(name string, fn any) *InterfaceImports {
	i.imports.HostFunc(i.iface, name, fn)
	return i
}

// Resource binds a resource identity and optional destructor on this interface.
func (i *InterfaceImports) Resource(name string, tag uint32, dtor func(ctx context.Context, rep uint32) error) *InterfaceImports {
	i.imports.Resource(i.iface, name, tag, dtor)
	return i
}

// CoreModule binds a core WebAssembly module member on this interface.
func (i *InterfaceImports) CoreModule(name string, wasm []byte) *InterfaceImports {
	i.imports.CoreModule(i.iface, name, wasm)
	return i
}

// WithImports applies all bindings collected in imports.
func WithImports(imports *Imports) Option {
	if imports == nil {
		return nil
	}
	return imports.Option()
}

// WithOptions combines multiple options into a single Option.
func WithOptions(opts ...Option) Option { return instance.WithOptions(opts...) }

// WithAllowUnboundImports permits instantiating components with missing host
// imports. By default, missing imports fail closed before guest code runs.
func WithAllowUnboundImports() Option { return instance.WithAllowUnboundImports() }

// WithMaxHandles caps the number of live resource, stream, future, and subtask
// handles in one component instance. The default is 4096.
func WithMaxHandles(max uint32) Option { return instance.WithMaxHandles(max) }

// WithValue supplies a standalone component value import by name. The linker
// checks its shape against the binary's declared type during instantiation.
func WithValue(name string, value Value) Option {
	return instance.WithValue(name, value)
}

// WithCoreModule supplies a core WebAssembly module to a component import.
// For a direct core module import, pass its import name as iface and leave
// name empty. For an interface member, pass the interface and member names.
func WithCoreModule(iface, name string, wasm []byte) Option {
	return instance.WithCoreModule(iface, name, wasm)
}

// WithAsyncFunc registers both calling conventions of a WIT async import using
// the signature declared in the component. A synchronous lower uses syncFn
// and an async lower uses asyncFn.
func WithAsyncFunc(iface, name string, syncFn HostFunc, asyncFn AsyncHostFunc) Option {
	return instance.WithDeclaredImportModes(iface, name, syncFn, asyncFn)
}

// --- Low-level host-world options (used by WASI and custom WIT hosts) ---

// HandleTable is one instance's resource handle table. Obtain it with
// WithResourcesHook or Instance.Resources to mint own<T>/borrow<T> handles
// nested inside composite results.
type HandleTable = instance.HandleTable

// WithByteListArguments wraps a host function registration so direct list<u8>
// arguments arrive as owned []byte slices instead of []Value.
func WithByteListArguments(registration Option) Option {
	return instance.WithByteListArguments(registration)
}

// WithImportCustom registers fn with a hand-built WIT signature from TypeTable.
func WithImportCustom(iface, name string, fn HostFunc, fd FuncDesc, resolve Resolver) Option {
	return instance.WithImportCustom(iface, name, fn, fd, resolve)
}

// WithImportModes registers both calling conventions of a WIT async function
// with an explicit signature from TypeTable.
func WithImportModes(iface, name string, syncFn HostFunc, asyncFn AsyncHostFunc, fd FuncDesc, resolve Resolver) Option {
	return instance.WithImportModes(iface, name, syncFn, asyncFn, fd, resolve)
}

// WithInstanceImport registers a synchronous import with access to the
// current component instance and an explicit signature.
func WithInstanceImport(iface, name string, fn InstanceHostFunc, fd FuncDesc, resolve Resolver) Option {
	return instance.WithInstanceImport(iface, name, fn, fd, resolve)
}

// WithResourceTag declares that the resource name exported by imported
// interface iface maps to host tag when minting handles.
func WithResourceTag(iface, name string, tag uint32) Option {
	return instance.WithResourceTag(iface, name, tag)
}

// WithResourcesHook registers a callback run once per instantiation with
// that instance's HandleTable before any host func executes.
func WithResourcesHook(hook func(*HandleTable)) Option {
	return instance.WithResourcesHook(hook)
}

// WithHostResourceDtor registers the Go destructor run when the guest drops an
// owned handle of the host resource tagged tag.
func WithHostResourceDtor(tag uint32, fn func(ctx context.Context, rep uint32) error) Option {
	return instance.WithHostResourceDtor(tag, fn)
}

// WithHostState attaches a shared value to every Instance built with this option.
// Use WithHostStateFactory for mutable per-instance state.
func WithHostState(key, value any) Option {
	return instance.WithHostState(key, value)
}

// WithHostStateFactory creates a fresh value for each instantiation.
func WithHostStateFactory(key any, newState func() any) Option {
	return instance.WithHostStateFactory(key, newState)
}

// WithOptionsFactory creates a fresh option bundle for each instantiation.
func WithOptionsFactory(newOptions func() []Option) Option {
	return instance.WithOptionsFactory(newOptions)
}

// WithInterfaceOptions lazily builds host options when the component imports
// an interface with the given prefix.
func WithInterfaceOptions(prefix string, newOptions func() []Option) Option {
	return instance.WithInterfaceOptions(prefix, newOptions)
}

// WithMatchingInterfaceOptions lazily builds host options when the component
// imports an interface accepted by matches.
func WithMatchingInterfaceOptions(matches func(string) bool, newOptions func() []Option) Option {
	return instance.WithMatchingInterfaceOptions(matches, newOptions)
}

// HostCall contains the component instance and lifetime of a host import.
type HostCall = instance.HostCall

// InstanceHostFunc implements a synchronous import that needs its instance.
type InstanceHostFunc = instance.InstanceHostFunc

// StreamReader is the host's readable end of a guest stream.
type StreamReader = instance.StreamReader

// StreamWriter is the host's writable end of a stream.
type StreamWriter = instance.StreamWriter

// FutureReader is the host's readable end of a guest future.
type FutureReader = instance.FutureReader

// FutureWriter is the host's writable end of a future.
type FutureWriter = instance.FutureWriter

// CopyResult is the completion status of a stream or future operation.
type CopyResult = instance.CopyResult

const (
	CopyCompleted = instance.CopyCompleted
	CopyDropped   = instance.CopyDropped
	CopyCancelled = instance.CopyCancelled
)
