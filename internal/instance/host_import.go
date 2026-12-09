package instance

import (
	"context"
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
	api "github.com/wago-org/component-model/internal/engine"
)

// HostFunc is a Go implementation of a component import. It receives the
// lifted component-level argument values and returns the component-level
// result values. Returning an error aborts the guest call that invoked it
// (the error surfaces from the originating Instance.Call).
type HostFunc func(ctx context.Context, args []abi.Value) ([]abi.Value, error)

// Option configures Instantiate.
type Option func(*config)

type componentValue struct {
	definition *binary.Component
	outer      *componentScope
}

// A component value closes over the configuration of its lexical parent.
type componentScope struct {
	comp *binary.Component
	cfg  *config
}

// config holds the caller-provided host import implementations, keyed by
// interface name + function name.
type config struct {
	imports              map[importKey]*hostImport
	coreModules          map[importKey][]byte
	componentImports     map[string]componentValue
	valueImports         map[string]abi.Value
	outerScope           *componentScope
	interfaceOptions     []interfaceOptionFactory
	orderedInstantiation bool
	strictHostImports    bool
	byteListArguments    bool
	maxHandlesSet        bool
	maxHandles           uint32
	// registrationErr records the first invalid or duplicate host registration.
	registrationErr error

	// resourceHooks are invoked with the Instance's *handleTable as soon as
	// it exists (graph.go's instantiateGraph, right after
	// newHandleTable()), letting an Option's host func closures capture a
	// reference to the same table generic lift/lower already threads
	// through -- see withResourcesHook's doc for why a HostFunc sometimes
	// needs this directly instead.
	resourceHooks []func(*handleTable)

	// resourceTags maps (imported interface, exported resource name) --
	// e.g. ("wasi:filesystem/types@0.2.3", "descriptor") -- to the
	// ResourceType tag an Option's own<T>/borrow<T> declarations (WithImport/
	// withImportCustom) use for that same resource. See withResourceTag's
	// doc for why this mapping needs to exist at all.
	resourceTags map[importKey]uint32

	// compileCache, when set via WithCompileCache, is consulted by every
	// embedded-core-module instantiation (instantiateCoreModule,
	// compilecache.go) instead of always recompiling. Nil (the default)
	// preserves the exact prior always-recompile behavior.
	compileCache      *CompileCache
	compileCacheFixed bool

	// hostState carries opaque values a host implementation registered with
	// WithHostState or WithHostStateFactory, handed to the Instance at
	// instantiation. It exists because a host that implements a stateful
	// interface (wasi:http's server side is the in-tree example) needs
	// somewhere to hang state that lives exactly as long as one Instance,
	// and cannot add a field to Instance from outside this package.
	hostState map[any]any

	// resCanon and importedResDtors are set only when this instantiation is a
	// nested sub-component of a composition (see linkNestedGraph).
	// Every sub-instance has its OWN handle table (per the spec -- resource
	// tables are per-instance, so two instances of one component number handles
	// independently); a resource CROSSING a delegating import is transferred by
	// rep (lift_own/lower_own), not by a shared table.
	//
	// resCanon reduces this component's several type indices for one resource
	// (a deftype and its export alias) to a single table tag. importedResDtors
	// maps the table tag of a resource this component imports to the DEFINER's
	// destructor, so this component's resource.drop of an own<R> it received
	// runs that dtor. Both nil for a flat instantiation.
	resCanon         func(uint32) uint32
	importedResDtors map[uint32]func() api.Function

	// resourceOrigin is copied onto the resulting Instance's own field of the
	// same name (see its doc on Instance) -- populated by
	// linkNestedGraph as it wires each instantiate-arg, tracing a
	// resource this component receives back to the sibling that ultimately
	// defines it. nil for a flat instantiation, same as resCanon/
	// importedResDtors.
	resourceOrigin map[uint32]resourceIdentity

	// hostResDtors maps a HOST-provided resource's tag (see resourceTags) to a
	// Go destructor run when the GUEST drops an own<R> of that resource via
	// canon resource.drop -- e.g. an embedder tracking outstanding host objects.
	// Keyed by tag so the drop canon (which resolves the guest's imported
	// resource index to that tag) finds it. Set via withHostResourceDtor.
	hostResDtors map[uint32]func(ctx context.Context, rep uint32) error

	// sharedSched, when set, is the *sched every Instance of one composition
	// TREE shares (Phase 3 forced change #1 -- see Instance.sched's doc).
	// nestedGraphConfig sets it on every subCfg it builds, to the
	// root instantiation's own in.sched, so a sibling's guestTask can be
	// parked and later resumed by ANY instance in the tree's scheduler
	// drive. nil for a flat (non-composed) instantiation, which then becomes
	// its own tree root (instantiateGraph allocates a fresh *sched).
	sharedSched *sched

	// pendingDelegates accumulates a canon lower's forward reference to a
	// nested sibling component instance that had not yet been instantiated
	// at the point THIS instance's own core-instance loop needed to bind it
	// -- trap-on-reenter.wast's shape: a top-level canon lower, wired
	// directly into the outer component's own core-instance graph (built by
	// instantiateGraph's CoreInstances loop), references a LATER-declared
	// nested component instantiate's export (only instantiated afterward, by
	// linkNestedGraph). computeCanonHostFunc appends here instead
	// of failing outright; instantiateGraph resolves every entry (filling in
	// its tgt.sub/tgt.be) immediately after linkNestedGraph
	// returns, then clears this slice -- see resolveStaticExportFuncDesc and
	// delegatingHostImportDeferred (composition.go). Always nil outside that
	// one shape.
	pendingDelegates []*pendingSiblingDelegate
}

// withHostResourceDtor registers a Go destructor for a host-provided resource,
// run when the guest drops an own<R> of it. tag is the same ResourceType the
// resource's host funcs and withResourceTag use.
func withHostResourceDtor(tag uint32, fn func(ctx context.Context, rep uint32) error) Option {
	return func(c *config) {
		if c.hostResDtors == nil {
			c.hostResDtors = make(map[uint32]func(ctx context.Context, rep uint32) error)
		}
		c.hostResDtors[tag] = fn
	}
}

type importKey struct {
	iface string
	name  string
}

// mkImportKey normalizes an interface's package version to the Component
// Model compatibility identity: major for stable packages, 0.minor for
// pre-1.0 packages, and the full 0.0.patch version. Each interface in a
// nested path follows the same rule. Malformed versions remain exact.
func mkImportKey(iface, name string) importKey {
	return importKey{iface: compatibleImportPath(iface), name: name}
}

func compatibleImportPath(path string) string {
	if !strings.ContainsRune(path, '#') {
		return compatibleImportSegment(path)
	}
	var normalized strings.Builder
	changed := false
	for rest := path; ; {
		segment, tail, more := strings.Cut(rest, "#")
		compatible := compatibleImportSegment(segment)
		if !changed && compatible != segment {
			changed = true
			normalized.Grow(len(path))
			normalized.WriteString(path[:len(path)-len(rest)])
		}
		if changed {
			normalized.WriteString(compatible)
			if more {
				normalized.WriteByte('#')
			}
		}
		if !more {
			break
		}
		rest = tail
	}
	if changed {
		return normalized.String()
	}
	return path
}

func compatibleImportSegment(iface string) string {
	if i := strings.LastIndexByte(iface, '@'); i >= 0 {
		version := iface[i+1:]
		if normalized, ok := compatibleInterfaceVersion(version); ok && normalized != version {
			return iface[:i+1] + normalized
		}
	}
	return iface
}

func compatibleInterfaceVersion(version string) (string, bool) {
	core := version
	if plus := strings.IndexByte(core, '+'); plus >= 0 {
		if strings.IndexByte(core[plus+1:], '+') >= 0 || !validSemverIdentifiers(core[plus+1:], false) {
			return "", false
		}
		core = core[:plus]
	}
	if dash := strings.IndexByte(core, '-'); dash >= 0 {
		if !validSemverIdentifiers(core[dash+1:], true) {
			return "", false
		}
		core = core[:dash]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return "", false
	}
	values := [3]uint64{}
	for i, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return "", false
		}
		value, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return "", false
		}
		values[i] = value
	}
	switch {
	case values[0] != 0:
		return strconv.FormatUint(values[0], 10), true
	case values[1] != 0:
		return "0." + strconv.FormatUint(values[1], 10), true
	default:
		return "0.0." + strconv.FormatUint(values[2], 10), true
	}
}

func validSemverIdentifiers(s string, prerelease bool) bool {
	if s == "" {
		return false
	}
	for _, identifier := range strings.Split(s, ".") {
		if identifier == "" {
			return false
		}
		numeric := true
		for _, r := range identifier {
			if !((r >= '0' && r <= '9') || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '-') {
				return false
			}
			if r < '0' || r > '9' {
				numeric = false
			}
		}
		if prerelease && numeric && len(identifier) > 1 && identifier[0] == '0' {
			return false
		}
	}
	return true
}

