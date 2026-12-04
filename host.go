package component

import (
	"context"

	"github.com/wago-org/component-model/internal/instance"
)

// WithStrictHostImports rejects missing host functions and resources before
// guest code runs. Empty interfaces and resource equality aliases require no
// separate registrations. Without this option, unbound function lowers can
// be instantiated and trap if called.
func WithStrictHostImports() Option { return instance.WithStrictHostImports() }

// This file is what a host implementation outside wazy registers through.
// It is the same surface wazy's own WASI 0.2 implementation uses -- not a
// reduced one -- so any interface WASI can implement, an embedder can.

// HandleTable is one instance's resource handle table. Obtain it with
// WithResourcesHook; use it to mint own<T>/borrow<T> handles that sit nested
// inside a composite result, which the engine's automatic top-level handle
// translation does not reach.
type HandleTable = instance.HandleTable

// WithDeclaredImport registers a synchronous host function using the
// signature declared in the component. For a standalone function import,
// pass its import name as iface and "" as name. Register imported resource
// identities with WithResourceTag.
func WithDeclaredImport(iface, name string, fn HostFunc) Option {
	return instance.WithDeclaredImport(iface, name, fn)
}

// WithDeclaredAsyncImport registers an asynchronously lowered host function
// using its declared signature. Use WithDeclaredImportModes when a component lowers
// the same import in both modes.
func WithDeclaredAsyncImport(iface, name string, fn AsyncHostFunc) Option {
	return instance.WithDeclaredAsyncImport(iface, name, fn)
}

// WithDeclaredImportModes registers both calling conventions of an async
// import using its declared signature. Each canon lower selects its handler.
func WithDeclaredImportModes(iface, name string, syncFn HostFunc, asyncFn AsyncHostFunc) Option {
	return instance.WithDeclaredImportModes(iface, name, syncFn, asyncFn)
}

// WithByteListArguments wraps a host function registration. Direct list<u8>
// arguments from the guest arrive as owned []byte slices instead of []Value.
// Nested lists and other argument types keep their usual representation.
func WithByteListArguments(registration Option) Option {
	return instance.WithByteListArguments(registration)
}

// WithImportCustom registers fn as the host implementation of iface/name
// with a hand-built signature -- the general form of WithImport, and the only
// one that can express a nested composite. Build fd and resolve from a
// TypeTable:
//
//	tbl := component.NewTypeTable()
//	fd := tbl.Func([]component.TypeRef{component.Prim("string")},
//		tbl.Result(tbl.List(component.Prim("string")), component.Prim("u32")))
//	opt := component.WithImportCustom("acme:api/host@1.0.0", "lookup", fn, fd, tbl.Resolver())
//
// Versioned interfaces match compatible package versions. For example, a
// registration for wasi:cli/environment@0.3.0 serves @0.3.2 as well.
func WithImportCustom(iface, name string, fn HostFunc, fd FuncDesc, resolve Resolver) Option {
	return instance.WithImportCustom(iface, name, fn, fd, resolve)
}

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

// WithImportModes registers both calling conventions of a WIT async function.
// A synchronous lower uses syncFn and an async lower uses asyncFn.
func WithImportModes(iface, name string, syncFn HostFunc, asyncFn AsyncHostFunc, fd FuncDesc, resolve Resolver) Option {
	return instance.WithImportModes(iface, name, syncFn, asyncFn, fd, resolve)
}

// WithResourceTag declares that the resource `name`, exported by the imported
// interface `iface`, is the one this host tags as `tag` when minting handles.
//
// Required for any resource-bearing interface: the guest drops handles through
// a canon carrying the component binary's own type index, while the host mints
// them under a tag of its choosing. Without this mapping the two numberings
// disagree and the first drop trips the handle table's cross-type check.
// Resource aliases with an equality bound inherit the referenced tag when
// omitted. If both names are registered, their tags must match.
func WithResourceTag(iface, name string, tag uint32) Option {
	return instance.WithResourceTag(iface, name, tag)
}

// WithResourcesHook registers a callback run once per instantiation, with
// that instance's HandleTable, before any host func executes. This is how a
// host implementation gets the table it needs to mint nested handles.
func WithResourcesHook(hook func(*HandleTable)) Option {
	return instance.WithResourcesHook(hook)
}

// WithHostResourceDtor registers the Go destructor run when the guest drops an
// owned handle of the host resource tagged `tag`.
func WithHostResourceDtor(tag uint32, fn func(ctx context.Context, rep uint32) error) Option {
	return instance.WithHostResourceDtor(tag, fn)
}

// WithHostState attaches an opaque, intentionally shared value to every
// Instance built with this option. Use WithHostStateFactory for mutable state
// that must be isolated per instantiation.
//
// Use a package-private key type, not a bare string, so two independent host
// implementations cannot collide:
//
//	type myHostKey struct{}
//	component.WithHostStateFactory(myHostKey{}, func() any { return newMyHost() })
//	h := inst.HostState(myHostKey{}).(*myHost)
func WithHostState(key, value any) Option {
	return instance.WithHostState(key, value)
}

// WithHostStateFactory creates a fresh value for each instantiation.
func WithHostStateFactory(key any, newState func() any) Option {
	return instance.WithHostStateFactory(key, newState)
}

// WithOptionsFactory creates a fresh, coherent option bundle for each
// instantiation.
func WithOptionsFactory(newOptions func() []Option) Option {
	return instance.WithOptionsFactory(newOptions)
}

// WithInterfaceOptions lazily builds host options for matching imported
// interfaces, including those declared by an embedded component.
func WithInterfaceOptions(prefix string, newOptions func() []Option) Option {
	return instance.WithInterfaceOptions(prefix, newOptions)
}

// WithMatchingInterfaceOptions lazily builds host options for imported
// interface names accepted by matches.
func WithMatchingInterfaceOptions(matches func(string) bool, newOptions func() []Option) Option {
	return instance.WithMatchingInterfaceOptions(matches, newOptions)
}

// InstanceExports is re-exported on Instance itself; see
// instance.Instance.InstanceExports. Listed here so the host-implementation
// surface is documented in one place: it is how a host finds an exported
// interface whose version suffix it does not know in advance.

// HostCall contains the component instance and the lifetime of a host import.
// Use Post to deliver work from another goroutine to an async invocation.
type HostCall = instance.HostCall

// InstanceHostFunc implements a synchronous import that needs its instance,
// for example to create a stream or future.
type InstanceHostFunc = instance.InstanceHostFunc

// WithDeclaredInstanceImport registers a synchronous host function using the
// component's declared signature. HostCall gives the function access to its
// current instance for state, resources, streams, and futures.
func WithDeclaredInstanceImport(iface, name string, fn InstanceHostFunc) Option {
	return instance.WithDeclaredInstanceImport(iface, name, fn)
}

// WithInstanceImport registers a synchronous import with access to the
// current component instance and an explicit signature.
func WithInstanceImport(iface, name string, fn InstanceHostFunc, fd FuncDesc, resolve Resolver) Option {
	return instance.WithInstanceImport(iface, name, fn, fd, resolve)
}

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
