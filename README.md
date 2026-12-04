<div align="center">
  <h1><code>component-model</code></h1>
  <p>WebAssembly Component Model execution and Canonical ABI linking for Wago.</p>
</div>

<p align="center">
  <a href="https://github.com/wago-org/component-model/actions/workflows/ci.yml"><img src="https://github.com/wago-org/component-model/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/go-%3E%3D1.22-00ADD8.svg" alt="Go >= 1.22"></a>
</p>

`component-model` is Wago's optional Component Model runtime. It decodes
components, links their embedded core-module graph, implements Canonical ABI
lift and lower, and exposes typed component exports and host imports. Core-only
Wago programs do not link it.

The plugin ID is `github.com/wago-org/component-model`. It provides the typed
`github.com/wago-org/component-model/runtime` contract at major version 1.
There is no global registration or ambient runtime lookup.

The runtime executes synchronous and async components, including WASI 0.2
and 0.3 commands. It supports nested composition, strings and composite WIT
values, resources, typed host imports, futures, and streams. WASI policy stays in the
separate [`github.com/wago-org/wasi`](https://github.com/wago-org/wasi) plugin.

## Install

Add the plugin to a Wago project:

```sh
wago add github.com/wago-org/component-model
```

For Go development against its public types:

```sh
go get github.com/wago-org/component-model
```

The Wago installer resolves the full dependency and contract graph, then asks
the user to review the plugin's four authorities. The accepted versions,
definition digest, grants, scopes, and contract bindings live in
`wago-lock.json`.

Generated runtimes call `register.Providers()` explicitly. Importing the
package does not mutate a process-global registry:

```go
providers := component_register.Providers()
```

## Embed components in Go

Save this component as `add.wat`.

```wat
(component
  (core module $math
    (func (export "add") (param i32 i32) (result i32)
      local.get 0
      local.get 1
      i32.add))
  (core instance $math (instantiate $math))
  (func (export "add") (param "a" u32) (param "b" u32) (result u32)
    (canon lift (core func $math "add"))))
```

```sh
wasm-tools parse add.wat -o add.wasm
```

Read `add.wasm` and reuse the runtime across calls.

```go
rt, err := component.NewRuntime(ctx)
if err != nil {
    return err
}
defer rt.Close()

results, err := rt.Call(ctx, wasm, "add", uint32(2), uint32(3))
```

The result is `[]component.Value{uint32(5)}`. To check and unwrap a single
result, use `component.OneResult[uint32](rt.Call(ctx, wasm, "add", uint32(2), uint32(3)))`.
To call an export inside an
interface, pass its qualified name, such as `example:math/calculator@1.0.0#add`.
For a nested instance export, include each name in order, such as
`api#calculator#add`.

For repeated runs of the same binary, prepare it once. Each call gets a fresh
instance and reuses the compiled code.

```go
adder, err := rt.Prepare(ctx, wasm)
if err != nil {
    return err
}
defer adder.Close()

repeatedResults, err := adder.Call(ctx, "add", uint32(2), uint32(3))
```

Pass shared host imports to `Prepare` and supply request-specific imports to
`CallWithOptions`. For example, if `prepared` imports and re-exports a
standalone `adjust: func(value: s32) -> s32`, each call can bind its own offset.

```go
offset := int32(5)
adjust := component.WithHostFunction("adjust", "", func(_ context.Context, value int32) (int32, error) {
    return value + offset, nil
})
result, err := component.OneResult[int32](
    prepared.CallWithOptions(ctx, "adjust", []component.Value{int32(10)}, adjust),
)
```

The result is `15`.

Use `WithInstance` when several calls or returned handles need to share an instance.
Use `adder.Imports()` to find the names and kinds of its top-level imports
and `adder.ExportNames()` to list its top-level exports. Use
`adder.InterfaceExports()` for the names and WIT identities of exported
interfaces. These methods use metadata already decoded by `Prepare`.
`component.Imports(wasm)` reads import metadata directly from the binary.
Use `adder.ImportMembers("host")` to find names to pass to
`WithDeclaredImport` and `adder.ImportMembers("host#nested")` to inspect
a nested imported instance.

Use `rt.WithInstance` to supply Go host functions, make multiple calls on the
same instance, or share a compile cache across instantiations. The callback
owns the instance for the duration of the call. Inside it, `instance.Invoke`
waits for the result of either a synchronous or an asynchronous export.
Use `in.FunctionExports()` to list the exact names accepted by `Invoke`,
including members of nested interfaces.
To pass the interface and member as separate arguments, use
`in.InvokeExport(ctx, "example:math/calculator@1.0.0", "add", uint32(2), uint32(3))`.

For a WIT import such as `increment: func(value: u32) -> u32`, register a
typed Go callback and pass the returned option to `rt.WithInstance`,
`rt.Prepare`, or `prepared.CallWithOptions`.

```go
increment := component.WithHostFunction("host", "increment", func(_ context.Context, value uint32) (uint32, error) {
    return value + 1, nil
})
```

Use `WithHostProcedure` for a callback that returns only an `error`.
Use the `0` or `2` suffix for callbacks with zero or two parameters. For
example, bind a WIT `write: func(channel: u32, data: list<u8>)` import to Go.

```go
write := component.WithHostProcedure2("host", "write", func(ctx context.Context, channel uint32, data []byte) error {
    return writeToChannel(ctx, channel, data)
})
```

The linker checks the parameters and result against the WIT declaration.
Typed callbacks accept booleans, fixed-width numbers, strings, `component.Char`
for WIT `char`, and `[]byte` for `list<u8>`. Pass and receive `rune` values for
`char` when calling component exports, for example with `component.OneResult[rune]`.
Use `WithDeclaredImport` with `[]component.Value` for other
signatures. For a standalone function import, pass its import name and `""`.
If the component re-exports the function as `api#increment`, call it using
that exported name.

`WithHostFunction` and `WithHostProcedure` also handle `async func` imports.
The callback may run concurrently and must honor context cancellation. Use
`WithDeclaredAsyncImport` to manage completion directly. Call an async export
with `instance.Invoke` to wait for the result or `instance.CallAsync` to get a
pending call you can await or cancel. Use a separate context for `Await` when
you need a wait timeout and plan to resume waiting later.

An export returns stream and future handles as `uint32` values. Inside
`WithInstance`, pass a stream handle to `in.TakeStream` and read from the
returned reader with `Read` or `ReadBytes`. Pass a future handle to
`in.TakeFuture` and call `Get` on its reader. Each take transfers the handle
to Go. Close the reader before the instance callback returns.

A component start runs in declaration order alongside core and nested
instantiations. To supply a standalone value import, pass an option such
as `component.WithValue("input", uint32(41))` to `WithInstance`. Inside the
callback, read an exported result with `value, ok := in.ExportedValue("output")`.
A start can also pass its result to a later nested component. A start failure
stops instantiation and returns an error to `WithInstance`. See the
[value import and export](testdata/component-start-value.wat) and
[nested initialization](testdata/nested-start-value.wat) examples.
Use `(alias export $child "output" (value $result))` to take a
[child's exported value](testdata/component-start-value-alias.wat) in the parent.

For an embedded runtime with custom limits, call
`component.NewRuntimeWithLimits(ctx, component.CoreLimits{Instances: 16, MemoryBytes: 8 << 30})`.
The byte limit covers the combined declared maximum linear memory of live core
instances. The runtime reserves the module's maximum possible memory when a
module declares no maximum.

Native Component Model hosts are tested with TinyGo 0.45.0. Build with the
threads scheduler and conservative GC.

```sh
tinygo build -scheduler=threads -gc=conservative .
```

Use `TypeTable.Map` and `TypeTable.FixedList` to describe WIT maps and
fixed-length lists in host signatures. Map values are ordered pairs,
represented as `[]component.Value` with a two-element `[]component.Value` for
each entry. Fixed-list values are `[]component.Value` with exactly the declared
length.

## Consume the service from another plugin

A component-world plugin declares both its package dependency and its contract
dependency. The package edge selects and versions the implementation. The
contract edge selects the typed API.

```go
var definition = wago.PluginDefinition{
    ID:          "github.com/acme/component-world",
    Name:        "Acme Component World",
    Version:     "0.1.0",
    Description: "Host policy for Acme components.",
    Stability:   wago.Experimental,
    Provenance: wago.PluginProvenance{
        Repository: "https://github.com/acme/component-world",
        License:    "Apache-2.0",
    },
    Requires: []wago.PluginRequirement{
        {ID: component.PluginID, Version: "^0.1.0"},
    },
    Consumes: []wago.ContractRequirement{
        {
            ID:    component.Contract.ID(),
            Major: component.Contract.Major(),
            Mode:  wago.ContractRequired,
        },
    },
}

type worldPlugin struct {
    components *plugin.Ref[component.Service]
}

func (p *worldPlugin) Register(reg *wago.Registrar) error {
    var err error
    p.components, err = plugin.Require(reg, component.Contract)
    return err
}
```

Calls use two nested callbacks. `Ref.With` leases the provider contract, and
`Service.WithInstance` owns one component instance through its callback:

```go
func (p *worldPlugin) run(ctx context.Context, wasm []byte) error {
    return p.components.With(func(components component.Service) error {
        return components.WithInstance(ctx, wasm, func(in *component.Instance) error {
            _, err := in.Call(ctx, "wasi:cli/run@0.2.3#run")
            return err
        })
    })
}
```

`WithInstance` closes the complete component graph before it returns. Do not
retain the service or instance outside its callback. During shutdown Wago
rejects new contract calls, waits for active callbacks and component cleanup,
then revokes the core handles. Consumers can still call the service from their
own `Stop` callback because Wago stops consumers before providers.

## Host imports

This component imports `next` from the host and exposes it through `run`.
Save it as `next.wat` and run `wasm-tools parse next.wat -o next.wasm`.

```wat
(component
  (import "example:host/math@1.0.0" (instance $host
    (export "next" (func (param "value" u32) (result u32)))))
  (alias export $host "next" (func $next))
  (core func $next-core (canon lower (func $next)))
  (core instance $env (export "next" (func $next-core)))
  (core module $body
    (import "env" "next" (func $increment (param i32) (result i32)))
    (func (export "run") (param i32) (result i32)
      local.get 0
      call $increment))
  (core instance $instance (instantiate $body (with "env" (instance $env))))
  (func (export "run") (param "value" u32) (result u32)
    (canon lift (core func $instance "run"))))
```

Read `next.wasm` and register the Go implementation on the runtime from the
previous example. The signature comes from the component.

```go
next := func(_ context.Context, args []component.Value) ([]component.Value, error) {
    return []component.Value{args[0].(uint32) + 1}, nil
}
option := component.WithDeclaredImport("example:host/math@1.0.0", "next", next)
err = rt.WithInstance(ctx, wasm, func(in *component.Instance) error {
    results, err := in.Invoke(ctx, "run", uint32(41))
    if err == nil {
        fmt.Println(results[0]) // 42
    }
    return err
}, option)
```

Pass `component.WithStrictHostImports()` to `WithInstance` to check that host
functions and interface resources are registered before guest code runs.
For a standalone function import, pass the import name as `iface` and `""`
as `name`. For a function in a nested interface, use an interface path such
as `"host#nested"`. If an import declares `implements`, either its import
name or its implemented interface name can start the path.

Use `WithDeclaredAsyncImport` for asynchronously lowered functions. When
the guest lowers the same async import both ways, register its synchronous
and asynchronous callbacks together with `WithDeclaredImportModes`.
A regular Go callback can serve either mode. Wrap it as a
`component.HostFunc` and pass its `Async()` method result as the asynchronous
handler. The callback runs on a goroutine when the export supports deferred host
work, and receives a context that is cancelled if the guest cancels the call.

```go
next := component.HostFunc(func(ctx context.Context, args []component.Value) ([]component.Value, error) {
    if err := ctx.Err(); err != nil {
        return nil, err
    }
    return []component.Value{args[0].(uint32) + 1}, nil
})
option := component.WithDeclaredImportModes("example:host/math@1.0.0", "next", next, next.Async())
```

The [asynchronous WAT example](testdata/host-reexports-async-lower.wat)
shows how to lower an import, wait for it, and cancel a pending call.

Wrap a registration with `component.WithByteListArguments(option)` if its Go
callback wants direct `list<u8>` arguments as `[]byte`. The runtime copies the
bytes out of guest memory, so the callback can keep the slice after it returns.

Use `WithDeclaredInstanceImport` when a synchronous function needs its instance,
for example to read per-instance host state or create a stream. The callback
receives a `component.HostCall` with the context and `Instance` field.

Register imported resource identities with `WithResourceTag` and release
their host values with `WithHostResourceDtor`. A callback with a
`component.HostCall` can mint handles through `call.Instance.Resources()`.
`WithResourcesHook` gives implementations access to the same handle table
before the first callback runs.

In hand-written WAT, declare a shared interface type once and reuse it in a
nested component with `(alias outer 1 $api-type (type $api-type))`. An
interface can declare its own abstract resource with `(sub resource)`.
The [resource forwarding example](testdata/host-reexports-async-resource.wat)
uses that type in a re-exporting component and a sibling that calls the host
function and drops the returned handle. It also shows how to assemble the
same interface inline from individual type and function exports.
To link a standalone function that uses the resource, pass both the
function and the resource type in the instantiate arguments.
To rename a resource in an inline instance, alias the original type and
export that alias with the new name alongside the functions that use it.
[Go host resource example](testdata/host-resource-type-argument.wat) ·
[Guest resources and renamed re-exports](testdata/guest-resource-type-arguments.wat) ·
[Resources in nested interfaces](testdata/guest-resource-package.wat) ·
[Asynchronous record result](testdata/guest-resource-async-record.wat)

To supply an explicit signature, build a `TypeTable` and pass its
`FuncDesc` and `Resolver` to `WithImportCustom`.

Call `in.Resources().SetLimit(max)` to cap live handles in that instance,
including resources, streams, futures, and subtasks. Host functions that mint
handles can use `TryNewOwn` and `TryNewBorrow` to handle allocation failures.

## Core module imports

Components can import and export typed core WebAssembly modules. Register one
with the same interface and export names used by the component:

```go
option := component.WithCoreModule("example:host/modules@1.0.0", "codec", coreWasm)
err := rt.WithInstance(ctx, componentWasm, func(in *component.Instance) error {
    _, err := in.Invoke(ctx, "run")
    return err
}, option)
```

For a [direct core module import](testdata/direct-core-module-import.wat), use
the import name and pass an empty member name.

```go
option := component.WithCoreModule("body", "", coreWasm)
```

The runtime owns a copy of `coreWasm` and validates its imports and exports
against the declared module type before compiling the supplied module.
Duplicate or missing registrations fail instantiation.

An exported module can be connected to another component without decoding or
rewriting it:

```go
module, ok := provider.CoreModule("codec")
if !ok {
    return errors.New("component did not export codec")
}
option := component.WithCoreModule("example:host/modules@1.0.0", "codec", module)
```

`CoreModule` returns an owned copy, so the provider instance may close before
the consumer is instantiated. Interface names use the same compatibility
version matching as host function registrations.

## Compile cache

`CompileCache` reuses component decoding and embedded core-module compilation
across repeated calls:

```go
cache := component.NewCompileCache()
defer cache.Close(context.Background())

err := components.WithInstance(
    ctx,
    wasm,
    useInstance,
    component.WithCompileCache(cache),
)
```

A cache belongs to one loaded Component Model provider. Close every instance
callback first, then close the cache, then close the Wago runtime.

## Authorities

The provider asks for four required authorities:

| Authority | Why it is needed |
| --- | --- |
| `core.module.compile` | Compile core Wasm modules embedded in a component. |
| `core.instance.instantiate` | Instantiate and own the core-module graph, within reviewed positive instance and memory limits. |
| `core.funcref.create` | Build typed host references for Canonical ABI bridges. |
| `host.caller.identify` | Observe cancellation and deadlines of the active synchronous host call. |

These handles do not expose plugin registration, runtime policy, hooks, or
arbitrary runtime lifecycle control. A user may narrow the requested positive
instantiation limits. The published request allows 64 live core instances and
20 GiB of aggregate declared maximum memory across them. Memoryless linker
shims consume an instance slot but no memory budget. Components or concurrent
callbacks that exceed either reviewed limit fail closed. The plugin has no
configuration fields and rejects unknown configuration.

This authority model is an API boundary, not a sandbox for untrusted Go code.
Audit every plugin source and pin the exact release compiled into a host.

## Public surface

- `Service.WithInstance` scopes component execution and cleanup.
- `Instance.Call` and `Instance.CallExport` invoke typed component exports.
- `WithImport`, `WithImportCustom`, and `WithAsyncImport` define host imports.
- `TypeTable` and the descriptor types express WIT signatures.
- Resource options bind checked host resource tags, handles, and destructors.
- `CompileCache` reuses decode and JIT work for one provider lifetime.

Malformed component encodings, invalid type relationships, out-of-bounds
memory access, bad resource ownership transfers, missing imports, and
unsupported behavior return errors or named guest traps.

The provider supports Wago on `linux/amd64`, `linux/arm64`, `darwin/amd64`,
`darwin/arm64`, `windows/amd64`, and `windows/arm64`. Component graphs that
require a Core WebAssembly feature unavailable on the selected Wago backend
fail closed during compilation.

## Test

```sh
go test ./...
go test -race ./...
go vet ./...
```

The repository includes component decoder, Canonical ABI, composition,
resource, async, malformed-input, contract graph, strict-config, and shutdown
revocation tests. Test fixtures are checked in; `wasm-tools` is not required.

## License

Apache-2.0. See [NOTICE](./NOTICE) for provenance.
