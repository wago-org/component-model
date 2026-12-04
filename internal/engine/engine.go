// Package engine adapts Wago's core WebAssembly runtime to the small runtime
// surface needed by the Component Model linker. Keeping this boundary private
// prevents component code from bypassing Runtime policy and lifecycle checks.
package engine

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	goruntime "runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wago-org/component-model/internal/engine/expctxkeys"
	core "github.com/wago-org/wago"
)

type ValueType = byte

// activeCallerKey carries the exact core module parked in a component host
// callback. Canonical lowering can synchronously call a guest realloc function;
// retaining this identity lets that call use Wago's isolated re-entry path when
// realloc belongs to a module already active in the same component call.
type activeCallerKey struct{}

const (
	ValueTypeI32 ValueType = 0x7f
	ValueTypeI64 ValueType = 0x7e
	ValueTypeF32 ValueType = 0x7d
	ValueTypeF64 ValueType = 0x7c
)

func EncodeU32(v uint32) uint64 { return uint64(v) }
func DecodeU32(v uint64) uint32 { return uint32(v) }

func valueTypeName(v ValueType) string {
	switch v {
	case ValueTypeI32:
		return "i32"
	case ValueTypeI64:
		return "i64"
	case ValueTypeF32:
		return "f32"
	case ValueTypeF64:
		return "f64"
	default:
		return fmt.Sprintf("%#x", v)
	}
}

func ExternTypeName(v byte) string {
	switch v {
	case 0:
		return "func"
	case 1:
		return "table"
	case 2:
		return "memory"
	case 3:
		return "global"
	case 4:
		return "tag"
	default:
		return fmt.Sprintf("%#x", v)
	}
}

type FunctionDefinition interface {
	ParamTypes() []ValueType
	ResultTypes() []ValueType
}

type functionDefinition struct{ params, results []ValueType }

func (d functionDefinition) ParamTypes() []ValueType  { return append([]ValueType(nil), d.params...) }
func (d functionDefinition) ResultTypes() []ValueType { return append([]ValueType(nil), d.results...) }

// RequireFunctionSignature checks a bound function without copying the
// runtime's signatures. The expected kinds use canonical core type names.
func RequireFunctionSignature(def FunctionDefinition, params, results []string) error {
	matches := func(actual []ValueType, expected []string) bool {
		if len(actual) != len(expected) {
			return false
		}
		for i, t := range actual {
			if valueTypeName(t) != expected[i] {
				return false
			}
		}
		return true
	}
	var actualParams, actualResults []ValueType
	if native, ok := def.(functionDefinition); ok {
		actualParams, actualResults = native.params, native.results
	} else {
		actualParams, actualResults = def.ParamTypes(), def.ResultTypes()
	}
	if matches(actualParams, params) && matches(actualResults, results) {
		return nil
	}
	names := func(types []ValueType) []string {
		out := make([]string, len(types))
		for i, t := range types {
			out[i] = valueTypeName(t)
		}
		return out
	}
	return fmt.Errorf("has signature %v -> %v, want %v -> %v", names(actualParams), names(actualResults), params, results)
}

type Function interface {
	Definition() FunctionDefinition
	Call(context.Context, ...uint64) ([]uint64, error)
	CallWithStack(context.Context, []uint64) error
}

type Memory interface {
	Bytes() ([]byte, bool)
}

type Global interface {
	Type() ValueType
	Get() uint64
}

// Tag is an identity-bearing core exception tag and its structural payload
// signature. Re-exporting it must preserve the exact handle.
type Tag struct {
	tag    *core.Tag
	params []ValueType
}

func (t *Tag) ParamTypes() []ValueType {
	if t == nil {
		return nil
	}
	return append([]ValueType(nil), t.params...)
}

type MutableGlobal interface {
	Global
	Set(uint64)
}

type Module interface {
	Name() string
	Memory() Memory
	ExportedFunction(string) Function
	ExportedFunctionDefinitions() map[string]FunctionDefinition
	ExportedMemory(string) Memory
	ExportedGlobal(string) Global
	Close(context.Context) error
}

type GoModuleFunction interface {
	Call(context.Context, Module, []uint64)
}

type GoModuleFunc func(context.Context, Module, []uint64)

func (f GoModuleFunc) Call(ctx context.Context, m Module, stack []uint64) { f(ctx, m, stack) }

// GoStackFunc uses the invocation context and core stack. Any guest memory
// it accesses is fixed by its binding, so synthetic modules can forward it.
type GoStackFunc func(context.Context, []uint64)

func (f GoStackFunc) Call(ctx context.Context, _ Module, stack []uint64) {
	f(ctx, stack)
}

// GoVoidFunc is a no-argument core builtin that does not read the calling
// module's memory or context.
type GoVoidFunc func() error

func (f GoVoidFunc) Call(context.Context, Module, []uint64) {
	if err := f(); err != nil {
		panic(err)
	}
}

