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
lift and lower, and executes synchronous and async components (including WASI
0.2 and 0.3). Core-only Wago programs do not link it.

## Install

```sh
go get github.com/wago-org/component-model
```

Or add the plugin to a Wago CLI project:

```sh
wago add github.com/wago-org/component-model
```

## Quick start

Start a `wago.Runtime`, attach a `component.Runtime` to it, compile a `.wasm` component once, and call its exports:

```go
wagoRT := wago.NewRuntime()
defer wagoRT.Close()

rt, err := component.NewRuntime(ctx, wagoRT)
if err != nil {
    return err
}

comp, err := rt.Compile(ctx, wasm)
if err != nil {
    return err
}
defer comp.Close()

sum, err := component.Call[uint32](ctx, comp, "add", uint32(2), uint32(3))
```

- `comp.Call(ctx, export, args...)` creates a fresh instance per call, reuses
  the compiled code, and handles both synchronous and asynchronous exports.
- Use `"interface#member"` for an interface export (e.g. `"example:math/calc@1.0.0#add"`).
- `component.Call[T](ctx, caller, export, args...)` works on both `*Component`
  and `*Instance` and unwraps a single typed result.
- For one-off execution without compiling first, call `rt.Call(ctx, wasm, "add", uint32(2), uint32(3))`.

## Host functions

Register Go functions with `component.NewImports()`, mirroring `wago.NewImports()`.
The linker reads the WIT signature directly from the component and checks
parameter and return types automatically:

```go
imports := component.NewImports()
imports.HostFunc("example:host/math@1.0.0", "increment", func(v uint32) uint32 {
    return v + 1
})
imports.HostFunc("example:host/log@1.0.0", "write", func(ctx context.Context, msg string) error {
    fmt.Println(msg)
    return nil
})

comp, err := rt.Compile(ctx, wasm, component.WithImports(imports))
```

`HostFunc` (and the single-function option `component.WithHostFunc`) accepts:
- Ordinary Go functions with optional leading `context.Context`, any number of
  supported parameters (`bool`, `int8`..`int64`, `uint8`..`uint64`, `float32`,
  `float64`, `component.Char`, `string`, `[]byte`), and `()`, `error`, `R`, or
  `(R, error)` returns.
- Raw `component.HostFunc`, `component.InstanceHostFunc`, or `component.AsyncHostFunc`.
- Standalone function imports by passing `""` as the member name.

Group multiple members of an interface with `imports.Interface`:

```go
imports := component.NewImports()
imports.Interface("example:host/math@1.0.0").
    HostFunc("add", func(a, b uint32) uint32 { return a + b }).
    HostFunc("sub", func(a, b uint32) uint32 { return a - b })
```

Missing host imports fail closed before guest code runs. Pass
`component.WithAllowUnboundImports()` only when intentionally instantiating a
component with unused imports.

## Multiple calls on one instance

Use `WithInstance` to make several calls on the same guest state, pass per-call
host imports, or work with returned streams, futures, or resources. The instance
closes automatically when the callback returns:

```go
err = comp.WithInstance(ctx, func(in *component.Instance) error {
    a, err := component.Call[uint32](ctx, in, "step", uint32(1))
    if err != nil {
        return err
    }
    b, err := component.Call[uint32](ctx, in, "step", a)
    if err != nil {
        return err
    }
    fmt.Println(b)
    return nil
})
```

## Limits and security defaults

- **Strict imports by default:** unbound host imports fail before guest code runs.
- **Anti-amplification budget:** Canonical ABI lifts bound materialized host memory (64 MiB per transfer).
- **Handle table limit:** each instance defaults to 4,096 live handles (configurable via `component.WithMaxHandles(n)`).
- **Core instance & memory limits:** configure runtime-wide budgets with `component.WithMaxInstances(n)` and `component.WithMaxMemory(bytes)`:

```go
wagoRT := wago.NewRuntime()
defer wagoRT.Close()

rt, err := component.NewRuntime(ctx, wagoRT,
    component.WithMaxInstances(16),
    component.WithMaxMemory(256 << 20),
)
```

## Inspecting a component

```go
imports := comp.Imports()               // top-level imports
members := comp.ImportMembers("host")   // members of an imported interface
exports := comp.Exports()               // top-level export names
ifaces  := comp.InterfaceExports()      // exported WIT interfaces
```

## Advanced / Plugin Contract

Wago plugins consume `component.Contract` via `plugin.Require(reg, component.Contract)`
and call `Service.WithInstance`. Low-level WIT world authors (such as
[`github.com/wago-org/wasi`](https://github.com/wago-org/wasi)) can use
`TypeTable`, `WithImportCustom`, `WithResourceTag`, `WithHostResourceDtor`,
`WithResourcesHook`, `ValueImport`, and `CoreModule`.

## Test

```sh
go test ./...
go test -race ./...
go vet ./...
```

## License

Apache-2.0. See [NOTICE](./NOTICE) for provenance.