// hostImport is a single registered import: its Go implementation plus the
// WIT parameter and result types the caller declared for it. The types are
// supplied by the caller because the binary decoder does not retain the func
// signatures declared inside an imported instance type (see the package doc).
//
// The Canonical ABI options on the guest's lower select fn or asyncFn.
// Register both when a WIT async function can be called in either mode.
type hostImport struct {
	fn                HostFunc
	instanceFn        InstanceHostFunc
	asyncFn           AsyncHostFunc
	declared          bool
	typed             *typedHostSignature
	byteListArguments bool
	params            []binary.TypeDesc
	results           []binary.TypeDesc

	// customFD/customResolve, when customFD is non-nil, replace params/results
	// entirely: buildHostWrapper uses this FuncDesc and resolver directly
	// instead of building them via synthFuncDesc. synthFuncDesc's table only
	// has one slot per top-level param/result (see its doc), so it cannot
	// express a genuinely nested composite type -- e.g. list<tuple<string,
	// string>>, where the tuple itself needs its own resolvable type index.
	// wasi.go's withImportCustom is the only caller that sets this; WithImport
	// always leaves it nil.
	customFD      *binary.FuncDesc
	customResolve abi.Resolver

	// asyncTarget, when set, routes an async-lowered call through this
	// import to a GUEST EXPORT of a sibling composition instance instead of
	// a Go AsyncHostFunc (Phase 3 guest<->guest async lower, docs/component-
	// model-async-phase3-design.md §3.1): delegatingHostImport
	// (composition.go/graph.go) sets both fn (the sync arm, unchanged) and
	// asyncTarget on the SAME hostImport, so a sibling's export can be
	// lowered either synchronously or asynchronously depending on what the
	// IMPORTER's own canon lower declares -- graph.go's computeCanonHostFunc
	// picks the arm. asyncFn and asyncTarget are mutually exclusive in
	// practice (a plain WithAsyncImport-registered hostImport never sets
	// asyncTarget, and delegatingHostImport never sets asyncFn), but nothing
	// enforces that beyond call-site discipline -- buildAsyncHostWrapper
	// checks asyncTarget first.
	asyncTarget *guestAsyncTarget

	// lineage marks a composition delegate that crosses a DIRECT static
	// parent<->child instantiation boundary: the outer's own local lift
	// handed to a child as a func instantiate-arg (outerFuncArgImport's
	// ComponentFuncFromCanonLift arm), or the outer's own canon lower of a
	// locally-nested child's export (computeCanonHostFunc's local-sibling
	// lower arm). The Component Model reference will eventually permit some
	// of these (entering_set ancestor exclusion, definitions.py:220-248),
	// but the conformance suite pins wasmtime's current behavior --
	// trap-on-reenter.wast's own "for now, trap on parent-to-child /
	// child-to-parent" -- so the call-time wrappers refuse them with the
	// spec's exact re-entrancy trap text.
	lineage bool
}

// guestAsyncTarget names the sibling composition instance/export an async
// lower through a delegating import (composition.go's delegatingHostImport)
// ultimately calls into (Phase 3, docs/component-model-async-phase3-design.md
// §3.1). provToImp is the same PROVIDER-resource-def -> IMPORTER-type-index
// mapping delegatingHostImport's sync arm uses, needed here too since
// mapArgsToProvider performs the identical own/borrow
// crossing repToProviderHandle/providerHandleToRep do for the sync path.
type guestAsyncTarget struct {
	sub        *Instance
	be         *boundExport
	exportName string
	provToImp  func(uint32) (uint32, bool)
}

func newConfig(opts []Option) *config {
	c := &config{strictHostImports: true}
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	return c
}

// withCoreModule supplies a core WebAssembly module exported by an imported
// component instance. The module is structurally checked against the type
// declared by the component before any core module is compiled or started.
func withCoreModule(iface, name string, wasm []byte) Option {
	module := append([]byte(nil), wasm...)
	return func(c *config) {
		key := mkImportKey(iface, name)
		if _, exists := c.coreModules[key]; exists {
			if c.registrationErr == nil {
				c.registrationErr = fmt.Errorf("component/instance: duplicate host core module registration for %q %q (compatibility key %q)", iface, name, key.iface)
			}
			return
		}
		if c.coreModules == nil {
			c.coreModules = make(map[importKey][]byte)
		}
		c.coreModules[key] = module
	}
}

func validateHostCoreModules(comp *binary.Component, cfg *config) error {
	for _, imported := range comp.Imports {
		if imported.ExternType != 0x05 {
			continue
		}
		typ, err := comp.ResolveType(imported.ExternIndex)
		if err != nil {
			return fmt.Errorf("component/instance: import %q: %w", imported.Name, err)
		}
		instanceType, ok := typ.(binary.InstanceDesc)
		if !ok {
			return fmt.Errorf("component/instance: import %q has type %T, want instance", imported.Name, typ)
		}
		for name, required := range instanceType.CoreModules {
			moduleBytes, ok := cfg.hostCoreModule(imported, name)
			if !ok {
				return fmt.Errorf("component/instance: no host core module registered for %q %q", imported.Name, name)
			}
			if err := binary.ValidateCoreModuleBytes(moduleBytes, required); err != nil {
				return fmt.Errorf("component/instance: host core module %q %q: %w", imported.Name, name, err)
			}
		}
	}
	return nil
}

func (c *config) hostCoreModule(iface binary.Import, name string) ([]byte, bool) {
	module, ok := c.coreModules[mkImportKey(iface.Name, name)]
	if !ok && iface.Implements != "" {
		module, ok = c.coreModules[mkImportKey(iface.Implements, name)]
	}
	return module, ok
}

func (c *config) registerImport(iface, name string, hi *hostImport) {
	key := mkImportKey(iface, name)
	if _, exists := c.imports[key]; exists {
		if c.registrationErr == nil {
			c.registrationErr = fmt.Errorf("component/instance: duplicate host import registration for %q %q (compatibility key %q)", iface, name, key.iface)
		}
		return
	}
	if c.imports == nil {
		c.imports = make(map[importKey]*hostImport)
	}
	hi.byteListArguments = c.byteListArguments
	c.imports[key] = hi
}

func WithByteListArguments(option Option) Option {
	if option == nil {
		return nil
	}
	return func(c *config) {
		previous := c.byteListArguments
		c.byteListArguments = true
		defer func() { c.byteListArguments = previous }()
		option(c)
	}
}

// WithImport registers a Go implementation for a component import. iface is
// the imported interface name (e.g. "test:pkg/host"), name is the function
// name within it (e.g. "log"), and params/results are that function's WIT
// parameter and result types as abi/binary type descriptors (e.g.
// binary.PrimitiveDesc{Prim: "string"}).
func WithImport(iface, name string, fn HostFunc, params, results []binary.TypeDesc) Option {
	return func(c *config) {
		c.registerImport(iface, name, &hostImport{fn: fn, params: params, results: results})
	}
}

// WithCompileCache opts Instantiate into reusing already-compiled core
// modules from cache instead of recompiling (re-JITting) them on every call.
// Pass the SAME *CompileCache across repeated Instantiate calls for the SAME
// component (and the same Runtime -- see CompileCache's doc for the
// Runtime-pairing rule) to skip redundant compilation of its embedded core
// modules; the first Instantiate against a given component populates the
// cache, later ones hit it.
//
// Omitting this option (the default) preserves the exact prior behavior:
// every Instantiate call recompiles its core modules from scratch.
func WithCompileCache(cache *CompileCache) Option {
	return func(c *config) {
		if !c.compileCacheFixed {
			c.compileCache = cache
		}
	}
}

// WithPreparedCompileCache keeps the decoded component and its compiled code
// together when later options configure the guest.
func WithPreparedCompileCache(cache *CompileCache) Option {
	return func(c *config) {
		c.compileCache = cache
		c.compileCacheFixed = true
	}
}

// withResourcesHook registers hook to run against the Instance's
// *handleTable as soon as it is created (before any host func is invoked).
//
// liftHostArgs/lowerHostResults (this file) resolve an own<T>/borrow<T>
// handle <-> host-rep automatically, but only for a func's top-level
// params/results (resolveHandleArg/allocHandleResult, called once per
// top-level entry) -- see their docs. A HostFunc whose own<T> is nested
// inside a composite result (e.g. wasi:filesystem/preopens.get-directories'
// list<tuple<own<descriptor>,string>>, or wasi:filesystem/types'
// [method]descriptor.open-at's result<descriptor,error-code>) must mint that
// handle itself via resources.NewOwn, since nothing upstream will do it for
// a nested position. Such a HostFunc needs its own reference to the same
// per-Instance table, which does not otherwise exist until instantiation
// begins (well after an Option's closures are built) -- withResourcesHook
// is how it gets one. Used by wasi.go's filesystem host funcs; ordinary
// WithImport-registered funcs never need it.
func withResourcesHook(hook func(*handleTable)) Option {
	if hook == nil {
		return nil
	}
	return func(c *config) {
		c.resourceHooks = append(c.resourceHooks, hook)
	}
}

func configureHostResources(cfg *config, resources *handleTable) {
	if cfg.maxHandlesSet {
		_ = resources.SetLimit(cfg.maxHandles)
	}
	for tag, fn := range cfg.hostResDtors {
		resources.registerHostDtor(tag, fn)
	}
	// Report the WIT resource names in handle errors.
	resources.setResourceNames(cfg.resourceTags)
	runResourceHooks(cfg, resources)
}

// runResourceHooks invokes each registered hook on an instance or test
// harness's handle table before a host function can use it.
func runResourceHooks(cfg *config, resources *handleTable) {
	for _, hook := range cfg.resourceHooks {
		if hook != nil {
			hook(resources)
		}
	}
}