// GoI32UnaryFunc is an i32-to-i32 builtin that needs no caller context or memory.
type GoI32UnaryFunc func(uint32) (uint32, error)

func (f GoI32UnaryFunc) Call(_ context.Context, _ Module, stack []uint64) {
	result, err := f(DecodeU32(stack[0]))
	if err != nil {
		panic(err)
	}
	stack[0] = EncodeU32(result)
}

// GoI32ConsumerFunc takes one i32, needs the invocation context, and returns
// no core value. The stack adapter remains available for generic callers.
type GoI32ConsumerFunc func(context.Context, uint32) error

func (f GoI32ConsumerFunc) Call(ctx context.Context, _ Module, stack []uint64) {
	if err := f(ctx, DecodeU32(stack[0])); err != nil {
		panic(err)
	}
}

func (f GoI32ConsumerFunc) capturePanic(ctx context.Context, arg uint32) (fault any) {
	defer func() {
		if raised := recover(); raised != nil {
			fault = raised
		}
	}()
	return f(ctx, arg)
}

// FlatIntegerDelegateFunc is a canonical adapter that does not read a calling
// module's memory. A synthetic core instance may forward its host binding.
type FlatIntegerDelegateFunc GoModuleFunc

func (f FlatIntegerDelegateFunc) Call(ctx context.Context, m Module, stack []uint64) {
	f(ctx, m, stack)
}

type ImportResolver func(name string) Module

func WithImportResolver(ctx context.Context, resolver ImportResolver) context.Context {
	return context.WithValue(ctx, expctxkeys.ImportResolverKey{}, resolver)
}
func resolverFromContext(ctx context.Context) ImportResolver {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(expctxkeys.ImportResolverKey{}).(ImportResolver)
	return r
}

type ModuleConfig struct {
	name        string
	passthrough bool
}

func NewModuleConfig() ModuleConfig                              { return ModuleConfig{} }
func (c ModuleConfig) WithName(name string) ModuleConfig         { c.name = name; return c }
func (c ModuleConfig) WithStartFunctions(...string) ModuleConfig { return c }

func (c ModuleConfig) WithPassthroughImports() ModuleConfig {
	c.passthrough = true
	return c
}

type CompiledModule interface {
	FunctionImports() []CoreFuncImport
	Close(context.Context) error
}

func cleanupContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return context.WithoutCancel(ctx)
}

type Runtime interface {
	InstantiateWithConfig(context.Context, []byte, ModuleConfig) (Module, error)
	// CompileModule may retain source if owned is true. The source must remain immutable.
	CompileModule(ctx context.Context, source []byte, owned bool) (CompiledModule, error)
	InstantiateModule(context.Context, CompiledModule, ModuleConfig) (Module, error)
	NewHostModuleBuilder(string) HostModuleBuilder
}

type CoreFuncImport struct {
	Module, Name    string
	Params, Results []ValueType
}

type coreImportIdentity struct{ module, name string }

type runtimeAdapter struct {
	compiler     *core.CoreModuleCompiler
	instantiator *core.CoreInstanceInstantiator
	funcrefs     *core.CoreFuncRefFactory
	callers      *core.CallerResolver
}

func Wrap(compiler *core.CoreModuleCompiler, instantiator *core.CoreInstanceInstantiator, funcrefs *core.CoreFuncRefFactory, callers *core.CallerResolver) Runtime {
	return &runtimeAdapter{compiler: compiler, instantiator: instantiator, funcrefs: funcrefs, callers: callers}
}

// hostContextSource keeps link-time values separate from the active invocation.
// It is shared by a module's import bridges, rather than copied on every call.
type hostContextSource struct {
	values  context.Context
	callers *core.CallerResolver
}

// hostCallContext resolves the scoped invocation only if an import queries
// cancellation. Imports that only use values do not allocate Wago's invocation
// state. Once also makes concurrent Context method calls safe.
type hostCallContext struct {
	source *hostContextSource
	caller core.Caller
	once   sync.Once
	active context.Context
	ended  atomic.Bool
}

var expiredHostContext = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

func (c *hostCallContext) invocation() context.Context {
	c.once.Do(func() {
		ctx, err := c.source.callers.InvocationContext(c.caller)
		if err != nil {
			// A first query after callback exit must not revive the old context.
			ctx = expiredHostContext
		}
		c.active = ctx
	})
	return c.active
}

func (c *hostCallContext) Deadline() (time.Time, bool) { return c.invocation().Deadline() }
func (c *hostCallContext) Done() <-chan struct{}       { return c.invocation().Done() }
func (c *hostCallContext) Err() error                  { return c.invocation().Err() }
func (c *hostCallContext) AfterFunc(fn func()) func() bool {
	return c.AfterInvocationCancel(fn)
}

