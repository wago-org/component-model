package component

import (
	"context"

	"github.com/wago-org/component-model/internal/instance"
)

// Options combines multiple options into a single Option.
func Options(opts ...Option) Option { return instance.WithOptions(opts...) }

// AllowUnboundImports permits instantiating components with missing host
// imports. By default, missing imports fail closed before guest code runs.
func AllowUnboundImports() Option { return instance.WithAllowUnboundImports() }

// MaxHandles caps the number of live resource, stream, future, and subtask
// handles in one component instance. The default is 4096.
func MaxHandles(max uint32) Option { return instance.WithMaxHandles(max) }

// ValueImport supplies a standalone component value import by name. The linker
// checks its shape against the binary's declared type during instantiation.
func ValueImport(name string, value Value) Option {
	return instance.WithValue(name, value)
}

// CoreModule supplies a core WebAssembly module to a component import.
// For a direct core module import, pass its import name as iface and leave
// name empty. For an interface member, pass the interface and member names.
func CoreModule(iface, name string, wasm []byte) Option {
	return instance.WithCoreModule(iface, name, wasm)
}

// AsyncFunc registers both calling conventions of a WIT async import using
// the signature declared in the component. A synchronous lower uses syncFn
// and an async lower uses asyncFn.
func AsyncFunc(iface, name string, syncFn HostFunc, asyncFn AsyncHostFunc) Option {
	return instance.WithDeclaredImportModes(iface, name, syncFn, asyncFn)
}

// InterfaceBuilder groups host imports belonging to a single WIT interface.
type InterfaceBuilder struct {
	iface string
	opts  []Option
}

// Interface starts a builder for host imports under iface (for example
// "example:host/math@1.0.0"). Call Build to obtain an Option.
func Interface(iface string) *InterfaceBuilder {
	return &InterfaceBuilder{iface: iface}
}

// Func adds a host function member to the interface. See component.Func for
// supported Go function signatures.
func (b *InterfaceBuilder) Func(name string, fn any) *InterfaceBuilder {
	b.opts = append(b.opts, Func(b.iface, name, fn))
	return b
}

// Resource registers an imported resource identity and optional Go destructor.
func (b *InterfaceBuilder) Resource(name string, tag uint32, dtor func(ctx context.Context, rep uint32) error) *InterfaceBuilder {
	b.opts = append(b.opts, WithResourceTag(b.iface, name, tag))
	if dtor != nil {
		b.opts = append(b.opts, WithHostResourceDtor(tag, dtor))
	}
	return b
}

// CoreModule adds a core WebAssembly module member to the interface.
func (b *InterfaceBuilder) CoreModule(name string, wasm []byte) *InterfaceBuilder {
	b.opts = append(b.opts, CoreModule(b.iface, name, wasm))
	return b
}

// Build returns a single Option containing every binding added to the builder.
func (b *InterfaceBuilder) Build() Option {
	return Options(b.opts...)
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