// withResourceTag records that the resource named name, exported by
// imported interface iface (e.g. ("wasi:filesystem/types@0.2.3",
// "descriptor")), is the same logical resource an Option's own<T>/
// borrow<T> declarations tag with ResourceType tag.
//
// # Why this mapping has to exist
//
// A resource type has two entirely separate numberings in play at once:
//
//   - The real component binary's own type index (whatever canon.TypeIdx
//     names for a `canon resource.new/drop/rep` core func the GUEST calls
//     directly -- e.g. when its generated bindings drop an owned
//     descriptor handle). This index is specific to one particular .wasm
//     file's type section/alias layout and cannot be known in advance.
//
//   - The caller-chosen ResourceType tag an Option's own<T>/borrow<T>
//     TypeDesc uses (WithImport/withImportCustom): since this package's
//     decoder cannot retain an imported instance type's nested func
//     signatures (see wasi.go's package doc), WithImport's caller supplies
//     the FuncDesc by hand, including a self-chosen, wasm-binary-agnostic
//     resource tag (e.g. wasi.go's wasiOutputStreamResType) -- the SAME
//     tag reused across every host func that mints or resolves a handle
//     for that resource, entirely independent of any one guest binary.
//
// Both numberings key into the very same handleTable (resource.go), which
// cross-checks a handle's minting tag against every later operation's tag
// (mirroring the Canonical ABI's `trap_if(h.rt is not rt)`). Left alone,
// that check trips the moment BOTH numberings touch the same handle: a
// WithImport-registered host func mints an own<descriptor> handle tagged
// with wasi.go's constant, and the guest later drops it via a
// resource.drop canon tagged with the real (unrelated) wasm type index --
// two different numbers naming what both sides intend as the same
// resource. This was invisible until a real guest's compiled glue
// (rustc's wasi_snapshot_preview1 adapter, populating its preopens table)
// actually dropped an owned host-resource handle -- no earlier fixture's
// guest code did.
//
// withResourceTag closes that gap: resourceCanonHostFunc/
// resourceCanonHostFuncGraph, given a resource.new/drop/rep canon, try to
// trace its TypeIdx back to an (iface, name) pair the same way
// importedInterface resolves a lowered import's target (only possible
// when the type index names a type-sort alias exporting from an *imported*
// instance -- see effectiveResourceTypeIdx); if that succeeds and iface+
// name is registered here, the REAL wasm-level index is translated to tag
// before touching resources, so both numberings agree. A resource this
// package doesn't recognize (not registered, or genuinely guest-defined,
// e.g. real_adder's own resource type) falls back to the raw TypeIdx
// unchanged -- exactly today's existing, working behavior.
// withImportCustom registers fn under iface/name with a caller-built
// FuncDesc and Resolver, bypassing synthFuncDesc's flat-only synthesis. It
// lives here rather than with any one host implementation because it reaches
// into config's import map.
func withImportCustom(iface, name string, fn HostFunc, fd binary.FuncDesc, resolve abi.Resolver) Option {
	return func(c *config) {
		c.registerImport(iface, name, &hostImport{fn: fn, customFD: &fd, customResolve: resolve})
	}
}

func withResourceTag(iface, name string, tag uint32) Option {
	return func(c *config) {
		if c.resourceTags == nil {
			c.resourceTags = make(map[importKey]uint32)
		}
		c.resourceTags[mkImportKey(iface, name)] = tag
	}
}

func (c *config) hostResourceTag(iface binary.Import, name string) (uint32, bool) {
	tag, ok := c.resourceTags[mkImportKey(iface.Name, name)]
	if !ok && iface.Implements != "" {
		tag, ok = c.resourceTags[mkImportKey(iface.Implements, name)]
	}
	return tag, ok
}

// Explicit registrations must honor equality bounds, including aliases to
// resources from earlier interfaces. Omitted aliases inherit their identity.
func validateHostResourceEquality(comp *binary.Component, cfg *config) error {
	if len(cfg.resourceTags) == 0 {
		return nil
	}
	for _, imported := range comp.Imports {
		if imported.ExternType != 0x05 {
			continue
		}
		td, err := comp.ResolveType(imported.ExternIndex)
		if err != nil {
			return err
		}
		iface, ok := td.(binary.InstanceDesc)
		if !ok {
			continue
		}
		var localTags map[string]uint32
		for member := range iface.TypeExports {
			actual, supplied := cfg.hostResourceTag(imported, member)
			if !supplied {
				continue
			}
			canonical, outerIndex, outer := iface.CanonicalResourceExport(member)
			var expected uint32
			var known bool
			if outer {
				expected, known = registeredResourceTag(comp, cfg, outerIndex, 0)
			} else if canonical != "" && canonical != member {
				expected, known = cfg.hostResourceTag(imported, canonical)
				if !known {
					expected, known = localTags[canonical]
					if !known {
						if localTags == nil {
							localTags = make(map[string]uint32)
						}
						localTags[canonical] = actual
					}
				}
			}
			if known && actual != expected {
				return fmt.Errorf("component/instance: import %q export %q: mismatched resource types", imported.Name, member)
			}
		}
	}
	for key := range cfg.resourceTags {
		if strings.ContainsRune(key.iface, '#') {
			return validateNestedResourceTags(comp, cfg)
		}
	}
	return nil
}

func validateNestedResourceTags(comp *binary.Component, cfg *config) error {
	for _, alias := range comp.Aliases {
		if alias.Sort != 0x03 || alias.TargetKind != 0x00 {
			continue
		}
		iface, err := importedInterface(comp, alias.InstanceIdx)
		if err != nil || !strings.ContainsRune(iface.Name, '#') {
			continue
		}
		actual, supplied := cfg.hostResourceTag(iface, alias.Name)
		if !supplied {
			continue
		}
		resource, ok := comp.DeclaredResourceExport(alias.InstanceIdx, alias.Name)
		if !ok {
			continue
		}
		expected, known := declaredResourceTag(comp, cfg, resource, 0)
		if known && actual != expected {
			return fmt.Errorf("component/instance: import %q export %q: mismatched resource types", iface.Name, alias.Name)
		}
	}
	return nil
}

// effectiveResourceTypeIdx translates canon.TypeIdx to the caller-chosen
// ResourceType tag registered (via withResourceTag) for the imported
// resource it names, if any; otherwise it returns canon.TypeIdx unchanged.
// See withResourceTag's doc for why this translation must happen at all.
func effectiveResourceTypeIdx(comp *binary.Component, cfg *config, typeIdx uint32) uint32 {
	if len(cfg.resourceTags) == 0 {
		return typeIdx
	}
	if tag, ok := registeredResourceTag(comp, cfg, typeIdx, 0); ok {
		return tag
	}
	return typeIdx
}

func registeredResourceTag(comp *binary.Component, cfg *config, typeIdx uint32, depth int) (uint32, bool) {
	if depth > maxResourceWalkDepth {
		return 0, false
	}
	alias, ok := resourceExportAlias(comp, comp.ResourceDefIndex(typeIdx))
	if !ok {
		return 0, false
	}
	iface, err := importedInterface(comp, alias.InstanceIdx)
	if err != nil {
		return 0, false
	}
	if tag, ok := cfg.hostResourceTag(iface, alias.Name); ok {
		return tag, true
	}
	resource, ok := comp.DeclaredResourceExport(alias.InstanceIdx, alias.Name)
	if !ok {
		return 0, false
	}
	return declaredResourceTag(comp, cfg, resource, depth+1)
}

func declaredResourceTag(comp *binary.Component, cfg *config, resource binary.DeclaredResource, depth int) (uint32, bool) {
	if resource.Name != "" {
		return cfg.hostResourceTag(resource.Interface, resource.Name)
	}
	return registeredResourceTag(comp, cfg, resource.TypeIndex, depth)
}

// resourceTag resolves host registrations before falling back to a composed
// component's own canonical resource types.
func resourceTag(comp *binary.Component, cfg *config, idx uint32) uint32 {
	tag := effectiveResourceTypeIdx(comp, cfg, idx)
	if tag == idx && cfg.resCanon != nil {
		tag = cfg.resCanon(idx)
	}
	return tag
}

// resolveImportedResourceName reports the (imported interface, exported
// resource name) a component type index names, when that index is a
// type-sort alias exporting a name from one of this component's *imported*
// instances -- the shape a real WASI guest's `alias export $ifaceInst
// "descriptor" (type ...)` produces (comp.ResolveType cannot follow this
// alias structurally, per typespace.go's doc, but the alias's own Name +
// InstanceIdx fields are enough to identify which import+name it targets
// without needing the type's full structural definition). Reports ok=false
// for anything else: a locally-defined (guest-owned) resource type, an
// alias of some other shape, or a Component with no TypeSpace (e.g. a
// hand-built test Component that never went through Decode).
func resolveImportedResourceName(comp *binary.Component, typeIdx uint32) (iface, name string, ok bool) {
	im, name, ok := resolveImportedResource(comp, typeIdx)
	return im.Name, name, ok
}

func resolveImportedResource(comp *binary.Component, typeIdx uint32) (iface binary.Import, name string, ok bool) {
	al, ok := resourceExportAlias(comp, typeIdx)
	if !ok {
		return binary.Import{}, "", false
	}
	iface, err := importedInterface(comp, al.InstanceIdx)
	if err != nil {
		return binary.Import{}, "", false
	}
	return iface, al.Name, true
}