// AfterInvocationCancel implements context.AfterFunc's scheduling and stop
// contract. The Wago invocation can register directly on its private signal.
func (c *hostCallContext) AfterInvocationCancel(fn func()) func() bool {
	ctx := c.invocation()
	if registrar, ok := ctx.(interface{ AfterFunc(func()) func() bool }); ok {
		return registrar.AfterFunc(fn)
	}
	return context.AfterFunc(ctx, fn)
}

func (c *hostCallContext) Value(key any) any {
	if _, ok := key.(activeCallerKey); ok {
		if c.ended.Load() {
			return nil
		}
		return c.caller
	}
	return c.source.values.Value(key)
}

// SynchronousReentryContext keeps the callback capability and values, while
// avoiding a cancellation watcher when the active invocation has no cancellation
// signal. The synchronous nested call always returns before its callback ends.
func SynchronousReentryContext(ctx context.Context) context.Context {
	callback, ok := ctx.(*hostCallContext)
	if !ok {
		return ctx
	}
	resolver, ok := any(callback.source.callers).(interface {
		InvocationMayCancel(core.HostModule) (bool, error)
	})
	if ok {
		cancellable, err := resolver.InvocationMayCancel(callback.caller)
		if err == nil && !cancellable {
			return context.WithoutCancel(ctx)
		}
	}
	return ctx
}

type SameInvocationReentryScope struct {
	scope *core.SameInvocationReentryScope
}

func NewSameInvocationReentryScope() *SameInvocationReentryScope {
	return &SameInvocationReentryScope{scope: core.NewSameInvocationReentryScope()}
}

func (s *SameInvocationReentryScope) Context(ctx context.Context) context.Context {
	return s.scope.Context(ctx)
}

func (s *SameInvocationReentryScope) Close() { s.scope.Close() }

// WithCaller keeps a callback's native re-entry capability while it is live
// and uses the invocation's lifetime for work that can outlive the callback.
func WithCaller(invocation, callback context.Context) context.Context {
	return withCaller(invocation, callback, false)
}

func withCaller(invocation, callback context.Context, parked bool) context.Context {
	root := invocation
	if inherited, ok := invocation.Value(resumableInvocationKey{}).(context.Context); ok {
		root = inherited
	}
	return resumableHostContext{Context: invocation, callback: callback, root: root, parked: parked}
}

// ResumableContext snapshots a host callback's owning wasm invocation while
// the callback is still live. Async component work can retain the result after
// the callback returns: cancellation continues to follow the invocation, while
// the native re-entry capability remains available only until callback exit.
func ResumableContext(ctx context.Context) context.Context {
	if callback, ok := ctx.(*hostCallContext); ok {
		// A component task may remain parked after the host-facing core
		// invocation returns and be resumed by a later call. Retain its values,
		// but not that completed invocation's cancellation signal.
		return WithCaller(context.WithoutCancel(callback.invocation()), callback)
	}
	return ctx
}

// WithoutCaller retains invocation values while dropping the callback-scoped
// re-entry capability, including when the callback has other context wrappers.
func WithoutCaller(ctx context.Context) context.Context {
	if root, ok := ctx.Value(resumableInvocationKey{}).(context.Context); ok {
		ctx = root
	} else if callback, ok := ctx.(*hostCallContext); ok {
		ctx = context.WithoutCancel(callback.invocation())
	}
	if ctx.Value(activeCallerKey{}) == nil {
		return ctx
	}
	return withoutCallerContext{ctx}
}

// WithParkedCaller borrows the live callback of a parked native call to
// enter another function on the same owner. Callers keep that callback
// parked until the new activation returns or suspends.
func WithParkedCaller(ctx, parked context.Context, fn Function) (context.Context, bool) {
	if parked == nil {
		return ctx, false
	}
	var matches func(core.HostModule) bool
	switch f := fn.(type) {
	case *tableWasmFunction:
		matches = f.ref.HasParkedCaller
	case *wasmFunction:
		matches = f.mod.in.HasParkedCaller
	default:
		return ctx, false
	}
	caller, ok := parked.Value(activeCallerKey{}).(core.HostModule)
	if !ok || !matches(caller) {
		return ctx, false
	}
	if current, ok := ctx.Value(activeCallerKey{}).(core.HostModule); ok && matches(current) {
		return ctx, true
	}
	return withCaller(ctx, parked, true), true
}

type withoutCallerContext struct{ context.Context }

func (c withoutCallerContext) Value(key any) any {
	if _, ok := key.(activeCallerKey); ok {
		return nil
	}
	return c.Context.Value(key)
}

// SuspendCaller temporarily reinstalls the native activation parked beneath
// the callback carried by ctx. A standalone invocation has no such activation
// and returns a nil resume function.
func SuspendCaller(ctx context.Context) (func(), error) {
	caller, ok := ctx.Value(activeCallerKey{}).(core.HostModule)
	if !ok || caller == nil {
		return nil, nil
	}
	suspension, err := core.SuspendHostReentry(caller)
	if err != nil {
		return nil, err
	}
	return suspension.Resume, nil
}

