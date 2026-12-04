package instance

import (
	"bytes"
	"context"
	"errors"
	"sync"

	"github.com/wago-org/component-model/internal/binary"
	api "github.com/wago-org/component-model/internal/engine"
	wazy "github.com/wago-org/component-model/internal/engine"
)

// CompileCache caches wazy.CompiledModule handles for core module bytes,
// letting repeated Instantiate calls against the SAME component skip
// re-compiling (re-JITting) its embedded core modules every time. Pass one
// via WithCompileCache to opt in. The default graph cache belongs to one
// instantiation, so new instances start fresh compilations.
//
// # Key
//
// A cache entry is keyed by the exact core-module bytes handed to
// CompileModule. This is sufficient because
// nothing about how a core module is COMPILED varies by caller here: the
// only ModuleConfig settings the component layer applies
// (WithName/WithStartFunctions) take effect at InstantiateModule time, not
// CompileModule time, so two instantiations that differ only in those still
// safely share one CompiledModule. A future caller needing compile-affecting
// ModuleConfig (e.g. a per-call FunctionListenerFactory) would need to fold
// that into the key too -- this cache does not do so today.
//
// # Ownership and lifetime
//
// A CompiledModule stored here is owned BY THE CACHE, not by any Instance
// built from it. An instance closes its own modules before releasing any
// instantiation-local cache. WithCompileCache keeps code alive across
// instance lifetimes until the caller closes the cache. Call Close on the
// CompileCache (typically
// alongside the Runtime it was built against) once it's no longer needed;
// after that, every Instance ever built through it is invalid and the cache
// rejects reuse. Close is idempotent and clears decoded/ABI/plan metadata too.
//
// # Runtime pairing
//
// A CompiledModule belongs to the Runtime that compiled it -- wazy has no
// cross-Runtime CompiledModule reuse. A CompileCache must therefore be used
// with exactly one Runtime: the same r passed to every Instantiate call that
// also passes this cache. Instantiation rejects compiled modules from
// another runtime.
//
// # Concurrency
//
// CompileCache is safe for concurrent use: multiple goroutines may call
// Instantiate with the same cache concurrently. Requests for the same core
// module share one compilation. A cancelled request can stop waiting without
// interrupting other callers.
type CompileCache struct {
	stateMu sync.RWMutex
	closed  bool
	// A prepared component owns its byte slice. Calls with that same slice
	// can use the decoded component without hashing the binary.
	preparedBytes     []byte
	preparedComponent *binary.Component
	preparedLinking   *preparedLinking

	mu     sync.Mutex
	bySize map[int]coreCompileBucket

	// decMu guards byComp -- a separate lock so a decode cache hit never
	// contends with a concurrent compile (bySize) lookup.
	decMu  sync.Mutex
	byComp map[string]*binary.Component

	// abiMu guards byABI -- per-export ABI metadata (flatten/type-resolution),
	// keyed by the shared *binary.Component pointer (stable across
	// instantiations because byComp returns the same pointer) and the export's
	// component func index.
	abiMu sync.Mutex
	byABI map[*binary.Component]map[uint32]*boundExportABI

	// planMu guards byPlan -- the graph import-discovery result (decoded import
	// signatures + per-core-module rewritten bytes), keyed by the shared
	// *binary.Component pointer. Pure over the immutable component, so it is
	// computed once and reused across instantiations (see graphPlanFor).
	planMu sync.Mutex
	byPlan map[*binary.Component]*graphPlan
}

var errCompileCacheClosed = errors.New("component/instance: compile cache is closed")
var errCompileIncomplete = errors.New("component/instance: core compilation did not produce a module")

// A unique module size needs no content hash. Same-size variants use
// an exact string map to keep lookups efficient even with many variants.
type coreCompileBucket struct {
	single   *compileEntry
	variants map[string]*compileEntry
}