func resourceExportAlias(comp *binary.Component, index uint32) (binary.AliasDef, bool) {
	if uint64(index) >= uint64(len(comp.TypeSpace)) {
		return binary.AliasDef{}, false
	}
	entry := comp.TypeSpace[index]
	if entry.Kind != binary.TypeSpaceAlias || uint64(entry.Alias) >= uint64(len(comp.Aliases)) {
		return binary.AliasDef{}, false
	}
	alias := comp.Aliases[entry.Alias]
	return alias, alias.Sort == 0x03 && alias.TargetKind == 0x00
}

// aliasTarget is a resolved (instance index, export name) pair naming what an
// alias brings into scope.
type aliasTarget struct {
	instIdx uint32
	name    string
}

// hostFuncDef is a built host function: its wazy adapter plus the core param
// and result value types it declares (which must match the guest's import).
type hostFuncDef struct {
	fn      api.GoModuleFunction
	params  []api.ValueType
	results []api.ValueType
}

// resourceCanonHostFunc builds the fixed-signature host func for a
// resource.new / resource.drop / resource.rep canon, operating on resources.
// Per the Canonical ABI these three core funcs always take/return plain i32
// handles/reps -- there is no FuncDesc/WIT type involved at this layer (own
// and borrow only appear at the *component* level, in the func types of
// exports/imports that use these canon-produced core funcs) -- so this
// bypasses the abi package entirely and talks to the handle table directly.
func resourceCanonHostFunc(comp *binary.Component, cfg *config, resources *handleTable, name string, canon binary.Canon) (hostFuncDef, error) {
	td, err := comp.ResolveType(canon.TypeIdx)
	if err != nil {
		return hostFuncDef{}, fmt.Errorf("component/instance: inline export %q: canon references type %d: %w", name, canon.TypeIdx, err)
	}
	if _, ok := td.(binary.ResourceDesc); !ok {
		return hostFuncDef{}, fmt.Errorf("component/instance: inline export %q: canon type %d is not a resource type (got %T)", name, canon.TypeIdx, td)
	}
	typeIdx := effectiveResourceTypeIdx(comp, cfg, canon.TypeIdx)

	switch canon.Kind {
	case 0x02: // resource.new: rep:i32 -> handle:i32
		return resourceNewBuiltin(nil, resources, typeIdx), nil

	case 0x03: // resource.drop: handle:i32 -> ()
		fn := api.GoI32ConsumerFunc(func(_ context.Context, handle uint32) error {
			if err := resources.Drop(typeIdx, handle); err != nil {
				return fmt.Errorf("component/instance: resource.drop (type %d): %w", typeIdx, err)
			}
			return nil
		})
		return hostFuncDef{fn: fn, params: []api.ValueType{api.ValueTypeI32}, results: nil}, nil

	case 0x04: // resource.rep: handle:i32 -> rep:i32
		return resourceRepBuiltin(resources, typeIdx), nil

	default:
		return hostFuncDef{}, fmt.Errorf("component/instance: inline export %q: unsupported resource canon kind %#x", name, canon.Kind)
	}
}

func resourceNewBuiltin(in *Instance, resources *handleTable, typeIdx uint32) hostFuncDef {
	fn := api.GoI32UnaryFunc(func(rep uint32) (uint32, error) {
		if in != nil && !in.mayLeave {
			return 0, fmt.Errorf("component/instance: resource.new: cannot leave component instance")
		}
		return resources.TryNewOwn(typeIdx, rep)
	})
	return hostFuncDef{fn: fn, params: []api.ValueType{api.ValueTypeI32}, results: []api.ValueType{api.ValueTypeI32}}
}

func resourceRepBuiltin(resources *handleTable, typeIdx uint32) hostFuncDef {
	fn := api.GoI32UnaryFunc(func(handle uint32) (uint32, error) {
		rep, err := resources.Rep(typeIdx, handle)
		if err != nil {
			return 0, fmt.Errorf("component/instance: resource.rep (type %d): %w", typeIdx, err)
		}
		return rep, nil
	})
	return hostFuncDef{fn: fn, params: []api.ValueType{api.ValueTypeI32}, results: []api.ValueType{api.ValueTypeI32}}
}

// importedInterface resolves an instance index to its imported interface.
// Export declarations introduce another index for the same underlying import.
func importedInterface(comp *binary.Component, instIdx uint32) (binary.Import, error) {
	if len(comp.ComponentInstanceSpace) != 0 {
		index := instIdx
		for depth := 0; depth < 64 && uint64(index) < uint64(len(comp.ComponentInstanceSpace)); depth++ {
			entry := comp.ComponentInstanceSpace[index]
			switch entry.Kind {
			case binary.ComponentInstanceFromImport:
				if uint64(entry.Import) >= uint64(len(comp.Imports)) {
					break
				}
				return comp.Imports[entry.Import], nil
			case binary.ComponentInstanceFromExport:
				if uint64(entry.Export) >= uint64(len(comp.Exports)) {
					break
				}
				index = comp.Exports[entry.Export].ExternIndex
				continue
			case binary.ComponentInstanceFromAlias:
				if uint64(entry.Alias) >= uint64(len(comp.Aliases)) {
					break
				}
				alias := comp.Aliases[entry.Alias]
				if alias.Sort != 0x05 || alias.TargetKind != 0x00 {
					break
				}
				base, err := importedInterface(comp, alias.InstanceIdx)
				if err != nil {
					break
				}
				return base.NestedInstance(alias.Name), nil
			}
			break
		}
		return binary.Import{}, fmt.Errorf("component instance index %d does not identify an imported interface", instIdx)
	}
	count := uint32(0)
	for _, im := range comp.Imports {
		if im.ExternType != 0x05 { // instance
			continue
		}
		if count == instIdx {
			return im, nil
		}
		count++
	}
	return binary.Import{}, fmt.Errorf("component instance index %d out of range of %d imported instances", instIdx, count)
}

func (cfg *config) hostInterfaceFunc(iface binary.Import, name string) *hostImport {
	hi := cfg.imports[mkImportKey(iface.Name, name)]
	if hi == nil && iface.Implements != "" {
		hi = cfg.imports[mkImportKey(iface.Implements, name)]
	}
	return hi
}

// validateShimComponent rejects any nested component that is not a pure
// re-export shim. Its functions come from imports and their re-exports.
func validateShimComponent(nested *binary.Component) error {
	if nested.Start != nil || len(nested.ValueSpace) != 0 {
		return fmt.Errorf("not a pure re-export shim (has a component start or value)")
	}
	if len(nested.CoreModules) > 0 || len(nested.CoreInstances) > 0 || len(nested.Canons) > 0 ||
		len(nested.Instances) > 0 || len(nested.NestedComponents) > 0 {
		return fmt.Errorf("not a pure re-export shim (has core module(s), core instance(s), canon(s), nested instance(s), or further nested component(s))")
	}
	for _, al := range nested.Aliases {
		if al.Sort == 0x01 { // func-sort alias: would occupy the func index space
			return fmt.Errorf("not a pure re-export shim (has a func-sort alias)")
		}
	}
	for _, exp := range nested.Exports {
		if exp.ExternType == 0x05 {
			return fmt.Errorf("instance exports require nested component binding")
		}
	}
	return nil
}

// shimFuncImportNames maps function indices to the original import, including
// aliases introduced by the shim's own export declarations.
func shimFuncImportNames(nested *binary.Component) []string {
	if len(nested.ComponentFuncSpace) == 0 {
		var names []string
		for _, im := range nested.Imports {
			if im.ExternType == 0x01 {
				names = append(names, im.Name)
			}
		}
		return names
	}
	names := make([]string, len(nested.ComponentFuncSpace))
	for index, entry := range nested.ComponentFuncSpace {
		switch entry.Kind {
		case binary.ComponentFuncFromImport:
			if uint64(entry.Import) < uint64(len(nested.Imports)) {
				im := nested.Imports[entry.Import]
				if im.ExternType == 0x01 {
					names[index] = im.Name
				}
			}
		case binary.ComponentFuncFromExport:
			if uint64(entry.Export) < uint64(len(nested.Exports)) {
				exp := nested.Exports[entry.Export]
				if exp.ExternType == 0x01 && uint64(exp.ExternIndex) < uint64(index) {
					names[index] = names[exp.ExternIndex]
				}
			}
		}
	}
	return names
}