func SuspendTableCaller(ctx context.Context, fn Function) (func(), error) {
	f, ok := fn.(*tableWasmFunction)
	if !ok || ctx == nil {
		return nil, nil
	}
	caller, ok := ctx.Value(activeCallerKey{}).(core.HostModule)
	if !ok || caller == nil {
		return nil, nil
	}
	suspension, err := f.ref.SuspendHostActivation(caller)
	if err != nil || suspension == nil {
		return nil, err
	}
	return suspension.Resume, nil
}

type resumableHostContext struct {
	context.Context
	callback context.Context
	root     context.Context
	parked   bool
}

type resumableInvocationKey struct{}
type parkedCallerKey struct{}

func (c resumableHostContext) Value(key any) any {
	if _, ok := key.(activeCallerKey); ok {
		return c.callback.Value(key)
	}
	if _, ok := key.(resumableInvocationKey); ok {
		return c.root
	}
	if _, ok := key.(parkedCallerKey); ok {
		return c.parked
	}
	return c.Context.Value(key)
}

type compiledModule struct {
	owner *runtimeAdapter
	mod   *core.Module
}

func (c *compiledModule) Close(context.Context) error {
	if c == nil || c.mod == nil {
		return nil
	}
	return c.mod.Close()
}

func (r *runtimeAdapter) CompileModule(ctx context.Context, source []byte, owned bool) (CompiledModule, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if r == nil || r.compiler == nil {
		return nil, fmt.Errorf("component: nil core module compiler")
	}
	if !owned {
		source = append([]byte(nil), source...)
	}
	m, err := r.compiler.Compile(source[:len(source):len(source)])
	if err != nil {
		return nil, err
	}
	return &compiledModule{owner: r, mod: m}, nil
}

func (c *compiledModule) FunctionImports() []CoreFuncImport {
	imports := c.mod.Imports()
	out := make([]CoreFuncImport, 0, len(imports))
	for _, f := range imports {
		if f.Kind != core.ImportFunc {
			continue
		}
		out = append(out, CoreFuncImport{Module: f.Module, Name: f.Name, Params: valTypes(f.Params), Results: valTypes(f.Results)})
	}
	return out
}

func (r *runtimeAdapter) InstantiateWithConfig(ctx context.Context, source []byte, cfg ModuleConfig) (Module, error) {
	c, err := r.CompileModule(ctx, source, false)
	if err != nil {
		return nil, err
	}
	mod, err := r.instantiateModule(ctx, c, cfg, true)
	if err != nil {
		_ = c.Close(cleanupContext(ctx))
	}
	return mod, err
}

func (r *runtimeAdapter) InstantiateModule(ctx context.Context, c CompiledModule, cfg ModuleConfig) (Module, error) {
	return r.instantiateModule(ctx, c, cfg, false)
}