func (b coreCompileBucket) find(source []byte) *compileEntry {
	if b.variants != nil {
		return b.variants[string(source)]
	}
	if b.single != nil && bytes.Equal(b.single.source, source) {
		return b.single
	}
	return nil
}

type compileEntry struct {
	source []byte // an independent, immutable copy shared with the compiler
	done   chan struct{}
	mod    wazy.CompiledModule
	err    error
}

// preparedLinking contains decisions that depend only on the decoded binary.
// Instantiation still checks the host options before returning validationErr.
type preparedLinking struct {
	importNames   []string
	validationErr error
	graph         bool
}

// graphPlan records nested instantiation order, core-level import signatures,
// and the compiled core modules owned by the cache.
type graphPlan struct {
	neededTypes         map[string]map[string]coreFuncSig
	modules             []wazy.CompiledModule // indexed by core module index
	children            nestedInstancePlan
	importGroups        []bool
	streamFutureLayouts streamFutureLayoutCache
}

// NewCompileCache returns an empty CompileCache ready to pass to
// WithCompileCache. See CompileCache's doc for its ownership/lifetime and
// Runtime-pairing rules.
func NewCompileCache() *CompileCache {
	return &CompileCache{
		bySize: make(map[int]coreCompileBucket),
		byComp: make(map[string]*binary.Component),
		byABI:  make(map[*binary.Component]map[uint32]*boundExportABI),
		byPlan: make(map[*binary.Component]*graphPlan),
	}
}

// PrepareCompileCache decodes a component and returns its owned bytes and cache.
func PrepareCompileCache(wasm []byte) (*CompileCache, []byte, *binary.Component, error) {
	owned, comp, err := decodeOwnedComponent(wasm)
	if err != nil {
		return nil, nil, nil, err
	}
	cache := NewCompileCache()
	cache.preparedBytes = owned
	cache.preparedComponent = comp
	linking := &preparedLinking{
		importNames:   appendInterfaceImportNames([]string{}, comp),
		validationErr: validateComponentLinking(comp),
	}
	if linking.validationErr == nil {
		linking.graph = needsGraphPath(comp) || needsImportPath(comp)
	}
	cache.preparedLinking = linking
	return cache, owned, comp, nil
}

// abiFor returns the cached per-export ABI metadata for (comp, funcIdx),
// computing it via compute() on a miss and storing it for future
// instantiations. The metadata is a pure function of the immutable component,
// so one cached *boundExportABI is safely shared (read-only during invoke) by
// every Instance built from comp. Keyed by the comp POINTER, which is stable
// across instantiations only because getOrDecode hands back the same cached
// *binary.Component -- so abiFor is meaningful only alongside the decode cache
// (finalizeBoundExport passes a nil cache otherwise). compute() runs outside
// the lock; a rare miss race recomputes (pure, harmless) and the first stored
// wins.
func (c *CompileCache) abiFor(comp *binary.Component, funcIdx uint32, compute func() *boundExportABI) *boundExportABI {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.closed {
		return compute()
	}
	c.abiMu.Lock()
	if m := c.byABI[comp]; m != nil {
		if a, ok := m[funcIdx]; ok {
			c.abiMu.Unlock()
			return a
		}
	}
	c.abiMu.Unlock()

	a := compute()

	c.abiMu.Lock()
	defer c.abiMu.Unlock()
	m := c.byABI[comp]
	if m == nil {
		m = make(map[uint32]*boundExportABI)
		c.byABI[comp] = m
	}
	if existing, ok := m[funcIdx]; ok {
		return existing // lost a race -- both are equivalent (compute is pure)
	}
	m[funcIdx] = a
	return a
}