// buildHostWrapper builds the wazy GoModuleFunction that adapts a HostFunc to
// the guest's lowered core calling convention: it lifts the flat core args
// (reading strings/lists from the calling module's memory, and resolving
// own<T>/borrow<T> handles to their host rep via resources), calls the
// HostFunc, and lowers the results back into the core return slots (again
// allocating a fresh handle for any own<T>/borrow<T> result).
//
// memOverride/reallocOverride, when non-nil, replace the module wazy passes
// the returned GoModuleFunc at call time as the source of linear memory /
// cabi_realloc for lift/lower, rather than deriving them from that runtime
// caller. Per the Canonical ABI, a canon lower's memory/realloc are static
// options fixed by the component binary (CanonOpt kinds 0x03/0x04) -- they
// need not be, and in a real multi-module graph often are not, the same
// module that literally executes the `call` instruction reaching this func.
// The graph engine's buildCanonHostModule (graph.go) resolves and passes
// these explicitly for exactly that reason: real_hello.component.wasm wires
// its WASI imports through an indirect call-table trampoline module (see
// graph.go's package doc) that has no memory of its own, so relying on the
// runtime caller would silently read/write nothing (see
// canonMemoryAndRealloc). A lowered import whose consumer is a real core
// module with its own memory passes nil, nil, since there the runtime caller
// already is the right module.
func buildHostWrapper(in *Instance, iface, funcName string, hi *hostImport, resources *handleTable, memOverride api.Module, reallocOverride api.Function, encodings ...abi.StringEncoding) (api.GoModuleFunction, []api.ValueType, []api.ValueType, error) {
	encoding := defaultStringEncoding(encodings)
	var fd binary.FuncDesc
	var resolve abi.Resolver
	if hi.customFD != nil {
		fd, resolve = *hi.customFD, hi.customResolve
	} else {
		fd, resolve = synthFuncDesc(hi.params, hi.results)
	}

	rawParams, err := flattenRefs(fd.Params, resolve)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("component/instance: import %q func %q params: %w", iface, funcName, err)
	}
	// Whole-parameter-list spill: beyond MaxFlatParams, abi.FlattenFunc
	// (below) already collapses the core signature to a single i32 pointer
	// into the CALLING module's memory holding the whole param list stored
	// as a tuple (its own "Apply spill-to-memory rules" step) -- the guest
	// side already emits exactly this ABI unconditionally, so the only gap
	// was this wrapper's own arg-reading closure never understanding it (see
	// paramsSpill below and liftHostArgsSpilled). paramTupleDesc's Elements
	// reuse fd.Params' own TypeRefs directly, the same construction
	// instance.go's computeBoundExportABI uses for its (lift-direction)
	// paramTuple.
	paramsSpill := len(rawParams) > abi.MaxFlatParams
	var paramTupleDesc binary.TupleDesc
	if paramsSpill {
		elems := make([]binary.TypeRef, len(fd.Params))
		for i, p := range fd.Params {
			elems[i] = p.Type
		}
		paramTupleDesc = binary.TupleDesc{Elements: elems}
	}
	rawResults, err := flattenResultRefs(fd, resolve)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("component/instance: import %q func %q results: %w", iface, funcName, err)
	}
	// A result wider than MaxFlatResults is not returned on the core stack:
	// per the Canonical ABI's flatten_functype in "lower" context (exactly
	// what abi.FlattenFunc computes below), the guest instead appends one
	// extra i32 out-pointer parameter -- a buffer it already allocated -- and
	// expects the full (non-flat) value Store()d there, with no core return
	// values at all. outPtrIdx names that parameter's position on the
	// incoming stack (the flat width of the real params -- ONE slot when
	// paramsSpill, since the whole list already collapsed to its own
	// pointer -- since the out-pointer is appended after them); -1 means no
	// spilling is needed.
	outPtrIdx := -1
	if len(rawResults) > abi.MaxFlatResults {
		if paramsSpill {
			outPtrIdx = 1
		} else {
			outPtrIdx = len(rawParams)
		}
	}

	coreParams, coreResults, err := abi.FlattenFunc(fd, resolve, "lower")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("component/instance: import %q func %q: flatten: %w", iface, funcName, err)
	}
	apiParams, err := toApiValueTypes(coreParams)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("component/instance: import %q func %q params: %w", iface, funcName, err)
	}
	apiResults, err := toApiValueTypes(coreResults)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("component/instance: import %q func %q results: %w", iface, funcName, err)
	}

	// Precompute the lift/lower plans ONCE, at bind time: the per-param type
	// resolution + flatten + memory/borrow facts, and the result type facts.
	// These are invariant for a fixed import signature, so the per-call closure
	// below skips them entirely (see liftHostArgsPlanned/lowerHostResultsPlanned)
	// -- the guest->host WASI path is the highest-frequency ABI direction and was
	// the only one still re-deriving all of this every call.
	paramPlans, err := buildHostParamPlans(fd, resolve)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("component/instance: import %q func %q params: %w", iface, funcName, err)
	}
	if hi.asyncTarget != nil {
		deferOwnedArgs(paramPlans, resolve)
	}
	resultCount, resultPT, resultUsesMem, nested, err := buildHostResultPlan(fd, resolve)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("component/instance: import %q func %q results: %w", iface, funcName, err)
	}
	moveNestedOwn := hi.asyncTarget != nil && hasNestedOwnedResources(resultPT, resolve)
	if !paramsSpill && outPtrIdx < 0 && resultCount <= 1 {
		if forward := bindFlatIntegerDelegate(in, hi, paramPlans, resultPT, resolve, apiParams, apiResults); forward != nil {
			return forward, apiParams, apiResults, nil
		}
	}

	// The canonical realloc target is fixed at binding time. Guest-to-guest
	// calls retain their allocator's context slots.
	fixedRealloc := abi.Realloc{Call: coreReallocCall(reallocOverride)}
	if hi.asyncTarget == nil {
		fixedRealloc = in.isolateRealloc(fixedRealloc)
	}

	fn := api.GoModuleFunc(func(ctx context.Context, mod api.Module, stack []uint64) {
		requireMayLeave(in, "canon lower")
		if hi.lineage {
			panic(fmt.Errorf("component/instance: host import %q %q: wasm trap: cannot enter component instance", iface, funcName))
		}
		memMod := mod
		if memOverride != nil {
			memMod = memOverride
		}
		var args []abi.Value
		var lent []lentHandle
		var err error
		if paramsSpill {
			args, lent, err = liftHostArgsSpilled(in, paramPlans, paramTupleDesc, resolve, api.DecodeU32(stack[0]), memMod, resources, encoding, hi.byteListArguments)
		} else {
			args, lent, err = liftHostArgsPlanned(in, paramPlans, resolve, stack, memMod, resources, encoding, hi.byteListArguments)
		}
		// Release borrows even if lifting a later argument failed.
		defer func() {
			for _, l := range lent {
				_ = resources.Unlend(l.tag, l.handle) //nolint:errcheck // best-effort release
			}
		}()
		if err != nil {
			panic(fmt.Errorf("component/instance: host import %q %q: %w", iface, funcName, err))
		}
		// A sync canon lower whose callee is an async lift (callback or
		// stackful) is a potential block (docs/component-model-async-
		// stackful-design.md §4.3): a composition delegate
		// (hi.asyncTarget != nil, composition.go's delegatingHostImport)
		// reached from a core module's instantiation-time start function
		// must trap BEFORE the callee's core code ever runs -- the
		// callee's own blockingTask check fires too late (only once its
		// core code actually reaches a blocking builtin, or not at all if
		// it never does). Scoped to the instantiation window
		// (in.sched.instantiating) so host-entry sync invokes of an async
		// export keep today's drive-and-deadlock-detect behavior; zero
		// blast radius outside Instantiate.
		var blockingCaller taskBlocker
		if tgt := hi.asyncTarget; in != nil && tgt != nil && (tgt.be.asyncCallback || tgt.be.stackful) {
			// t.syncImplicit (a REAL plain-sync-lift call chain, installed by
			// invokeEntered whenever this instance's syncTaskNeeded is set --
			// e.g. by binding a thread.* canon, design
			// docs/component-model-async-threads-design-fable.md §8.3) always
			// traps here, matching blockingTask's own classification
			// uniformly: trap-if-block-and-sync's trap-if-sync-call-async1/2
			// (wast:290/292) are plain sync lifts reaching exactly this sync-
			// lower-into-async-lift site. activeTask == nil (no task at all --
			// syncTaskNeeded was never set for this instance) is narrower: it
			// only traps during the instantiation window (a start func can
			// never block); outside instantiation a host-entry sync call with
			// no task keeps the pre-existing drive-and-deadlock-detect
			// behavior other suites rely on.
			if t := in.activeTask; t != nil && t.syncImplicit && in.activeThread == nil {
				// A sync task may enter an async-typed callee when another ready
				// thread of this exact component instance can use the stack. The
				// callee may still finish eagerly, in which case no switch occurs.
				// Ready sibling-instance work is deliberately excluded.
				ready := in.sched.readyForInstance(in)
				if ready == nil {
					panic(fmt.Errorf("component/instance: host import %q %q: cannot block a synchronous task before returning", iface, funcName))
				}
				if blocker, ok := ready.(taskBlocker); ok {
					prepareThreadResume(ctx, blocker, true)
				}
			} else if in.sched.instantiating && t == nil {
				panic(fmt.Errorf("component/instance: host import %q %q: cannot block a synchronous task before returning", iface, funcName))
			}
			// §4.4 (generalized by Feature 1 §1.4): when the CALLER is
			// itself a stackful task, OR a promoted callback task currently
			// inside a segment, route through startDelegatedFromBlocker
			// (parks instead of driving) rather than hi.fn's nested
			// sched.drive, which would frame-hold the caller's own
			// continuation beneath the callee's suspension --
			// async-calls-sync's confirmed livelock. A host-entry sync call
			// or a non-promoted callback-caller's own nested drive is
			// unaffected (t.blocker() nil there) and keeps using hi.fn
			// exactly as before.
			if t := in.activeTask; t != nil {
				blockingCaller = in.currentBlocker()
			}
		}

		// Bracket the actual Go call: this is one of requireSchedulable's
		// (stream_host.go) two "provably on the driving goroutine" cases --
		// a StreamWriter/StreamReader/FutureWriter/FutureReader call made
		// synchronously from inside a sync host import is legal.
		var results []abi.Value
		func() {
			if in != nil {
				in.inHostCall++
				defer func() { in.inHostCall-- }()
			}
			if blockingCaller != nil {
				results, err = startDelegatedFromBlocker(ctx, blockingCaller, hi.asyncTarget, args)
			} else if hi.instanceFn != nil {
				results, err = hi.instanceFn(newHostCall(ctx, in), args)
			} else {
				delegateCtx := ctx
				if tgt := hi.asyncTarget; tgt != nil {
					var active *task
					if in != nil {
						active = in.activeTask
					}
					delegateCtx = resumableTaskContext(ctx, active)
					if tgt.be != nil && !tgt.be.asyncCallback && !tgt.be.stackful {
						delegateCtx = api.SynchronousReentryContext(delegateCtx)
					}
				}
				results, err = hi.fn(delegateCtx, args)
			}
		}()
		if err != nil {
			panic(fmt.Errorf("component/instance: host import %q %q: %w", iface, funcName, err))
		}
		if moveNestedOwn && len(results) == 1 {
			results[0], err = moveNestedOwnedResult(hi.asyncTarget, resources, results[0])
			if err != nil {
				panic(fmt.Errorf("component/instance: host import %q %q result: %w", iface, funcName, err))
			}
		}
		var realloc abi.Realloc
		if resultUsesMem {
			if fixedRealloc.Call != nil {
				realloc = fixedRealloc
				realloc.Ctx = ctx
				if memMod != nil {
					realloc.Memory = memMod.Memory()
				}
			} else if memMod != nil {
				realloc = reallocOf(ctx, memMod)
				if hi.asyncTarget == nil {
					realloc = in.isolateRealloc(realloc)
				}
			}
		}
		realloc.Encoding = encoding
		if err := lowerHostResultsPlanned(ctx, resultCount, resultPT, resultUsesMem, nested, resolve, results, stack, memMod, resources, outPtrIdx, realloc); err != nil {
			panic(fmt.Errorf("component/instance: host import %q %q: %w", iface, funcName, err))
		}
	})
	// For an unbound synchronous adapter, Go executes through the shim.
	// Direct forwarding through that path regresses hot HTTP field calls on Go.
	if memOverride == nil && runtime.Compiler != "tinygo" {
		return fn, apiParams, apiResults, nil
	}
	return bindHostWrapperMemory(fn, hi, memOverride, paramsSpill || outPtrIdx >= 0 || resultUsesMem, paramPlans), apiParams, apiResults, nil
}