func (r *runtimeAdapter) instantiateModule(ctx context.Context, c CompiledModule, cfg ModuleConfig, closeCompiled bool) (Module, error) {
	cm, ok := c.(*compiledModule)
	if !ok || cm == nil || cm.mod == nil || cm.owner != r {
		return nil, fmt.Errorf("component: compiled module belongs to another runtime")
	}
	if r == nil || r.instantiator == nil || r.funcrefs == nil || r.callers == nil {
		return nil, fmt.Errorf("component: incomplete core execution handles")
	}
	imports := cm.mod.Imports()
	instantiateOpts := make([]core.InstantiateOption, 0, len(imports)+1)
	resolvedFuncs := map[coreImportIdentity]Function{}
	var forwardedHosts map[coreImportIdentity]*core.HostFuncRef
	rememberHost := func(key coreImportIdentity, owner *core.HostFuncRef) {
		if !cfg.passthrough {
			return
		}
		if forwardedHosts == nil {
			forwardedHosts = make(map[coreImportIdentity]*core.HostFuncRef)
		}
		forwardedHosts[key] = owner
	}
	hostRefs := make([]*core.HostFuncRef, 0)
	closeHostRefs := func() {
		for i := len(hostRefs) - 1; i >= 0; i-- {
			_ = hostRefs[i].Close()
		}
	}
	resolver := resolverFromContext(ctx)
	directExceptionCalls := cm.mod.Compiled().RequiredFeatures().IsEnabled(core.CoreFeatureExceptionHandling)
	var hostContexts *hostContextSource
	for _, spec := range imports {
		if resolver == nil {
			continue
		}
		provider := resolver(spec.Module)
		if provider == nil {
			continue
		}
		switch spec.Kind {
		case core.ImportFunc:
			fn := provider.ExportedFunction(spec.Name)
			if fn == nil {
				continue
			}
			key := coreImportIdentity{module: spec.Module, name: spec.Name}
			resolvedFuncs[key] = fn
			if owner := forwardedCoreHost(provider, spec.Name); owner != nil {
				instantiateOpts = append(instantiateOpts, core.WithImport(spec.Module, spec.Name, owner))
				rememberHost(key, owner)
				continue
			}
			// Preserve the native cross-instance function identity whenever the
			// provider is another core instance. Besides avoiding a host trampoline,
			// this is required for exceptions thrown by the callee to remain
			// catchable by the importing instance.
			if wf, ok := fn.(*wasmFunction); ok && directExceptionCalls {
				export, err := wf.mod.in.ExportedFunc(wf.name)
				if err == nil {
					instantiateOpts = append(instantiateOpts, core.WithImport(spec.Module, spec.Name, export))
					continue
				}
				// Canonical intrinsics and host functions can be re-exported by a
				// core instance without having a native InstanceExport owner. Keep
				// those on the host-call path below.
			}
			if hostContexts == nil {
				hostContexts = &hostContextSource{values: ctx, callers: r.callers}
			}
			var host any
			if hf, ok := fn.(*hostFunction); ok {
				host = adaptHostFunction(hf, hostContexts)
			} else if wf, ok := fn.(*wasmFunction); ok {
				host = func(caller core.Caller, call core.HostCall) {
					params, results := call.ParamSlots(), call.ResultSlots()
					callCtx := &hostCallContext{source: hostContexts, caller: caller}
					defer callCtx.ended.Store(true)
					out, callErr := wf.mod.in.InvokeFromHost(SynchronousReentryContext(callCtx), caller, wf.name, params...)
					if callErr != nil {
						panic(core.HostTrap{Err: callErr})
					}
					copy(results, out)
				}
			}
			if host != nil {
				owner, err := r.funcrefs.New(host, core.FuncSig{
					Params:  append([]core.ValType(nil), spec.Params...),
					Results: append([]core.ValType(nil), spec.Results...),
				})
				if err != nil {
					closeHostRefs()
					return nil, fmt.Errorf("component: own core host import %q: %w", spec.Key(), err)
				}
				hostRefs = append(hostRefs, owner)
				instantiateOpts = append(instantiateOpts, core.WithImport(spec.Module, spec.Name, owner))
				if hf, ok := fn.(*hostFunction); ok && canForwardHostFunction(hf) {
					rememberHost(key, owner)
				}
			}
		case core.ImportMemory:
			if wm, ok := provider.ExportedMemory(spec.Name).(*memory); ok {
				instantiateOpts = append(instantiateOpts, core.WithImport(spec.Module, spec.Name, wm.mem))
			}
		case core.ImportGlobal:
			if wg, ok := provider.ExportedGlobal(spec.Name).(*global); ok {
				instantiateOpts = append(instantiateOpts, core.WithImport(spec.Module, spec.Name, wg.g))
			}
		case core.ImportTable:
			if table := exportedCoreTable(provider, spec.Name); table != nil {
				instantiateOpts = append(instantiateOpts, core.WithImport(spec.Module, spec.Name, table))
			}
		case core.ImportTag:
			if tag := ExportedTag(provider, spec.Name); tag != nil && tag.tag != nil {
				instantiateOpts = append(instantiateOpts, core.WithImport(spec.Module, spec.Name, tag.tag))
			}
		}
	}
	instantiateOpts = append(instantiateOpts, core.WithSynchronousHostCalls())
	owned, err := r.instantiator.Instantiate(ctx, cm.mod, instantiateOpts...)
	if err != nil {
		closeHostRefs()
		return nil, err
	}
	in := owned.Instance()
	if in == nil {
		_ = owned.Close()
		closeHostRefs()
		return nil, fmt.Errorf("component: core instantiator returned a closed instance")
	}
	var compiledOwner *compiledModule
	if closeCompiled {
		compiledOwner = cm
	}
	return newModule(cfg.name, owned, in, cm.mod, compiledOwner, resolvedFuncs, forwardedHosts, hostRefs), nil
}

func adaptHostFunction(hf *hostFunction, hostContexts *hostContextSource) any {
	switch builtin := hf.fn.(type) {
	case GoVoidFunc:
		return func() {
			if err := builtin(); err != nil {
				panic(core.HostTrap{Err: err})
			}
		}
	case GoI32UnaryFunc:
		return func(arg int32) int32 {
			result, err := builtin(uint32(arg))
			if err != nil {
				panic(core.HostTrap{Err: err})
			}
			return int32(result)
		}
	case GoI32ConsumerFunc:
		return func(caller core.Caller, call core.HostCall) {
			callCtx := &hostCallContext{source: hostContexts, caller: caller}
			defer callCtx.ended.Store(true)
			raiseCoreHostFault(builtin.capturePanic(callCtx, DecodeU32(call.ParamSlots()[0])))
		}
	default:
		return func(caller core.Caller, call core.HostCall) {
			params, results := call.ParamSlots(), call.ResultSlots()
			callCtx := &hostCallContext{source: hostContexts, caller: caller}
			defer callCtx.ended.Store(true)
			callModule := callerModule{caller: caller}
			if len(results) >= len(params) {
				// Canonical adapters read arguments and write results in
				// the same slice. Borrow the result slots when they fit.
				copy(results, params)
				clear(results[len(params):])
				hf.callCore(callCtx, callModule, results)
				return
			}
			hf.callCoreWithCopiedParams(callCtx, callModule, params, results)
		}
	}
}

