// Package component runs WebAssembly Component Model binaries through Wago.
//
// Embedders create a *wago.Runtime, attach a component.Runtime to it, compile
// a Component once, and call its exports or open scoped instances with host
// functions:
//
//	wagoRT := wago.NewRuntime()
//	defer wagoRT.Close()
//
//	rt, err := component.NewRuntime(ctx, wagoRT)
//	if err != nil {
//		return err
//	}
//
//	imports := component.NewImports()
//	imports.HostFunc("example:host/math@1.0.0", "add", func(a, b uint32) uint32 {
//		return a + b
//	})
//
//	comp, err := rt.Compile(ctx, wasm, component.WithImports(imports))
//	if err != nil {
//		return err
//	}
//	defer comp.Close()
//
//	sum, err := component.Call[uint32](ctx, comp, "add", uint32(2), uint32(3))
//
// Wago plugins that consume Component Model execution through the reviewed
// plugin graph declare Contract in their PluginDefinition and lease Service
// through plugin.Require.
package component

import (
	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/instance"
)

// Instance is a live component instance. It is valid only during the
// WithInstance callback that supplied it.
type Instance = instance.Instance

// PendingCall is a live CallAsync invocation, suspended awaiting external
// import completions. See Instance.CallAsync.
type PendingCall = instance.PendingCall

// Option configures one component compilation or instantiation.
type Option = instance.Option

// CompileCache amortizes component decoding and embedded core-module
// compilation across repeated Service.WithInstance calls. A cache belongs to
// one loaded Component Model provider and must be closed before that runtime.
// Embedders using Runtime.Compile do not need to manage a CompileCache.
type CompileCache = instance.CompileCache

// WithCompileCache reuses cache across component instantiations. A compiled
// Component always uses the cache it owns.
func WithCompileCache(cache *CompileCache) Option { return instance.WithCompileCache(cache) }

// NewCompileCache returns an empty compile cache. Close it before closing the
// Wago runtime that loaded the Component Model provider.
func NewCompileCache() *CompileCache { return instance.NewCompileCache() }

// Value is a component-level call value matching the Canonical ABI lifting of
// a WIT type.
type Value = abi.Value

// HostFunc implements a synchronous component import using raw ABI values.
type HostFunc = instance.HostFunc

// AsyncHostFunc implements an async-lowered component import.
type AsyncHostFunc = instance.AsyncHostFunc

// AsyncCall is the completion handle supplied to an AsyncHostFunc.
type AsyncCall = instance.AsyncCall