func bindHostWrapperMemory(fn api.GoModuleFunc, hi *hostImport, memory api.Module, needsMemory bool, params []hostParamPlan) api.GoModuleFunction {
	if hi.asyncTarget != nil {
		return fn
	}
	if memory == nil {
		if needsMemory {
			return fn
		}
		for _, plan := range params {
			if plan.usesMem {
				return fn
			}
		}
	}
	return api.GoStackFunc(func(ctx context.Context, stack []uint64) {
		fn(ctx, memory, stack)
	})
}

// synthFuncDesc builds a binary.FuncDesc plus a resolver from the caller's
// param/result type descriptors, so the abi package's FuncDesc-based
// operations (FlattenFunc, LiftFlat, LowerFlat) can be reused unchanged.
// Composite (non-primitive) descriptors are placed in a local type table the
// resolver closes over.
func synthFuncDesc(params, results []binary.TypeDesc) (binary.FuncDesc, abi.Resolver) {
	var table []binary.TypeDesc
	mkRef := func(td binary.TypeDesc) binary.TypeRef {
		if p, ok := td.(binary.PrimitiveDesc); ok {
			return binary.TypeRef{Primitive: p.Prim}
		}
		idx := uint32(len(table))
		table = append(table, td)
		return binary.TypeRef{TypeIndex: &idx}
	}

	fd := binary.FuncDesc{}
	for i, p := range params {
		fd.Params = append(fd.Params, binary.FuncParam{Name: fmt.Sprintf("p%d", i), Type: mkRef(p)})
	}
	for i, rres := range results {
		fd.Results.Named = append(fd.Results.Named, binary.FuncResult{Name: fmt.Sprintf("r%d", i), Type: mkRef(rres)})
	}
	resolve := func(idx uint32) binary.TypeDesc {
		if int(idx) >= len(table) {
			return nil
		}
		return table[idx]
	}
	return fd, resolve
}

// flattenRefs concatenates the flat core types of each param.
func flattenRefs(params []binary.FuncParam, resolve abi.Resolver) ([]string, error) {
	var out []string
	for _, p := range params {
		pt, err := resolveTypeRef(&p.Type, resolve)
		if err != nil {
			return nil, err
		}
		f, err := abi.Flatten(pt, resolve)
		if err != nil {
			return nil, err
		}
		out = append(out, f...)
	}
	return out, nil
}

// flattenResultRefs concatenates the flat core types of each result.
func flattenResultRefs(fd binary.FuncDesc, resolve abi.Resolver) ([]string, error) {
	var out []string
	for _, ref := range funcResultTypeRefs(fd) {
		rt, err := resolveTypeRef(&ref, resolve)
		if err != nil {
			return nil, err
		}
		f, err := abi.Flatten(rt, resolve)
		if err != nil {
			return nil, err
		}
		out = append(out, f...)
	}
	return out, nil
}

// hostParamPlan is the bind-time-precomputed lift plan for one host-import
// param: the type resolution, flattening, memory-need and borrow bookkeeping
// that liftHostArgs otherwise re-derives on every guest->host call, hoisted out
// of the hot path (buildHostWrapper computes these once; see liftHostArgsPlanned).
type hostParamPlan struct {
	pt         binary.TypeDesc
	flat       []string // precomputed abi.Flatten(pt)
	scalar     string   // primitive name when it lifts directly from one core value
	usesMem    bool
	hasHandles bool
	deferOwn   bool
	byteList   bool
}

// Delegates keep the caller's handles live until the callee's arguments have
// been lowered successfully, including any borrow handles it needs to mint.
func deferOwnedArgs(plans []hostParamPlan, resolve abi.Resolver) {
	for i := range plans {
		p := &plans[i]
		p.deferOwn = p.hasHandles && typeContainsHandle(p.pt, resolve, 0, ownedResource)
	}
}

// buildHostParamPlans precomputes the per-param lift plan for fd. Errors
// (type-resolve / flatten) surface here at bind time, exactly where
// flattenRefs already validates the same params.
func buildHostParamPlans(fd binary.FuncDesc, resolve abi.Resolver) ([]hostParamPlan, error) {
	plans := make([]hostParamPlan, len(fd.Params))
	for i := range fd.Params {
		pt, err := resolveTypeRef(&fd.Params[i].Type, resolve)
		if err != nil {
			return nil, fmt.Errorf("param %d: %w", i, err)
		}
		flat, err := abi.Flatten(pt, resolve)
		if err != nil {
			return nil, fmt.Errorf("param %d: %w", i, err)
		}
		plans[i] = hostParamPlan{pt: pt, flat: flat, usesMem: usesMemory(pt, resolve),
			hasHandles: typeContainsResource(pt, resolve, 0), byteList: abi.IsByteList(pt, resolve)}
		if scalar, ok := pt.(binary.PrimitiveDesc); ok && len(flat) == 1 {
			plans[i].scalar = scalar.Prim
		}
	}
	return plans, nil
}

// liftHostArgs lifts the flat core arguments on the stack into component-level
// argument values, per fd's parameter types. Convenience entry (used by tests
// and non-hot callers) that builds the param plans then defers to
// liftHostArgsPlanned; the hot guest->host wrapper builds the plans once at bind
// time instead (see buildHostWrapper).
func liftHostArgs(in *Instance, fd binary.FuncDesc, resolve abi.Resolver, stack []uint64, mod api.Module, resources *handleTable) ([]abi.Value, []lentHandle, error) {
	plans, err := buildHostParamPlans(fd, resolve)
	if err != nil {
		return nil, nil, err
	}
	return liftHostArgsPlanned(in, plans, resolve, stack, mod, resources, abi.UTF8, false)
}