type module struct {
	name           string
	owned          *core.ManagedInstance
	in             *core.Instance
	compiled       *compiledModule
	defs           map[string]FunctionDefinition
	forwarded      map[string]Function
	forwardedHosts map[string]*core.HostFuncRef
	tagParams      map[string][]ValueType
	hostRefs       []*core.HostFuncRef
}

func newModule(name string, owned *core.ManagedInstance, in *core.Instance, compiled *core.Module, compiledOwner *compiledModule, resolved map[coreImportIdentity]Function, hostBindings map[coreImportIdentity]*core.HostFuncRef, hostRefs []*core.HostFuncRef) *module {
	m := &module{name: name, owned: owned, in: in, compiled: compiledOwner, defs: map[string]FunctionDefinition{}, forwarded: map[string]Function{}, tagParams: map[string][]ValueType{}, hostRefs: hostRefs}
	c := compiled.Compiled()
	for _, f := range compiled.FunctionExports() {
		def := functionDefinition{params: valTypes(f.Params), results: valTypes(f.Results)}
		for _, export := range f.Exports {
			m.defs[export] = def
		}
		if f.Index < c.NumImports {
			key := coreImportIdentity{module: f.ImportModule, name: f.ImportName}
			if owner := hostBindings[key]; owner != nil {
				if m.forwardedHosts == nil {
					m.forwardedHosts = make(map[string]*core.HostFuncRef)
				}
				for _, export := range f.Exports {
					m.forwardedHosts[export] = owner
				}
			}
			if fn := resolved[key]; fn != nil {
				// A host import re-exported by a real Wasm passthrough module
				// must stay callable through that module. Returning hostFunction
				// here would bypass guest-to-host dispatch, and hostFunction's
				// public Call deliberately rejects direct invocation.
				if _, host := fn.(*hostFunction); host {
					continue
				}
				for _, export := range f.Exports {
					m.forwarded[export] = fn
				}
			}
		}
	}
	for _, tag := range compiled.TagExports() {
		params := valTypes(tag.Params)
		for _, export := range tag.Exports {
			m.tagParams[export] = params
		}
	}
	return m
}
func valTypes(v []core.ValType) []ValueType {
	out := make([]ValueType, len(v))
	for i := range v {
		switch v[i] {
		case core.ValI32:
			out[i] = ValueTypeI32
		case core.ValI64:
			out[i] = ValueTypeI64
		case core.ValF32:
			out[i] = ValueTypeF32
		case core.ValF64:
			out[i] = ValueTypeF64
		default:
			out[i] = byte(v[i])
		}
	}
	return out
}
func (m *module) Name() string { return m.name }
func (m *module) Memory() Memory {
	if x := m.in.Memory(); x != nil {
		return &memory{mem: x}
	}
	return nil
}
func (m *module) ExportedMemory(name string) Memory {
	x, err := m.in.ExportedMemory(name)
	if err != nil {
		return nil
	}
	return &memory{mem: x}
}
func (m *module) ExportedFunction(name string) Function {
	if fn := m.forwarded[name]; fn != nil {
		return fn
	}
	d, ok := m.defs[name]
	if !ok {
		return nil
	}
	return &wasmFunction{mod: m, name: name, def: d}
}

// TableFunction resolves one funcref table entry to a callable function. Null,
// out-of-range, and foreign-instance entries fail without exposing a reference
// token to the caller.
func TableFunction(mod Module, table string, entry uint64) (Function, error) {
	m, ok := mod.(*module)
	if !ok || m == nil || m.in == nil {
		return nil, fmt.Errorf("module does not support function-table lookup")
	}
	ref, nonNull, err := m.in.ResolveTableFunction(table, entry)
	if err != nil {
		return nil, err
	}
	if !nonNull {
		return nil, fmt.Errorf("table %q index %d is null", table, entry)
	}
	return &tableWasmFunction{ref: ref, def: functionDefinition{params: valTypes(ref.ParamTypes()), results: valTypes(ref.ResultTypes())}}, nil
}