// graphPlanFor caches successful plans. Build outside stateMu because planning
// also acquires the compile cache, and recheck closure before publishing.
func (c *CompileCache) graphPlanFor(comp *binary.Component, compute func() (*graphPlan, error)) (*graphPlan, error) {
	c.stateMu.RLock()
	if c.closed {
		c.stateMu.RUnlock()
		return nil, errCompileCacheClosed
	}
	c.planMu.Lock()
	plan := c.byPlan[comp]
	c.planMu.Unlock()
	c.stateMu.RUnlock()
	if plan != nil {
		return plan, nil
	}

	p, err := compute()
	if err != nil {
		return nil, err
	}

	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.closed {
		return nil, errCompileCacheClosed
	}
	c.planMu.Lock()
	defer c.planMu.Unlock()
	if existing, ok := c.byPlan[comp]; ok {
		return existing, nil
	}
	c.byPlan[comp] = p
	return p, nil
}

// getOrDecode returns the decoded *binary.Component for componentBytes,
// decoding on a miss and caching it for future Instantiate calls of the same
// component. The decoded Component is immutable after decode (ResolveType and
// friends are pure reads, and instantiation never writes comp.* fields), so
// one cached *binary.Component is safely shared -- and read concurrently -- by
// every Instance built from it, exactly like a cached CompiledModule. This
// skips re-parsing the component binary (~40% of a cached instantiation's
// allocations) on every call.
func (c *CompileCache) getOrDecode(componentBytes []byte) (*binary.Component, *preparedLinking, error) {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.closed {
		return nil, nil, errCompileCacheClosed
	}
	if c.matchesPreparedBytes(componentBytes) {
		return c.preparedComponent, c.preparedLinking, nil
	}
	// The hit path uses the map[string(byteslice)] idiom, which the Go compiler
	// lowers to a no-copy lookup -- so a cache hit allocates nothing (crucial:
	// componentBytes can be tens of KB). The full string key is materialized
	// only on the store (miss) path.
	c.decMu.Lock()
	if comp, ok := c.byComp[string(componentBytes)]; ok {
		c.decMu.Unlock()
		return comp, nil, nil
	}
	c.decMu.Unlock()

	_, comp, err := decodeOwnedComponent(componentBytes)
	if err != nil {
		return nil, nil, err
	}

	key := string(componentBytes) // copy into the map key; safe if the caller reuses the backing array
	c.decMu.Lock()
	defer c.decMu.Unlock()
	if existing, ok := c.byComp[key]; ok {
		return existing, nil, nil // reuse the winner of a concurrent decode
	}
	c.byComp[key] = comp
	return comp, nil, nil
}

func decodeOwnedComponent(source []byte) ([]byte, *binary.Component, error) {
	// Let the decoder reject oversized input before we make a copy.
	if uint64(len(source)) <= binary.DefaultDecodeLimits.MaxInputBytes {
		source = bytes.Clone(source)
	}
	comp, err := binary.DecodeBytes(source)
	return source, comp, err
}

// matchesPreparedBytes requires the caller to hold stateMu.
func (c *CompileCache) matchesPreparedBytes(source []byte) bool {
	return len(source) != 0 && len(source) == len(c.preparedBytes) && &source[0] == &c.preparedBytes[0]
}

// getOrCompile finds or compiles the exact bytes. It returns a stable entry so
// graph linking can recognize repeated modules without keeping its own byte key.
func (c *CompileCache) getOrCompile(ctx context.Context, r wazy.Runtime, coreBytes []byte) (*compileEntry, error) {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	if c.closed {
		return nil, errCompileCacheClosed
	}
	size := len(coreBytes)
	for {
		c.mu.Lock()
		bucket := c.bySize[size]
		if entry := bucket.find(coreBytes); entry != nil {
			done := entry.done
			c.mu.Unlock()
			if done == nil {
				return entry, nil
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-done:
				if errors.Is(entry.err, context.Canceled) || errors.Is(entry.err, context.DeadlineExceeded) {
					if err := ctx.Err(); err != nil {
						return nil, err
					}
					continue
				}
				return entry, entry.err
			}
		}
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return nil, err
		}
		entry := &compileEntry{
			source: bytes.Clone(coreBytes),
			done:   make(chan struct{}),
			err:    errCompileIncomplete,
		}
		if bucket.single != nil {
			bucket.variants = map[string]*compileEntry{string(bucket.single.source): bucket.single}
			bucket.single = nil
		}
		if bucket.variants == nil {
			bucket.single = entry
		} else {
			bucket.variants[string(entry.source)] = entry
		}
		c.bySize[size] = bucket
		c.mu.Unlock()
		return c.compile(ctx, r, entry)
	}
}