// liftHostArgsPlanned is liftHostArgs with the per-param resolve/flatten/
// memory/borrow facts precomputed (plans). own<T>/borrow<T> params are lifted
// by abi as a bare handle (uint32, per abi.Value's documented mapping); this
// then resolves that handle to the host rep it names via resources, so the
// HostFunc receives the rep, not the raw handle -- see resolveHandleArg.
// resolve is still needed for LiftFlat's composite tree-walk.
func liftHostArgsPlanned(in *Instance, plans []hostParamPlan, resolve abi.Resolver, stack []uint64, mod api.Module, resources *handleTable, encoding abi.StringEncoding, byteLists bool) ([]abi.Value, []lentHandle, error) {
	var mem []byte
	var memAvailable bool
	args := make([]abi.Value, len(plans))
	var lent []lentHandle
	lend := func(tag, handle uint32) {
		if err := resources.Lend(tag, handle); err == nil {
			lent = append(lent, lentHandle{tag, handle})
		}
	}
	pos := 0
	for i := range plans {
		pp := &plans[i]
		if pp.usesMem && !memAvailable {
			mem, memAvailable = memoryBytesOf(mod)
			if !memAvailable {
				return nil, lent, fmt.Errorf("param %d requires linear memory (string/list), but the calling module has none", i)
			}
		}
		end := pos + len(pp.flat)
		if end > len(stack) {
			return nil, lent, fmt.Errorf("param %d: core stack underflow (need %d values, have %d)", i, end, len(stack))
		}
		v, err := pp.liftFlat(encoding, stack[pos:end], resolve, mem, byteLists)
		if err != nil {
			return nil, lent, fmt.Errorf("param %d: lift: %w", i, err)
		}
		// Lifting a borrow<T> arg lends the resource for the call's duration, so
		// taking an own<T> of the SAME resource later in this arg list (or the
		// call) traps -- "cannot remove owned resource while borrowed". The lend
		// is released after the call (see the wrapper's Unlend). Done before
		// resolveHandleArg so a same-arg-list own-take sees the lend.
		v, err = pp.liftHandles(in, resources, resolve, v, lend)
		if err != nil {
			return nil, lent, fmt.Errorf("param %d: %w", i, err)
		}
		args[i] = v
		pos = end
	}
	return args, lent, nil
}

func (p *hostParamPlan) liftFlat(encoding abi.StringEncoding, stack []uint64, resolve abi.Resolver, mem []byte, byteLists bool) (abi.Value, error) {
	if byteLists && p.byteList {
		return abi.LiftByteList(mem, uint32(stack[0]), uint32(stack[1]))
	}
	if p.scalar != "" {
		return abi.LiftScalarPrimitive(abi.CoreValue{Kind: p.flat[0], Bits: stack[0]}, p.scalar)
	}
	return encoding.LiftFlatStack(stack, p.flat, p.pt, resolve, mem)
}

// liftHostArgsSpilled is liftHostArgsPlanned's counterpart for a param list
// that flattens beyond abi.MaxFlatParams (see paramsSpill's construction in
// buildHostWrapper): the core func's one real param is a pointer into the
// CALLING module's memory holding the whole param list stored as a tuple,
// mirroring the LIFT side's whole-parameter-list spill (boundExport.
// paramsSpill/lowerParams's abi.SpillValue) in reverse -- this reads the
// tuple back out of memory instead of writing it, since this wrapper is the
// LOWER side receiving a caller's already-spilled args. Per-param
// post-processing (borrow lend, resolveHandleArg) is identical to
// liftHostArgsPlanned's, just sourced from the loaded tuple's elements
// instead of per-plan LiftFlat calls -- see async_host_import.go's
// liftAsyncHostArgsSpilled for the async-lower twin of this function.
func liftHostArgsSpilled(in *Instance, plans []hostParamPlan, tupleDesc binary.TupleDesc, resolve abi.Resolver, ptr uint32, mod api.Module, resources *handleTable, encoding abi.StringEncoding, byteLists bool) ([]abi.Value, []lentHandle, error) {
	mem, memAvailable := memoryBytesOf(mod)
	if !memAvailable {
		return nil, nil, fmt.Errorf("parameter list spills to memory (flattens beyond the flat limit), but the calling module has no memory")
	}
	tupleVal, err := encoding.LoadArgumentTuple(mem, ptr, tupleDesc, resolve, byteLists)
	if err != nil {
		return nil, nil, fmt.Errorf("spilled parameter list: %w", err)
	}
	raw, ok := tupleVal.([]abi.Value)
	if !ok || len(raw) != len(plans) {
		return nil, nil, fmt.Errorf("spilled parameter list: expected %d value(s), got %T", len(plans), tupleVal)
	}
	args := make([]abi.Value, len(plans))
	var lent []lentHandle
	lend := func(tag, handle uint32) {
		if err := resources.Lend(tag, handle); err == nil {
			lent = append(lent, lentHandle{tag, handle})
		}
	}
	for i := range plans {
		pp := &plans[i]
		v := raw[i]
		v, err = pp.liftHandles(in, resources, resolve, v, lend)
		if err != nil {
			return nil, lent, fmt.Errorf("param %d: %w", i, err)
		}
		args[i] = v
	}
	return args, lent, nil
}

// lentHandle records a borrow<T> arg's resource lend so the host wrapper can
// release it (Unlend) once the call returns.
type lentHandle struct {
	tag    uint32
	handle uint32
}

func (p *hostParamPlan) liftHandles(in *Instance, resources *handleTable, resolve abi.Resolver, value abi.Value, lend func(tag, handle uint32)) (abi.Value, error) {
	if !p.hasHandles {
		return value, nil
	}
	return walkHandleValue(value, p.pt, resolve, func(v abi.Value, t binary.TypeDesc, _ int) (abi.Value, error) {
		if own, ok := t.(binary.OwnDesc); ok && p.deferOwn {
			handle, ok := v.(uint32)
			if !ok {
				return nil, fmt.Errorf("own<%s> arg: expected a uint32 handle, got %T", resources.shortTypeName(own.ResourceType), v)
			}
			return pendingOwnedArg{source: resources, tag: own.ResourceType, handle: handle}, nil
		}
		if b, ok := t.(binary.BorrowDesc); ok {
			if h, ok := v.(uint32); ok {
				lend(b.ResourceType, h)
			}
		}
		return resolveHandleArg(in, resources, nil, resolve, t, v)
	}, 0)
}

// resolveHandleArg translates a lifted own<T>/borrow<T> argument -- a bare
// guest handle (uint32), per abi's own/borrow-as-i32 mapping -- into the host
// rep it names, via resources. own consumes the handle (ownership transfers
// to the host, mirroring lift_own); borrow only reads it (lift_borrow),
// leaving the handle valid in the guest's table. Any other type passes v
// through unchanged.
//
// in is the owning Instance, threaded through only so a StreamDesc/FutureDesc
// case (Phase 2) can build a *StreamReader/*FutureReader that knows which
// instance's scheduler it belongs to (requireSchedulable, stream_host.go).
// nil is safe: requireSchedulable treats a nil Instance as unchecked, which
// only pure resource-handle unit tests (no stream/future args) ever hit.
func resolveHandleArg(in *Instance, resources *handleTable, canon func(uint32) uint32, resolve abi.Resolver, pt binary.TypeDesc, v abi.Value) (abi.Value, error) {
	tag := func(rt uint32) uint32 {
		if canon != nil {
			return canon(rt)
		}
		return rt
	}
	switch d := pt.(type) {
	case binary.OwnDesc:
		h, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("own<%s> arg: expected a uint32 handle, got %T", resources.shortTypeName(tag(d.ResourceType)), v)
		}
		rep, err := resources.TakeOwn(tag(d.ResourceType), h)
		if err != nil {
			return nil, fmt.Errorf("own<%s> arg: %w", resources.shortTypeName(tag(d.ResourceType)), err)
		}
		return rep, nil
	case binary.BorrowDesc:
		h, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("borrow<%s> arg: expected a uint32 handle, got %T", resources.shortTypeName(tag(d.ResourceType)), v)
		}
		rep, err := resources.Rep(tag(d.ResourceType), h)
		if err != nil {
			return nil, fmt.Errorf("borrow<%s> arg: %w", resources.shortTypeName(tag(d.ResourceType)), err)
		}
		return rep, nil

	case binary.StreamDesc:
		// A stream<T> import ARG lift takes (removes) the guest's readable
		// end and hands the host a *StreamReader wrapping its shared object
		// -- the host is now "the other end" (design doc §2.2/§3.1). Needs
		// an *Instance for the reader's requireSchedulable bracket, so this
		// case is a no-op when resources belongs to a resources-only test
		// harness with no owning Instance (inst is nil): callers that reach
		// this path for real always have one (liftHostArgsPlanned/
		// liftAsyncHostArgsPlanned pass the owning Instance via resolveHandleArgInst).
		h, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("stream arg: expected a uint32 handle, got %T", v)
		}
		var elemDesc binary.TypeDesc
		if d.Element != nil {
			var eerr error
			if elemDesc, eerr = resolveTypeRef(d.Element, resolve); eerr != nil {
				return nil, fmt.Errorf("stream arg: element type: %w", eerr)
			}
		}
		shared, err := takeReadableStreamEnd(in, resources, resolve, elemDesc, h)
		if err != nil {
			return nil, fmt.Errorf("stream arg: %w", err)
		}
		return &StreamReader{in: in, shared: shared, state: copyIdle}, nil

	case binary.FutureDesc:
		h, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("future arg: expected a uint32 handle, got %T", v)
		}
		var elemDesc binary.TypeDesc
		if d.Element != nil {
			var eerr error
			if elemDesc, eerr = resolveTypeRef(d.Element, resolve); eerr != nil {
				return nil, fmt.Errorf("future arg: element type: %w", eerr)
			}
		}
		shared, err := takeReadableFutureEnd(in, resources, resolve, elemDesc, h)
		if err != nil {
			return nil, fmt.Errorf("future arg: %w", err)
		}
		return &FutureReader{in: in, shared: shared, state: copyIdle}, nil

	case binary.PrimitiveDesc:
		if d.Prim != "error-context" {
			return v, nil
		}
		h, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("error-context arg: expected a uint32 handle, got %T", v)
		}
		// Lift is a GET, not a remove: the sender keeps its own handle.
		raw, ok2 := resources.getEntry(h)
		ec, isEC := raw.(*errorContext)
		if !ok2 || !isEC {
			return nil, fmt.Errorf("error-context arg: handle %d is not an error-context", h)
		}
		return ec, nil

	default:
		return v, nil
	}
}