// ExportedTag resolves an exception tag when the concrete module supports
// identity-bearing tag exports. Host-only and test modules simply return nil.
func ExportedTag(mod Module, name string) *Tag {
	type tagExporter interface{ ExportedTag(string) *Tag }
	if exporter, ok := mod.(tagExporter); ok {
		return exporter.ExportedTag(name)
	}
	return nil
}
func (m *module) ExportedFunctionDefinitions() map[string]FunctionDefinition {
	out := make(map[string]FunctionDefinition, len(m.defs))
	for k, v := range m.defs {
		out[k] = v
	}
	return out
}
func (m *module) ExportedGlobal(name string) Global {
	g, err := m.in.ExportedGlobalObject(name)
	if err != nil {
		return nil
	}
	return &global{g: g}
}
func (m *module) ExportedTag(name string) *Tag {
	params, ok := m.tagParams[name]
	if !ok {
		return nil
	}
	tag, err := m.in.ExportedTag(name)
	if err != nil {
		return nil
	}
	return &Tag{tag: tag, params: params}
}
func (m *module) Close(ctx context.Context) error {
	err := WaitModuleInstance(ctx, m)
	for i := len(m.hostRefs) - 1; i >= 0; i-- {
		err = errors.Join(err, m.hostRefs[i].Close())
	}
	m.hostRefs = nil
	if m.compiled != nil {
		err = errors.Join(err, m.compiled.Close(cleanupContext(ctx)))
		m.compiled = nil
	}
	return err
}

// CloseModuleInstance closes only a module's core instance, leaving the host
// funcref owners created for its imports alive. Component adapter graphs can
// contain reference cycles, so every core instance in the graph must detach
// before any of those owners are released.
func CloseModuleInstance(_ context.Context, mod Module) error {
	m, ok := mod.(*module)
	if !ok || m == nil || m.owned == nil {
		return nil
	}
	return m.owned.Close()
}

// WaitModuleInstance waits for terminal close after every instance has
// started closing. A peer may need to detach an imported table or memory
// before this module's host funcrefs can be released.
func WaitModuleInstance(_ context.Context, mod Module) error {
	m, ok := mod.(*module)
	if !ok || m == nil || m.owned == nil {
		return nil
	}
	err := m.owned.WaitClosed()
	m.owned = nil
	return err
}

type callerModule struct{ caller core.HostModule }

func (m callerModule) Name() string { return "" }
func (m callerModule) Memory() Memory {
	if m.caller == nil {
		return nil
	}
	return callerMemory{m.caller}
}
func (callerModule) ExportedFunction(string) Function                           { return nil }
func (callerModule) ExportedFunctionDefinitions() map[string]FunctionDefinition { return nil }
func (callerModule) ExportedMemory(string) Memory                               { return nil }
func (callerModule) ExportedGlobal(string) Global                               { return nil }
func (callerModule) ExportedTag(string) *Tag                                    { return nil }
func (callerModule) Close(context.Context) error                                { return nil }

type wasmFunction struct {
	mod  *module
	name string
	def  FunctionDefinition
}

type tableWasmFunction struct {
	ref *core.TableFunctionReference
	def FunctionDefinition
}

func (f *tableWasmFunction) Definition() FunctionDefinition { return f.def }
func (f *tableWasmFunction) Call(ctx context.Context, p ...uint64) ([]uint64, error) {
	if caller, ok := ctx.Value(activeCallerKey{}).(core.HostModule); ok && caller != nil {
		if parked, _ := ctx.Value(parkedCallerKey{}).(bool); parked {
			return f.ref.InvokeFromParkedHost(ctx, caller, p...)
		}
		return f.ref.InvokeFromHost(SynchronousReentryContext(ctx), caller, p...)
	}
	return f.ref.InvokeContext(ctx, p...)
}
func (f *tableWasmFunction) CallWithStack(ctx context.Context, stack []uint64) error {
	out, err := f.Call(ctx, stack[:len(f.def.ParamTypes())]...)
	if err == nil {
		copy(stack, out)
	}
	return err
}

func (f *wasmFunction) Definition() FunctionDefinition { return f.def }
func (f *wasmFunction) Call(ctx context.Context, p ...uint64) ([]uint64, error) {
	if caller, ok := ctx.Value(activeCallerKey{}).(core.HostModule); ok && caller != nil {
		if parked, _ := ctx.Value(parkedCallerKey{}).(bool); parked {
			return f.mod.in.InvokeFromParkedHost(ctx, caller, f.name, p...)
		}
		return f.mod.in.InvokeFromHost(SynchronousReentryContext(ctx), caller, f.name, p...)
	}
	return f.mod.in.InvokeContext(ctx, f.name, p...)
}
func (f *wasmFunction) CallWithStack(ctx context.Context, stack []uint64) error {
	out, err := f.Call(ctx, stack[:len(f.def.ParamTypes())]...)
	if err == nil {
		copy(stack, out)
	}
	return err
}

type memory struct{ mem *core.Memory }

// SameMemory compares the underlying core memory, including re-exports.
func SameMemory(left, right Memory) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	a, aNative := left.(*memory)
	b, bNative := right.(*memory)
	return aNative && bNative && a.mem == b.mem
}

func (m *memory) Bytes() ([]byte, bool) {
	if m == nil || m.mem == nil {
		return nil, false
	}
	return m.mem.UnsafeBytes(), true
}

type callerMemory struct{ caller core.HostModule }