func (c *CompileCache) compile(ctx context.Context, r wazy.Runtime, entry *compileEntry) (*compileEntry, error) {
	defer func() {
		c.mu.Lock()
		if entry.err != nil {
			size := len(entry.source)
			bucket := c.bySize[size]
			delete(bucket.variants, string(entry.source))
			if len(bucket.variants) == 0 {
				delete(c.bySize, size)
			}
		}
		close(entry.done)
		entry.done = nil
		c.mu.Unlock()
	}()
	mod, err := r.CompileModule(ctx, entry.source, true)
	if mod == nil && err == nil {
		err = errCompileIncomplete
	}
	entry.mod, entry.err = mod, err
	return entry, err
}

// Close releases every CompiledModule this cache holds. Every Instance ever
// built through this cache becomes invalid once this returns -- its
// underlying compiled code is gone. Safe to call once, typically alongside
// closing the Runtime this cache was paired with.
func (c *CompileCache) Close(ctx context.Context) error {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	c.preparedBytes, c.preparedComponent, c.preparedLinking = nil, nil, nil

	// The state lock excludes every cache operation, including any
	// compilation that can still publish a module.
	modules := c.bySize
	c.bySize = nil
	c.byComp, c.byABI, c.byPlan = nil, nil, nil
	var firstErr error
	closeEntry := func(entry *compileEntry) {
		if err := entry.mod.Close(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	for _, bucket := range modules {
		if bucket.single != nil {
			closeEntry(bucket.single)
		}
		for _, entry := range bucket.variants {
			closeEntry(entry)
		}
	}
	return firstErr
}

// instantiateCoreModule instantiates coreBytes as a core module via r, using
// cfg's CompileCache (if any) to reuse an already-compiled CompiledModule
// instead of recompiling coreBytes. moduleCfg is applied at instantiate time
// only (WithName/WithStartFunctions, the only settings the component layer
// ever sets here) -- see CompileCache's doc for why sharing a compile across
// callers with different moduleCfg values is safe.
//
// With no cache configured (cfg == nil or cfg.compileCache == nil), this is
// exactly r.InstantiateWithConfig(ctx, coreBytes, moduleCfg) -- byte-for-byte
// the behavior every call site here had before CompileCache existed.
func instantiateCoreModule(ctx context.Context, r wazy.Runtime, cfg *config, coreBytes []byte, moduleCfg wazy.ModuleConfig) (api.Module, error) {
	return instantiateCoreModuleCacheable(ctx, r, cfg, coreBytes, moduleCfg, true)
}

// instantiateCoreModuleCacheable is instantiateCoreModule with an explicit
// cacheable flag. Pass false when coreBytes carry a per-instantiation-unique
// shim import name because those bytes cannot be reused across instances.
func instantiateCoreModuleCacheable(ctx context.Context, r wazy.Runtime, cfg *config, coreBytes []byte, moduleCfg wazy.ModuleConfig, cacheable bool) (api.Module, error) {
	if !cacheable || cfg == nil || cfg.compileCache == nil {
		return r.InstantiateWithConfig(ctx, coreBytes, moduleCfg)
	}
	entry, err := cfg.compileCache.getOrCompile(ctx, r, coreBytes)
	if err != nil {
		return nil, err
	}
	return r.InstantiateModule(ctx, entry.mod, moduleCfg)
}