// allocHandleResult translates a HostFunc's own<T>/borrow<T> result -- a
// host rep (uint32) -- into a freshly minted guest handle for it, via
// resources (mirrors lower_own / lower_borrow). Any other type passes v
// through unchanged.
func allocHandleResult(resources *handleTable, rt binary.TypeDesc, v abi.Value) (abi.Value, error) {
	switch d := rt.(type) {
	case binary.OwnDesc:
		rep, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("own<%d> result: expected a uint32 rep, got %T", d.ResourceType, v)
		}
		return resources.TryNewOwn(d.ResourceType, rep)
	case binary.BorrowDesc:
		rep, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("borrow<%d> result: expected a uint32 rep, got %T", d.ResourceType, v)
		}
		return resources.TryNewBorrow(d.ResourceType, rep)

	case binary.StreamDesc:
		// An import's stream<T> RESULT: the host CREATED the stream (via
		// NewStream, whose second return value is the *sharedStream
		// identity) and hands it to the guest -- mint a fresh readable end
		// in the guest's table (mirrors lower_stream). Also accepts a
		// *StreamReader directly (a reader the host is transferring away),
		// per the design doc's "(or a writer-created reader arg)" note.
		var shared *sharedStream
		switch sv := v.(type) {
		case *sharedStream:
			shared = sv
		case *StreamReader:
			shared = sv.shared
		default:
			return nil, fmt.Errorf("stream result: expected a *sharedStream (from NewStream) or *StreamReader, got %T", v)
		}
		return resources.addEntry(&streamEnd{side: sideReadable, state: copyIdle, shared: shared})

	case binary.FutureDesc:
		var shared *sharedFuture
		switch sv := v.(type) {
		case *sharedFuture:
			shared = sv
		case *FutureReader:
			shared = sv.shared
		default:
			return nil, fmt.Errorf("future result: expected a *sharedFuture (from NewFuture) or *FutureReader, got %T", v)
		}
		return resources.addEntry(&futureEnd{side: sideReadable, state: copyIdle, shared: shared})

	case binary.PrimitiveDesc:
		if d.Prim != "error-context" {
			return v, nil
		}
		switch ev := v.(type) {
		case *errorContext:
			return resources.addEntry(ev)
		case string:
			return resources.addEntry(&errorContext{debugMessage: ev})
		default:
			return nil, fmt.Errorf("error-context result: expected a *errorContext or string, got %T", v)
		}

	default:
		return v, nil
	}
}

func lowerHostValue(resources *handleTable, rt binary.TypeDesc, value abi.Value, resolve abi.Resolver, nested bool) (abi.Value, error) {
	if !nested {
		return allocHandleResult(resources, rt, value)
	}
	return walkHandleValue(value, rt, resolve, func(v abi.Value, t binary.TypeDesc, _ int) (abi.Value, error) {
		switch t.(type) {
		case binary.OwnDesc, binary.BorrowDesc:
			// Nested resources are explicit handles supplied by the host.
			return v, nil
		default:
			return allocHandleResult(resources, t, v)
		}
	}, 0)
}

// lowerHostResults lowers the HostFunc's result values back into the core
// return slots at the front of the stack, per fd's result types. An
// own<T>/borrow<T> result is expected as a host rep (uint32) and is
// allocated a fresh guest handle via resources before being lowered -- see
// allocHandleResult. outPtrIdx, when >= 0, names the stack slot holding the
// out-pointer buildHostWrapper's caller pre-computed for a result too wide
// to return flat (see its doc): the result is Store()d into guest memory
// there instead of written to the (in that case, empty) core return slots.
// realloc, when non-nil, overrides the default reallocOf(ctx, mod) (see
// buildHostWrapper's memOverride/reallocOverride doc for why a caller in a
// multi-module graph may need to supply the canon's own declared realloc
// rather than deriving one from mod).
func lowerHostResults(ctx context.Context, fd binary.FuncDesc, resolve abi.Resolver, results []abi.Value, stack []uint64, mod api.Module, resources *handleTable, outPtrIdx int, realloc abi.Realloc) error {
	resultCount, rt, resultUsesMem, nested, err := buildHostResultPlan(fd, resolve)
	if err != nil {
		return err
	}
	return lowerHostResultsPlanned(ctx, resultCount, rt, resultUsesMem, nested, resolve, results, stack, mod, resources, outPtrIdx, realloc)
}

// buildHostResultPlan precomputes the result-lower facts for fd: the declared
// result count, and (when exactly one) the resolved result type and whether it
// needs linear memory. resultCount 0 or >1 is left for lowerHostResultsPlanned
// to handle at call time, exactly as before (the >1 case is a milestone limit,
// not a bind-time error).
func buildHostResultPlan(fd binary.FuncDesc, resolve abi.Resolver) (resultCount int, rt binary.TypeDesc, usesMem, nested bool, err error) {
	refs := funcResultTypeRefs(fd)
	resultCount = len(refs)
	if resultCount != 1 {
		return resultCount, nil, false, false, nil
	}
	rt, err = resolveTypeRef(&refs[0], resolve)
	if err != nil {
		return resultCount, nil, false, false, fmt.Errorf("result: %w", err)
	}
	return resultCount, rt, usesMemory(rt, resolve), typeContainsAsyncValueNested(rt, resolve, 0), nil
}

// lowerHostResultsPlanned is lowerHostResults with the result count / resolved
// type / memory-need precomputed (see buildHostResultPlan). resolve is still
// needed for LowerFlat/Store's composite tree-walk.
func lowerHostResultsPlanned(ctx context.Context, resultCount int, rt binary.TypeDesc, resultUsesMem, nested bool, resolve abi.Resolver, results []abi.Value, stack []uint64, mod api.Module, resources *handleTable, outPtrIdx int, realloc abi.Realloc) error {
	if len(results) != resultCount {
		return fmt.Errorf("returned %d result(s), but the import declares %d", len(results), resultCount)
	}
	if resultCount == 0 {
		return nil
	}
	if resultCount > 1 {
		return fmt.Errorf("declares %d results; multiple host-func results are not supported by this milestone", resultCount)
	}

	// A result with neither arm carrying a payload returns one i32.
	// Write that discriminant directly instead of flattening the type and
	// allocating a temporary core value slice.
	if desc, ok := rt.(binary.ResultDesc); ok && desc.Ok == nil && desc.Err == nil && outPtrIdx < 0 {
		value, ok := results[0].(abi.ResultValue)
		if !ok {
			return fmt.Errorf("result: lower: lowerFlat result: expected ResultValue, got %T", results[0])
		}
		if len(stack) == 0 {
			return fmt.Errorf("result: core stack overflow (need 1 values, have 0)")
		}
		stack[0] = 0
		if value.IsErr {
			stack[0] = 1
		}
		return nil
	}

	var mem []byte
	var memAvailable bool
	if resultUsesMem || outPtrIdx >= 0 {
		mem, memAvailable = memoryBytesOf(mod)
		if resultUsesMem && !memAvailable {
			return fmt.Errorf("result requires linear memory (string/list), but the calling module has none")
		}
	}
	resultVal, err := lowerHostValue(resources, rt, results[0], resolve, nested)
	if err != nil {
		return fmt.Errorf("result: %w", err)
	}
	if resultUsesMem && realloc.Call == nil {
		allocator := reallocOf(ctx, mod)
		allocator.Encoding = realloc.Encoding
		realloc = allocator
	}

	if outPtrIdx >= 0 {
		if !memAvailable {
			return fmt.Errorf("result must be returned via a memory pointer (too wide to flatten), but the calling module has no memory")
		}
		if outPtrIdx >= len(stack) {
			return fmt.Errorf("result: out-pointer stack slot %d out of range (stack has %d value(s))", outPtrIdx, len(stack))
		}
		ptr := api.DecodeU32(stack[outPtrIdx])
		if err := abi.Store(mem, ptr, rt, resultVal, resolve, realloc); err != nil {
			return fmt.Errorf("result: store spilled result: %w", err)
		}
		return nil
	}

	flat, err := abi.LowerFlat(resultVal, rt, resolve, realloc, mem)
	if err != nil {
		return fmt.Errorf("result: lower: %w", err)
	}
	for k, cv := range flat {
		if k >= len(stack) {
			return fmt.Errorf("result: core stack overflow (need %d values, have %d)", len(flat), len(stack))
		}
		stack[k] = cv.Bits
	}
	return nil
}

// toApiValueTypes maps flat core type names to wazy api.ValueTypes. An empty
// input maps to nil (wazy's convention for no params / no results).
func toApiValueTypes(kinds []string) ([]api.ValueType, error) {
	if len(kinds) == 0 {
		return nil, nil
	}
	out := make([]api.ValueType, len(kinds))
	for i, k := range kinds {
		switch k {
		case "i32":
			out[i] = api.ValueTypeI32
		case "i64":
			out[i] = api.ValueTypeI64
		case "f32":
			out[i] = api.ValueTypeF32
		case "f64":
			out[i] = api.ValueTypeF64
		default:
			return nil, fmt.Errorf("unknown core type %q", k)
		}
	}
	return out, nil
}