func (m callerMemory) Bytes() ([]byte, bool) { return m.caller.Memory(), true }

type global struct{ g *core.Global }

func (g *global) Type() ValueType { return valTypes([]core.ValType{g.g.Type})[0] }
func (g *global) Get() uint64     { return g.g.Get() }
func (g *global) Set(v uint64)    { _ = g.g.Set(v) }
func (g *global) Mutable() bool   { return g.g.Mutable }

var _ = binary.LittleEndian

type HostModuleBuilder struct {
	name    string
	funcs   map[string]*hostFunction
	pending *hostFunction
}
type HostFunctionBuilder struct{ parent HostModuleBuilder }

func (r *runtimeAdapter) NewHostModuleBuilder(name string) HostModuleBuilder {
	return HostModuleBuilder{name: name, funcs: map[string]*hostFunction{}}
}
func (b HostModuleBuilder) NewFunctionBuilder() HostFunctionBuilder {
	return HostFunctionBuilder{parent: b}
}
func (b HostFunctionBuilder) WithGoModuleFunction(fn GoModuleFunction, params, results []ValueType) HostFunctionBuilder {
	b.parent.pending = &hostFunction{fn: fn, def: functionDefinition{params: append([]ValueType(nil), params...), results: append([]ValueType(nil), results...)}}
	return b
}
func (b HostFunctionBuilder) Export(name string) HostModuleBuilder {
	if b.parent.pending != nil {
		b.parent.funcs[name] = b.parent.pending
		b.parent.pending = nil
	}
	return b.parent
}
func (b HostModuleBuilder) Instantiate(context.Context) (Module, error) {
	if b.name == "" {
		return nil, fmt.Errorf("component: host module name is empty")
	}
	return &hostModule{name: b.name, funcs: b.funcs}, nil
}

type hostModule struct {
	name  string
	funcs map[string]*hostFunction
}

func (m *hostModule) Name() string                       { return m.name }
func (m *hostModule) Memory() Memory                     { return nil }
func (m *hostModule) ExportedFunction(n string) Function { return m.funcs[n] }
func (m *hostModule) ExportedFunctionDefinitions() map[string]FunctionDefinition {
	out := map[string]FunctionDefinition{}
	for k, v := range m.funcs {
		out[k] = v.def
	}
	return out
}
func (m *hostModule) ExportedMemory(string) Memory { return nil }
func (m *hostModule) ExportedGlobal(string) Global { return nil }
func (m *hostModule) ExportedTag(string) *Tag      { return nil }
func (m *hostModule) Close(context.Context) error  { return nil }

// Most canonical calls pass only a few flat slots, including the result
// pointer for functions returning through linear memory.
const cachedHostSlots = 8

type hostFunction struct {
	fn    GoModuleFunction
	def   FunctionDefinition
	slots atomic.Pointer[[cachedHostSlots]uint64]
}

func (f *hostFunction) callCoreWithCopiedParams(ctx context.Context, mod Module, params, results []uint64) {
	if len(params) > cachedHostSlots {
		stack := append([]uint64(nil), params...)
		f.callCore(ctx, mod, stack)
		copy(results, stack)
		return
	}

	// The stack is borrowed only for this call. Nested or concurrent calls
	// take a different buffer while this one is checked out.
	slots := f.slots.Swap(nil)
	if slots == nil {
		slots = new([cachedHostSlots]uint64)
	}
	stack := slots[:len(params):len(params)]
	copy(stack, params)
	fault := f.capturePanic(ctx, mod, stack)
	if fault == nil {
		copy(results, stack)
	}
	// Keep at most one idle buffer per binding.
	clear(stack)
	f.slots.CompareAndSwap(nil, slots)
	raiseCoreHostFault(fault)
}

func (f *hostFunction) callCore(ctx context.Context, m Module, stack []uint64) {
	raiseCoreHostFault(f.capturePanic(ctx, m, stack))
}

func raiseCoreHostFault(fault any) {
	// TinyGo can re-enter a recovering defer when the defer itself panics.
	// Let that frame return before raising the trap to the core runtime.
	switch fault := fault.(type) {
	case nil:
		return
	case core.HostTrap, *core.HostTrap, goruntime.Error:
		panic(fault)
	case error:
		panic(core.HostTrap{Err: fault})
	default:
		panic(fault)
	}
}

func (f *hostFunction) capturePanic(ctx context.Context, m Module, stack []uint64) (fault any) {
	defer func() { fault = recover() }()
	f.fn.Call(ctx, m, stack)
	return nil
}

func (f *hostFunction) Definition() FunctionDefinition { return f.def }
func (f *hostFunction) Call(context.Context, ...uint64) ([]uint64, error) {
	return nil, fmt.Errorf("component: host function cannot be called directly")
}
func (f *hostFunction) CallWithStack(context.Context, []uint64) error {
	return fmt.Errorf("component: host function cannot be called directly")
}
