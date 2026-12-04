package instance

import (
	"context"
	"fmt"
	"reflect"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
	api "github.com/wago-org/component-model/internal/engine"
)

// Composed components keep separate handle tables. A resource's origin
// identifies its defining instance and type, even when that resource appears
// under several names. The linker translates those names to local tags and
// binds the defining destructor wherever the resource can be dropped.

// resolveDefinedResourceDtors resolves the guest destructor for every resource
// this component DEFINES (a type-section ResourceDesc that declares a dtor func
// index), keyed by that resource's TypeSpace definition index. Best-effort: a
// dtor whose core func can't be resolved is skipped rather than failing
// instantiation (it simply won't run on drop). Returns nil when the component
// defines no destructor-bearing resource.
func resolveDefinedResourceDtors(comp *binary.Component, coreFuncTarget func(int) (api.Module, string, error)) (map[uint32]func() api.Function, error) {
	var out map[uint32]func() api.Function
	for idx, entry := range comp.TypeSpace {
		if entry.Kind != binary.TypeSpaceDef || int(entry.Def) >= len(comp.Types) {
			continue
		}
		rd, ok := comp.Types[entry.Def].Descriptor.(binary.ResourceDesc)
		if !ok || rd.Dtor == nil {
			continue
		}
		dtorIdx := int(*rd.Dtor)
		if dtorIdx < 0 || dtorIdx >= len(comp.CoreFuncSpace) {
			return nil, fmt.Errorf("component/instance: resource type %d declares destructor core function %d, but the core function index space has %d entries", idx, dtorIdx, len(comp.CoreFuncSpace))
		}
		if out == nil {
			out = make(map[uint32]func() api.Function)
		}
		// Lazy: the dtor's core module may not be instantiated at registration
		// (it is by drop time -- see handleTable.dtors).
		out[uint32(idx)] = func() api.Function {
			mod, name, err := coreFuncTarget(dtorIdx)
			if err != nil {
				return nil
			}
			return mod.ExportedFunction(name)
		}
	}
	return out, nil
}

// exportedResourceDefs returns, for a component, each resource it EXPORTS by
// name mapped to its canonical definition index (ResourceDefIndex of the type
// the export names). Used to line a provider's exported resources up with an
// importer's imports of the same name.
func exportedResourceDefs(comp *binary.Component) map[string]uint32 {
	var out map[string]uint32
	for _, exp := range comp.Exports {
		if exp.ExternType != 0x03 { // type export
			continue
		}
		if td, err := comp.ResolveType(exp.ExternIndex); err != nil {
			continue
		} else if _, ok := td.(binary.ResourceDesc); !ok {
			continue
		}
		if out == nil {
			out = make(map[string]uint32)
		}
		out[exp.Name] = comp.ResourceDefIndex(exp.ExternIndex)
	}
	return out
}

// importedResourceIndices returns, for a component, each resource it IMPORTS
// through the instance named importName mapped to the local TypeSpace index that
// names it (a type-sort export alias into that imported instance). That index is
// the one the importer's own resource.drop / own<R> / borrow<R> reference.
func importedResourceIndices(comp *binary.Component, importName string, nextSynthetic *uint32) map[string]uint32 {
	var out map[string]uint32
	for idx := range comp.TypeSpace {
		iface, name, ok := resolveImportedResourceName(comp, uint32(idx))
		if !ok || iface != importName {
			continue
		}
		if out == nil {
			out = make(map[string]uint32)
		}
		if _, seen := out[name]; !seen {
			out[name] = uint32(idx)
		}
	}
	// An inline instance type keeps its resource indices in InstanceDesc's
	// local type space rather than introducing component TypeSpace aliases.
	// Allocate one runtime tag per canonical local resource, shared by all of
	// its eq-bound export names and distinct across imported instances.
	if len(out) != 0 {
		return out
	}
	for _, im := range comp.Imports {
		if im.ExternType != 0x05 || im.Name != importName {
			continue
		}
		td, err := comp.ResolveType(im.ExternIndex)
		desc, ok := td.(binary.InstanceDesc)
		if err != nil || !ok {
			continue
		}
		tags := make(map[string]uint32)
		for name := range desc.TypeExports {
			canonical, _, outer := desc.CanonicalResourceExport(name)
			if outer || canonical == "" {
				continue
			}
			tag, ok := tags[canonical]
			if !ok {
				tag = *nextSynthetic
				*nextSynthetic++
				tags[canonical] = tag
			}
			if out == nil {
				out = make(map[string]uint32)
			}
			out[name] = tag
		}
	}
	return out
}

// Forward the declared exports of an imported host interface under the child's
// argument name. Each child still has its own resource handle table.
func forwardHostInterface(comp *binary.Component, index uint32, members []string, outer *config, owner *Instance, source binary.Import, child *config, name string, depth int) error {
	if depth > 64 {
		return fmt.Errorf("host interface %q is nested too deeply", source.Name)
	}
	iface, ok := comp.DeclaredInstanceType(index, members)
	if !ok {
		return fmt.Errorf("host interface %q has no declared instance type", source.Name)
	}
	child.hostState = outer.hostState
	for member := range iface.Exports {
		if imp := outer.hostInterfaceFunc(source, member); imp != nil {
			child.imports[mkImportKey(name, member)] = imp
		}
	}
	for member := range iface.CoreModules {
		if module, ok := outer.hostCoreModule(source, member); ok {
			child.coreModules[mkImportKey(name, member)] = module
		}
	}
	for resource := range iface.TypeExports {
		if tag, ok := outer.hostResourceTag(source, resource); ok {
			forwardHostResource(outer, owner, child, name, resource, tag)
		}
	}
	for member := range iface.InstanceExports {
		if err := forwardHostInterface(comp, index, append(members, member), outer, owner, source.NestedInstance(member), child, instanceExportKey(name, member), depth+1); err != nil {
			return err
		}
	}
	return nil
}

func forwardHostResource(outer *config, owner *Instance, child *config, iface, resource string, tag uint32) {
	bindResourceName(child, iface, resource, tag)
	origin, ok := outer.resourceOrigin[tag]
	if !ok {
		origin = resourceIdentity{def: owner, tag: tag}
	}
	child.resourceOrigin[tag] = origin
	if drop := outer.hostResDtors[tag]; drop != nil {
		child.hostResDtors[tag] = drop
	}
}

func bindResourceName(child *config, iface, resource string, tag uint32) {
	if child.resourceTags == nil {
		child.resourceTags = make(map[importKey]uint32)
	}
	child.resourceTags[mkImportKey(iface, resource)] = tag
}

func bindGuestResourceName(child *config, iface, resource string, origin resourceIdentity, nextTag *uint32) {
	tag, exists := resourceTagForOrigin(child.resourceOrigin, origin)
	if !exists {
		tag = *nextTag
		*nextTag++
		bindResourceOrigin(child, tag, origin)
	}
	bindResourceName(child, iface, resource, tag)
}

func forwardRegisteredResource(owner *Instance, child *config, iface, resource string, tag uint32, nextTag *uint32) {
	origin := owner.originOf(tag)
	if origin.isGuestDefinition() {
		bindGuestResourceName(child, iface, resource, origin, nextTag)
	} else {
		forwardHostResource(owner.hostResourceConfig, owner, child, iface, resource, tag)
	}
}

// Find the instantiated component and imported interface behind an aliased
// instance export. Guest resources need a tag in the new consumer's table.
func forwardReexportedResources(comp *binary.Component, instances map[int]*Instance, index uint32, owner *Instance, child *config, name string, nextTag *uint32, depth int) bool {
	if depth >= 64 {
		return false
	}
	if owner != nil && forwardDeclaredResources(comp, index, nil, owner, child, name, nextTag, depth) {
		return true
	}
	if uint64(index) >= uint64(len(comp.ComponentInstanceSpace)) {
		return false
	}
	entry := comp.ComponentInstanceSpace[index]
	switch entry.Kind {
	case binary.ComponentInstanceFromDefinition:
		if owner == nil || uint64(entry.Instance) >= uint64(len(comp.Instances)) {
			break
		}
		inline := comp.Instances[entry.Instance]
		if inline.Kind != 0x01 {
			break
		}
		for _, member := range inline.Exports {
			switch member.Sort {
			case 0x03: // type
				if tag, ok := registeredResourceTag(comp, owner.hostResourceConfig, member.SortIdx, 0); ok {
					forwardRegisteredResource(owner, child, name, member.Name, tag, nextTag)
					continue
				}
				origin, found := siblingResourceOrigin(comp, instances, member.SortIdx)
				if !found {
					origin = owner.originOf(owner.canonTag(member.SortIdx))
				}
				if origin.isGuestDefinition() {
					bindGuestResourceName(child, name, member.Name, origin, nextTag)
				}
			case 0x05: // instance
				memberPath := instanceExportKey(name, member.Name)
				forwardReexportedResources(comp, instances, member.SortIdx, owner, child, memberPath, nextTag, depth+1)
			}
		}
		return true
	case binary.ComponentInstanceFromExport:
		if uint64(entry.Export) < uint64(len(comp.Exports)) {
			return forwardReexportedResources(comp, instances, comp.Exports[entry.Export].ExternIndex, owner, child, name, nextTag, depth+1)
		}
	case binary.ComponentInstanceFromAlias:
		if uint64(entry.Alias) >= uint64(len(comp.Aliases)) {
			break
		}
		alias := comp.Aliases[entry.Alias]
		if alias.Sort != 0x05 || alias.TargetKind != 0x00 {
			break
		}
		source := runtimeNestedInstance(comp, instances, alias.InstanceIdx, depth+1)
		if source == nil || source.comp == nil {
			break
		}
		for _, exp := range source.comp.Exports {
			if exp.Name == alias.Name && exp.ExternType == 0x05 {
				return forwardReexportedResources(source.comp, source.instanceChildren, exp.ExternIndex, source, child, name, nextTag, depth+1)
			}
		}
	}
	return false
}

func forwardDeclaredResources(comp *binary.Component, index uint32, members []string, owner *Instance, child *config, name string, nextTag *uint32, depth int) bool {
	if depth >= 64 {
		return false
	}
	iface, ok := comp.DeclaredInstanceType(index, members)
	if !ok {
		return false
	}
	source := owner.hostResourceConfig
	if source == nil {
		return true
	}
	for member := range iface.TypeExports {
		resource, ok := comp.DeclaredResourceExportAt(index, members, member)
		if ok {
			if tag, ok := declaredResourceTag(comp, source, resource, 0); ok {
				forwardRegisteredResource(owner, child, name, member, tag, nextTag)
			}
		}
	}
	for member := range iface.InstanceExports {
		memberPath := instanceExportKey(name, member)
		forwardDeclaredResources(comp, index, append(members, member), owner, child, memberPath, nextTag, depth+1)
	}
	return true
}

// translateResourceFD re-points resource handles in the provider's signature
// to the consumer's tags. Composite values keep their original ABI layout.
func translateResourceFD(fd binary.FuncDesc, providerResolve abi.Resolver, translate func(uint32) (uint32, bool)) (binary.FuncDesc, abi.Resolver) {
	var rewrite func(binary.TypeRef, int) binary.TypeRef
	rewriteType := func(ref binary.TypeRef, depth int) binary.TypeRef {
		td, err := resolveTypeRef(&ref, providerResolve)
		if err != nil {
			return ref
		}
		switch d := td.(type) {
		case binary.OwnDesc:
			if tag, ok := translate(d.ResourceType); ok && tag != d.ResourceType {
				translated := binary.TypeDesc(binary.OwnDesc{ResourceType: tag})
				return binary.TypeRef{Definition: &translated}
			}
		case binary.BorrowDesc:
			if tag, ok := translate(d.ResourceType); ok && tag != d.ResourceType {
				translated := binary.TypeDesc(binary.BorrowDesc{ResourceType: tag})
				return binary.TypeRef{Definition: &translated}
			}
		case binary.StreamDesc, binary.FutureDesc:
			// These endpoints carry their own element type and resolver.
		default:
			changed := false
			mapped := binary.MapTypeReferences(td, func(child binary.TypeRef) binary.TypeRef {
				next := rewrite(child, depth+1)
				changed = changed || next != child
				return next
			})
			if changed {
				return binary.TypeRef{Definition: &mapped}
			}
		}
		return ref
	}
	cache := make(map[uint32]binary.TypeRef)
	rewrite = func(ref binary.TypeRef, depth int) binary.TypeRef {
		if depth > maxResourceWalkDepth {
			return ref
		}
		if ref.TypeIndex == nil {
			return rewriteType(ref, depth)
		}
		index := *ref.TypeIndex
		if mapped, ok := cache[index]; ok {
			return mapped
		}
		mapped := rewriteType(ref, depth)
		cache[index] = mapped
		return mapped
	}
	out := binary.MapTypeReferences(fd, func(ref binary.TypeRef) binary.TypeRef {
		return rewrite(ref, 0)
	})
	return out.(binary.FuncDesc), providerResolve
}

// outerFuncArgImport resolves a `(with "x" (func N))` component instantiate-
// arg to whatever N names: N is USUALLY a func alias (Sort 0x01, TargetKind
// 0x00 "export") into a component instance, and the component-instance index
// space it's aliased against is combined -- top-level imported instances
// first, then comp.Instances (the same space numImported/byIdx use; see
// linkNestedGraph' doc). Two cases fall out of al.InstanceIdx
// against numImported:
//
//   - < numImported: a genuine host import (e.g. the host's
//     [constructor]resource1), whose Go implementation the caller registered
//     via WithImport -- resolved via importedInterface exactly as before.
//   - >= numImported: a single named export of an earlier sibling nested
//     component instance (byIdx[InstanceIdx]) -- the async .wast suites'
//     multi-nested-component composition shape uses this to feed one
//     sibling's async-lifted export into a later sibling's plain func
//     import (e.g. async-calls-sync.wast's `(alias export $async_inner1
//     "blocking-call" (func ...))` then `(with "blocking-call" (func N))`).
//     Wired identically to the whole-instance (arg.Sort == 0x05) case one
//     export at a time: a delegatingHostImport plus its guestAsyncTarget.
//
// N can ALSO be the outer component's own directly-declared local func -- a
// plain `canon lift`, never exported, never an alias at all
// (trap-on-reenter.wast's `(func $a async (canon lift ...))` used bare as a
// `(with "a" (func $a))` arg is exactly this shape). componentFunc/
// coreFuncTarget/resolve/abiCache/in (the outer Instance) let that case be
// built exactly like a real export would be (bindFuncExportGraph doesn't
// care whether funcIdx is reached via comp.Exports or an instantiate-arg),
// then delegated to precisely like a sibling's export -- the outer's own
// core func is always ready here (nestedGraphConfig, this func's
// only caller, runs after the core-instance loop that builds it).
func outerFuncArgImport(comp *binary.Component, cfg, consumer *config, in *Instance, byIdx map[int]*Instance, funcIdx uint32, componentFunc func(uint32) (bool, int, aliasTarget, error), coreFuncTarget func(int) (api.Module, string, error), liftMemory func(int) (api.Memory, error), resolve abi.Resolver) (*hostImport, error) {
	for depth := 0; ; depth++ {
		if depth == 64 {
			return nil, fmt.Errorf("func arg index %d: re-export chain exceeds depth 64", funcIdx)
		}
		target, forwarded := forwardedShimFunction(comp, byIdx, funcIdx)
		if !forwarded {
			break
		}
		funcIdx = target
	}
	if int(funcIdx) >= len(comp.ComponentFuncSpace) {
		return nil, fmt.Errorf("func arg index %d out of range of the component func index space", funcIdx)
	}
	e := comp.ComponentFuncSpace[funcIdx]
	if e.Kind == binary.ComponentFuncFromImport {
		if uint64(e.Import) >= uint64(len(comp.Imports)) {
			return nil, fmt.Errorf("func arg index %d import %d out of range", funcIdx, e.Import)
		}
		im := comp.Imports[e.Import]
		if im.ExternType != 0x01 {
			return nil, fmt.Errorf("func arg index %d import %q is not a func", funcIdx, im.Name)
		}
		hi := cfg.imports[mkImportKey(im.Name, "")]
		if hi == nil {
			return nil, fmt.Errorf("func arg index %d import %q is not configured", funcIdx, im.Name)
		}
		return hi, nil
	}
	if e.Kind != binary.ComponentFuncFromAlias {
		isLift, _, _, ferr := componentFunc(funcIdx)
		if ferr != nil {
			return nil, fmt.Errorf("func arg index %d: %w", funcIdx, ferr)
		}
		if !isLift {
			return nil, fmt.Errorf("func arg index %d is not an instance-export alias", funcIdx)
		}
		diagName := fmt.Sprintf("$%d", funcIdx)
		be, berr := bindFuncExportGraph(comp, cfg, funcIdx, componentFunc, coreFuncTarget, liftMemory, resolve, diagName, cfg.compileCache, nil)
		if berr != nil {
			return nil, fmt.Errorf("func arg index %d: %w", funcIdx, berr)
		}
		// No resource-type wiring for a bare (non-instance) func arg -- see
		// the sibling-export case's identical comment below.
		provToImp := func(uint32) (uint32, bool) { return 0, false }
		hi := delegatingHostImport(in, diagName, be, provToImp)
		hi.asyncTarget = &guestAsyncTarget{sub: in, be: be, exportName: diagName, provToImp: provToImp}
		// This func arg names the outer component's OWN local func, handed
		// down to a directly-nested child as a `(with "x" (func N))`
		// instantiate-arg -- a direct static parent<->child lineage delegate
		// (see hostImport.lineage's doc). Refused at call time.
		hi.lineage = true
		return hi, nil
	}
	if int(e.Alias) >= len(comp.Aliases) {
		return nil, fmt.Errorf("func arg index %d is not an instance-export alias", funcIdx)
	}
	al := comp.Aliases[e.Alias]
	if al.Sort != 0x01 || al.TargetKind != 0x00 {
		return nil, fmt.Errorf("func arg index %d is a %#x/%#x alias, not a func export alias", funcIdx, al.Sort, al.TargetKind)
	}
	// A LOCAL instance definition names a sibling nested instantiation;
	// anything else is an imported instance, resolved through
	// importedInterface below. Resolved through the true component instance
	// index space (see componentInstanceDef), not numImported arithmetic,
	// since an interleaved instance export shifts every later definition.
	if _, isLocal := componentInstanceDef(comp, al.InstanceIdx); isLocal {
		sib, ok := byIdx[int(al.InstanceIdx)]
		if !ok {
			return nil, fmt.Errorf("func arg index %d aliases component instance %d, which is not a prior nested instantiation", funcIdx, al.InstanceIdx)
		}
		be, ok := sib.exports[al.Name]
		if !ok {
			return nil, fmt.Errorf("func arg index %d: sibling component instance %d has no export %q", funcIdx, al.InstanceIdx, al.Name)
		}
		provToImp := func(index uint32) (uint32, bool) {
			return resourceTagForOrigin(consumer.resourceOrigin, sib.originOf(sib.canonTag(index)))
		}
		hi := delegatingHostImport(sib, al.Name, be, provToImp)
		hi.asyncTarget = &guestAsyncTarget{sub: sib, be: be, exportName: al.Name, provToImp: provToImp}
		return hi, nil
	}
	iface, err := importedInterface(comp, al.InstanceIdx)
	if err != nil {
		return nil, err
	}
	hi := cfg.hostInterfaceFunc(iface, al.Name)
	if hi == nil {
		return nil, fmt.Errorf("no host import registered for %q %q", iface.Name, al.Name)
	}
	return hi, nil
}

// Pure re-export shims have no runtime instance. Follow their function
// arguments to the original binding in the enclosing component.
func forwardedShimFunction(comp *binary.Component, byIdx map[int]*Instance, index uint32) (uint32, bool) {
	if uint64(index) >= uint64(len(comp.ComponentFuncSpace)) {
		return 0, false
	}
	entry := comp.ComponentFuncSpace[index]
	if entry.Kind == binary.ComponentFuncFromExport && uint64(entry.Export) < uint64(len(comp.Exports)) {
		return comp.Exports[entry.Export].ExternIndex, true
	}
	if entry.Kind != binary.ComponentFuncFromAlias || uint64(entry.Alias) >= uint64(len(comp.Aliases)) {
		return 0, false
	}
	alias := comp.Aliases[entry.Alias]
	if alias.Sort != 0x01 || alias.TargetKind != 0x00 || byIdx[int(alias.InstanceIdx)] != nil {
		return 0, false
	}
	local, ok := componentInstanceDef(comp, alias.InstanceIdx)
	if !ok || local >= len(comp.Instances) {
		return 0, false
	}
	inst := comp.Instances[local]
	if inst.Kind != 0x00 {
		return 0, false
	}
	shim, ok := comp.ResolveComponentDefinition(inst.ComponentIdx)
	if !ok || validateShimComponent(shim) != nil {
		return 0, false
	}
	for _, export := range shim.Exports {
		if export.Name != alias.Name || export.ExternType != 0x01 {
			continue
		}
		importName, ok := directShimFuncImport(shim, export.ExternIndex)
		if ok {
			for _, arg := range inst.Args {
				if arg.Name == importName && arg.Sort == 0x01 {
					return arg.SortIdx, true
				}
			}
		}
		break
	}
	return 0, false
}

func directShimFuncImport(shim *binary.Component, index uint32) (string, bool) {
	for depth := 0; depth < 64 && uint64(index) < uint64(len(shim.ComponentFuncSpace)); depth++ {
		entry := shim.ComponentFuncSpace[index]
		switch entry.Kind {
		case binary.ComponentFuncFromImport:
			if uint64(entry.Import) < uint64(len(shim.Imports)) {
				return shim.Imports[entry.Import].Name, true
			}
		case binary.ComponentFuncFromExport:
			if uint64(entry.Export) < uint64(len(shim.Exports)) {
				index = shim.Exports[entry.Export].ExternIndex
				continue
			}
		}
		break
	}
	return "", false
}

// pendingSiblingDelegate is one entry of cfg.pendingDelegates -- see that
// field's doc. instIdx is the composition-global component-instance index
// (numImported + local index, the same numbering byIdx/compInstances use)
// the deferred delegate targets; exportName is the export it needs off that
// sibling once instantiated. tgt is the SAME *guestAsyncTarget the deferred
// hostImport's closures (both hi.fn and hi.asyncTarget) read at actual call
// time -- resolving this entry means filling in tgt.sub/tgt.be, nothing more
// (every consumer already dereferences tgt lazily). isAsyncLower mirrors the
// Feature 1 promotion-gate check computeCanonHostFunc runs immediately for a
// same-tick-resolvable sibling (graph.go, "mayBlockSync"); a deferred sibling
// can't run that check until tgt.be is known, so instantiateGraph re-runs it
// here once resolution fills tgt.be in.
type pendingSiblingDelegate struct {
	instIdx      int
	exportName   string
	tgt          *guestAsyncTarget
	isAsyncLower bool
}

// resolveStaticExportFuncDesc resolves a component's named func EXPORT to its
// WIT-level FuncDesc plus a type resolver for it, purely from the
// component's own static definition -- comp.ResolveType/typeResolver never
// touch anything instantiation-dependent (core modules, handle tables,
// sub-Instances), so this works before comp has been instantiated at all.
//
// Used by computeCanonHostFunc's deferred-sibling path (see
// cfg.pendingDelegates' doc) to compute a forward-referenced nested
// sibling's CORE-LEVEL signature immediately (bind time requires it -- the
// wasm shim's function type is fixed the moment its module is built), while
// the sibling's actual runtime Instance/boundExport (needed only to make the
// real call, never to determine its shape) is resolved later.
//
// Only a direct canon-lift export is supported -- trap-on-reenter.wast's
// (and every other observed forward-reference shape's) sibling exports are
// always a plain `canon lift`; an export that is itself a re-export alias of
// something deeper would need recursing through componentFunc's
// ComponentFuncFromAlias/FromExport arms the way bindFuncExportGraph does,
// which this narrower static helper deliberately doesn't attempt.
func resolveStaticExportFuncDesc(comp *binary.Component, name string) (binary.FuncDesc, abi.Resolver, error) {
	for _, exp := range comp.Exports {
		if exp.ExternType != 0x01 || exp.Name != name {
			continue
		}
		if int(exp.ExternIndex) >= len(comp.ComponentFuncSpace) {
			return binary.FuncDesc{}, nil, fmt.Errorf("export %q func index %d out of range of the component func index space", name, exp.ExternIndex)
		}
		e := comp.ComponentFuncSpace[exp.ExternIndex]
		if e.Kind != binary.ComponentFuncFromCanonLift {
			return binary.FuncDesc{}, nil, fmt.Errorf("export %q does not resolve to a direct canon lift (kind %v); unsupported for a forward-referenced sibling", name, e.Kind)
		}
		canon := comp.Canons[e.Canon]
		td, err := comp.ResolveType(canon.TypeIdx)
		if err != nil {
			return binary.FuncDesc{}, nil, fmt.Errorf("export %q lift references type %d: %w", name, canon.TypeIdx, err)
		}
		fd, ok := td.(binary.FuncDesc)
		if !ok {
			return binary.FuncDesc{}, nil, fmt.Errorf("export %q lift type %d is not a func type (got %T)", name, canon.TypeIdx, td)
		}
		return fd, typeResolver(comp), nil
	}
	return binary.FuncDesc{}, nil, fmt.Errorf("no func export named %q", name)
}

// delegatingHostImportDeferred is delegatingHostImport's forward-reference
// counterpart: the sibling's *Instance/*boundExport aren't known yet (see
// cfg.pendingDelegates' doc), only its static (fd, resolve) shape -- computed
// by resolveStaticExportFuncDesc, or (for the outer component's own local
// lift, outerFuncArgImport's ComponentFuncFromCanonLift arm) directly from
// bindFuncExportGraph's already-finalized boundExport.fd/be.resolve, which
// need no deferral at all (the outer's own core func is always ready by the
// time an instantiate-arg needs it -- only a genuinely NOT-YET-instantiated
// sibling needs this).
//
// tgt.sub/tgt.be start nil; every consumer (both the fn closure below and
// buildAsyncHostWrapper's hi.asyncTarget arm, async_host_import.go) reads
// them only at actual GUEST CALL time, always provably after this instance
// finishes instantiating (a guest call can only happen once Instantiate has
// returned a live *Instance to the caller) -- so resolving tgt in between
// (bindGraphExports, after the children link) is always in
// time. Otherwise identical to delegatingHostImport -- see its doc for the
// resource-crossing/borrow-scope rationale, unchanged here.
func delegatingHostImportDeferred(tgt *guestAsyncTarget, fd binary.FuncDesc, resolve abi.Resolver) *hostImport {
	translated, importerResolve := translateResourceFD(fd, resolve, tgt.provToImp)
	m := computeBoundExportABI(fd, resolve)
	paramDescs := m.paramTypes
	var resDescs []binary.TypeDesc
	if m.hasResult {
		resDescs = []binary.TypeDesc{m.resultType}
	}
	hasBorrowParam := false
	for _, d := range paramDescs {
		if typeContainsHandle(d, resolve, 0, borrowedResource) {
			hasBorrowParam = true
			break
		}
	}
	return &hostImport{
		fn: func(ctx context.Context, args []abi.Value) ([]abi.Value, error) {
			sub, be, exportName := tgt.sub, tgt.be, tgt.exportName
			if be.home != nil {
				sub = be.home
			}
			var scope *task
			if hasBorrowParam {
				scope = &task{inst: sub}
			}
			in, err := mapArgsToProvider(sub, paramDescs, resolve, args, scope)
			if err != nil {
				return nil, err
			}
			out, err := sub.invoke(ctx, be, exportName, in)
			if err != nil {
				return nil, err
			}
			if scope != nil && scope.numBorrows > 0 {
				return nil, fmt.Errorf("component/instance: %s: borrow handles still remain at the end of the call (%d still held)", exportName, scope.numBorrows)
			}
			for i := range out {
				if i < len(resDescs) {
					if out[i], err = providerResultToImport(sub, be, resDescs[i], out[i]); err != nil {
						return nil, err
					}
				}
			}
			return out, nil
		},
		customFD:      &translated,
		customResolve: importerResolve,
		asyncTarget:   tgt,
	}
}

// mapArgsToProvider lowers arguments into a sibling's table. It rolls back
// scoped borrows if lowering fails before the sibling starts.
func mapArgsToProvider(sub *Instance, paramDescs []binary.TypeDesc, resolve abi.Resolver, args []abi.Value, scope *task) ([]abi.Value, error) {
	out, err := lowerArgsToProvider(sub, paramDescs, resolve, args, scope)
	if err != nil && scope != nil && scope.numBorrows != 0 {
		sub.resources.discardUnenteredBorrows(scope)
	}
	return out, err
}

func lowerArgsToProvider(sub *Instance, paramDescs []binary.TypeDesc, resolve abi.Resolver, args []abi.Value, scope *task) ([]abi.Value, error) {
	out := make([]abi.Value, len(args))
	var source *handleTable
	lower := func(value abi.Value, desc binary.TypeDesc, _ int) (abi.Value, error) {
		if own, ok := value.(pendingOwnedArg); ok {
			if source != nil && source != own.source {
				return nil, fmt.Errorf("owned arguments must come from the same instance")
			}
			source = own.source
			return own, nil
		}
		return repToProviderHandle(sub, desc, value, scope)
	}
	for i, a := range args {
		if i < len(paramDescs) {
			var err error
			if a, err = walkHandleValue(a, paramDescs[i], resolve, lower, 0); err != nil {
				return nil, err
			}
		}
		out[i] = a
	}
	if source != nil {
		if err := transferOwnedArgs(source, sub, paramDescs, resolve, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// importedTypeIndex returns the TypeSpace index of a component's top-level type
// import by name (a `(import "r" (type (sub resource)))`), for wiring a
// `(with "r" (type ...))` instantiate-arg to the nested component's use of it.
func importedTypeIndex(comp *binary.Component, importName string) (uint32, bool) {
	for idx := range comp.TypeSpace {
		e := comp.TypeSpace[idx]
		if e.Kind != binary.TypeSpaceImport || int(e.Import) >= len(comp.Imports) {
			continue
		}
		if im := comp.Imports[e.Import]; im.Name == importName && im.ExternType == 0x03 {
			return uint32(idx), true
		}
	}
	return 0, false
}

// Bind type arguments before the functions that use them. A guest resource's
// identity includes its defining instance, so two instances with the same
// local type index still receive distinct tags in the consumer's handle table.
func bindResourceTypeArguments(comp *binary.Component, cfg *config, instances map[int]*Instance, nested *binary.Component, child *config, inst *binary.Instance) {
	var tags map[uint32]uint32
	for _, arg := range inst.Args {
		if arg.Sort != 0x03 {
			continue
		}
		idx, ok := importedTypeIndex(nested, arg.Name)
		if !ok {
			continue
		}
		idx = nested.ResourceDefIndex(idx)
		tag := resourceTag(comp, cfg, arg.SortIdx)
		if origin, ok := siblingResourceOrigin(comp, instances, arg.SortIdx); ok {
			tag = idx
			if existing, found := resourceTagForOrigin(child.resourceOrigin, origin); found {
				tag = existing
			}
			bindResourceOrigin(child, tag, origin)
		} else {
			if origin, ok := cfg.resourceOrigin[tag]; ok {
				child.resourceOrigin[tag] = origin
			}
			if dtor := cfg.importedResDtors[tag]; dtor != nil {
				child.importedResDtors[tag] = dtor
			}
			if dtor := cfg.hostResDtors[tag]; dtor != nil {
				child.hostResDtors[tag] = dtor
			}
		}
		if tags == nil {
			tags = make(map[uint32]uint32)
		}
		tags[idx] = tag
	}
	if len(tags) != 0 {
		child.resCanon = func(index uint32) uint32 {
			index = nested.ResourceDefIndex(index)
			if tag, ok := tags[index]; ok {
				return tag
			}
			return index
		}
	}
}

func bindResourceOrigin(child *config, tag uint32, origin resourceIdentity) {
	child.resourceOrigin[tag] = origin
	if dtor := origin.def.resourceDtors[origin.tag]; dtor != nil {
		child.importedResDtors[tag] = dtor
	} else if source := origin.def.hostResourceConfig; source != nil && source.hostResDtors[origin.tag] != nil {
		child.hostResDtors[tag] = source.hostResDtors[origin.tag]
	}
}

func siblingResourceOrigin(comp *binary.Component, instances map[int]*Instance, index uint32) (resourceIdentity, bool) {
	alias, ok := resourceExportAlias(comp, comp.ResourceDefIndex(index))
	if !ok {
		return resourceIdentity{}, false
	}
	provider := runtimeNestedInstance(comp, instances, alias.InstanceIdx, 0)
	if provider == nil || provider.comp == nil {
		return resourceIdentity{}, false
	}
	if def, ok := exportedResourceDefs(provider.comp)[alias.Name]; ok {
		return provider.originOf(provider.canonTag(def)), true
	}
	return resourceIdentity{}, false
}

func resourceTagForOrigin(origins map[uint32]resourceIdentity, origin resourceIdentity) (uint32, bool) {
	for tag, candidate := range origins {
		if candidate == origin {
			return tag, true
		}
	}
	return 0, false
}

// canonTag applies a component's resource-type canonicalizer (identity if nil).
func (in *Instance) canonTag(idx uint32) uint32 {
	if in.resCanon != nil {
		return in.resCanon(idx)
	}
	return idx
}

// resourceIdentity is a composition-wide-unique key for one resource: the
// sub-Instance that (as far as this composition's wiring can trace) DEFINES
// it, plus that definer's own canonicalized local tag. Two local resource
// tags -- possibly on two different sub-Instances, possibly reached through
// different alias/import paths -- name the same underlying resource exactly
// when their resourceIdentity values are equal (directly comparable via ==,
// since def is a stable *Instance pointer once instantiated).
type resourceIdentity struct {
	def *Instance
	tag uint32
}

func (r resourceIdentity) isGuestDefinition() bool {
	if r.def == nil || r.def.comp == nil || uint64(r.tag) >= uint64(len(r.def.comp.TypeSpace)) {
		return false
	}
	comp := r.def.comp
	if comp.TypeSpace[r.tag].Kind != binary.TypeSpaceDef {
		return false
	}
	desc, err := comp.ResolveType(r.tag)
	_, resource := desc.(binary.ResourceDesc)
	return err == nil && resource
}

// originOf resolves tag (already canonicalized via in.canonTag) to its
// resourceIdentity: the entry in in.resourceOrigin if this instance received
// the resource through a composition arg, else tag is self-defining (in
// itself is the definer -- covers both a component's own locally-declared
// resource and any tag this mechanism doesn't have further origin info for,
// which is the correct stable identity for either case).
func (in *Instance) originOf(tag uint32) resourceIdentity {
	if o, ok := in.resourceOrigin[tag]; ok {
		return o
	}
	return resourceIdentity{def: in, tag: tag}
}

// elemTypesCompatible compares both structural value types and resource
// identities. Type indices are local to the instance that declared them.
func elemTypesCompatible(aIn *Instance, aResolve abi.Resolver, a binary.TypeDesc, bIn *Instance, b binary.TypeDesc) bool {
	return elemTypesCompatibleWithResolvers(aIn, aResolve, a, bIn, nil, b)
}

func elemTypesCompatibleWithResolvers(aIn *Instance, aResolve abi.Resolver, a binary.TypeDesc, bIn *Instance, bResolve abi.Resolver, b binary.TypeDesc) bool {
	if aResolve == nil && aIn != nil {
		aResolve = aIn.resolve
	}
	if bResolve == nil && bIn != nil {
		bResolve = bIn.resolve
	}
	return equalElementTypes(aIn, aResolve, a, bIn, bResolve, b, 0)
}

func equalElementTypes(aIn *Instance, aResolve abi.Resolver, a binary.TypeDesc, bIn *Instance, bResolve abi.Resolver, b binary.TypeDesc, depth int) bool {
	if depth > maxResourceWalkDepth {
		return false
	}
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if a.Kind() != b.Kind() {
		return false
	}
	equal := func(ar, br *binary.TypeRef) bool {
		if ar == nil || br == nil {
			return ar == nil && br == nil
		}
		at, err := resolveTypeRef(ar, aResolve)
		if err != nil {
			return false
		}
		bt, err := resolveTypeRef(br, bResolve)
		return err == nil && equalElementTypes(aIn, aResolve, at, bIn, bResolve, bt, depth+1)
	}
	switch ad := a.(type) {
	case binary.PrimitiveDesc:
		bd, ok := b.(binary.PrimitiveDesc)
		return ok && ad == bd
	case binary.OwnDesc:
		bd := b.(binary.OwnDesc)
		return aIn != nil && bIn != nil &&
			aIn.originOf(aIn.canonTag(ad.ResourceType)) == bIn.originOf(bIn.canonTag(bd.ResourceType))
	case binary.ListDesc:
		bd := b.(binary.ListDesc)
		return equal(&ad.Element, &bd.Element)
	case binary.FixedLengthListDesc:
		bd := b.(binary.FixedLengthListDesc)
		return ad.Length == bd.Length && equal(&ad.Element, &bd.Element)
	case binary.MapDesc:
		bd := b.(binary.MapDesc)
		return equal(&ad.Key, &bd.Key) && equal(&ad.Value, &bd.Value)
	case binary.OptionDesc:
		bd := b.(binary.OptionDesc)
		return equal(&ad.Element, &bd.Element)
	case binary.ResultDesc:
		bd := b.(binary.ResultDesc)
		return equal(ad.Ok, bd.Ok) && equal(ad.Err, bd.Err)
	case binary.TupleDesc:
		bd := b.(binary.TupleDesc)
		if len(ad.Elements) != len(bd.Elements) {
			return false
		}
		for i := range ad.Elements {
			if !equal(&ad.Elements[i], &bd.Elements[i]) {
				return false
			}
		}
		return true
	case binary.RecordDesc:
		bd := b.(binary.RecordDesc)
		if len(ad.Fields) != len(bd.Fields) {
			return false
		}
		for i, f := range ad.Fields {
			if f.Name != bd.Fields[i].Name || !equal(&f.Type, &bd.Fields[i].Type) {
				return false
			}
		}
		return true
	case binary.VariantDesc:
		bd := b.(binary.VariantDesc)
		if len(ad.Cases) != len(bd.Cases) {
			return false
		}
		for i, c := range ad.Cases {
			if c.Name != bd.Cases[i].Name || !equal(c.Type, bd.Cases[i].Type) {
				return false
			}
		}
		return true
	case binary.StreamDesc:
		return equal(ad.Element, b.(binary.StreamDesc).Element)
	case binary.FutureDesc:
		return equal(ad.Element, b.(binary.FutureDesc).Element)
	default:
		return reflect.DeepEqual(a, b)
	}
}

// repToProviderHandle mints, in the provider's own table, the handle its
// exported func expects for an own<R>/borrow<R> param -- from the rep the
// importer's host wrapper handed across the boundary (it had already reduced its
// own handle to the rep via lift_own/lift_borrow). Non-handle params pass
// through. Mirrors lower_own/lower_borrow into the provider's table.
//
// alreadyProviderRep marks a value repToProviderHandle already reduced to a
// bare host rep because the PROVIDER instance itself owns the resource --
// the reference's lower_borrow same-instance exemption (definitions.py
// ~1811: `if cx.inst is t.rt.impl: return rep`), which mints NO handle at
// all. resolveArgHandlesDepth's BorrowDesc arm (instance.go) checks for this
// wrapper before doing its own handle->rep table lookup, so the provider's
// normal call pipeline doesn't try to treat an already-a-rep value as a
// handle index, AND -- the point that actually matters observably -- so no
// synthetic, permanently-undroppable handle is left sitting in the
// provider's own table (a real, spec-observable difference: passing-
// resources.wast's fail-accessing-res1 probes the provider's table state
// after a same-instance-borrow call exactly like this one, and a leaked
// handle can silently occupy a LATER-freed index, e.g. one Feature 3's own
// per-element stream transfer just freed via TakeOwn, making a supposedly
// removed handle appear to resolve again).
type alreadyProviderRep uint32

// scope is the reference lower_borrow's minting arm (~1809-1815) call scope
// (Phase 3, docs/component-model-async-phase3-design.md §4.1): the
// composition delegate's borrow handle is minted call-scoped
// (handleTable.NewBorrowScoped) so the callee can drop it and its exit is
// trapped if it doesn't -- but ONLY when the PROVIDER is not itself the
// resource's owning instance. When the provider DOES own the resource
// (sub.isGuestResource(tag) true), this is exactly the reference's
// same-instance exemption described above: NO handle is minted at all, the
// rep passes straight through as alreadyProviderRep.
func repToProviderHandle(sub *Instance, desc binary.TypeDesc, v abi.Value, scope *task) (abi.Value, error) {
	switch d := desc.(type) {
	case binary.OwnDesc:
		rep, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("delegated own<%d> arg: expected a uint32 rep, got %T", d.ResourceType, v)
		}
		return sub.resources.TryNewOwn(sub.canonTag(d.ResourceType), rep)
	case binary.BorrowDesc:
		rep, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("delegated borrow<%d> arg: expected a uint32 rep, got %T", d.ResourceType, v)
		}
		tag := sub.canonTag(d.ResourceType)
		providerOwnsIt := sub.isGuestResource != nil && sub.isGuestResource(tag)
		if providerOwnsIt {
			return alreadyProviderRep(rep), nil
		}
		if scope != nil {
			return sub.resources.NewBorrowScoped(tag, rep, scope)
		}
		return sub.resources.TryNewBorrow(tag, rep)

	case binary.StreamDesc:
		// Unlike own/borrow above, a stream<T> arg is NOT minted into the
		// provider's table here: the provider's own resolveArgHandles
		// (instance.go), reached moments later via sub.invoke's lowerParams
		// (sync arm) or the async callee's onStart->lowerParams (async arm,
		// startAsyncExportTask), does that same minting itself from the raw
		// *sharedStream identity -- that's the ONE place a readable end is
		// created in the callee's table (mirrors lower_stream). Minting here
		// too would hand that second resolveArgHandles pass an already-a-
		// handle uint32 where it expects the *sharedStream, which is exactly
		// what the "expected a *sharedStream, got uint32" trap catches.
		// So this case only needs to unwrap the *StreamReader the importer's
		// own resolveHandleArg (host_import.go) wrapped the identity in (the
		// shape a real Go AsyncHostFunc consumes, not what this guest<->guest
		// composition path needs) and hand the bare *sharedStream onward.
		switch sv := v.(type) {
		case *sharedStream:
			return sv, nil
		case *StreamReader:
			return sv.shared, nil
		default:
			return nil, fmt.Errorf("delegated stream arg: expected a *sharedStream, got %T", v)
		}

	case binary.FutureDesc:
		// Mirrors the StreamDesc case immediately above -- see its comment.
		switch sv := v.(type) {
		case *sharedFuture:
			return sv, nil
		case *FutureReader:
			return sv.shared, nil
		default:
			return nil, fmt.Errorf("delegated future arg: expected a *sharedFuture, got %T", v)
		}

	default:
		return v, nil
	}
}

// providerResultToImport transfers readable async ends out of the provider
// table. Resource handles nested alongside them still follow the existing
// resource-transfer path and must retain their original indices here.
func providerResultToImport(sub *Instance, be *boundExport, desc binary.TypeDesc, value abi.Value) (abi.Value, error) {
	if !be.resultNestedAsync {
		return providerHandleToRep(sub, desc, value)
	}
	return walkHandleValue(value, desc, be.resolve, func(value abi.Value, desc binary.TypeDesc, _ int) (abi.Value, error) {
		switch desc.(type) {
		case binary.StreamDesc, binary.FutureDesc, binary.PrimitiveDesc:
			return providerHandleToRep(sub, desc, value)
		default:
			return value, nil
		}
	}, 0)
}

// providerHandleToRep reduces an own<R>/borrow<R> result the provider returned
// (a handle in ITS table) back to the rep, for the importer's host wrapper to
// lower into the importer's own table (lower_own/lower_borrow). own consumes the
// provider handle (lift_own); borrow only reads it. Non-handle results pass
// through.
func providerHandleToRep(sub *Instance, desc binary.TypeDesc, v abi.Value) (abi.Value, error) {
	switch d := desc.(type) {
	case binary.OwnDesc:
		h, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("delegated own<%d> result: expected a uint32 handle, got %T", d.ResourceType, v)
		}
		return sub.resources.TakeOwn(sub.canonTag(d.ResourceType), h)
	case binary.BorrowDesc:
		h, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("delegated borrow<%d> result: expected a uint32 handle, got %T", d.ResourceType, v)
		}
		return sub.resources.Rep(sub.canonTag(d.ResourceType), h)

	case binary.StreamDesc:
		h, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("delegated stream result: expected a uint32 handle, got %T", v)
		}
		var elemDesc binary.TypeDesc
		if d.Element != nil {
			var eerr error
			if elemDesc, eerr = resolveTypeRef(d.Element, sub.resolve); eerr != nil {
				return nil, fmt.Errorf("delegated stream result: element type: %w", eerr)
			}
		}
		return takeReadableStreamEnd(sub, sub.resources, sub.resolve, elemDesc, h)

	case binary.FutureDesc:
		h, ok := v.(uint32)
		if !ok {
			return nil, fmt.Errorf("delegated future result: expected a uint32 handle, got %T", v)
		}
		var elemDesc binary.TypeDesc
		if d.Element != nil {
			var eerr error
			if elemDesc, eerr = resolveTypeRef(d.Element, sub.resolve); eerr != nil {
				return nil, fmt.Errorf("delegated future result: element type: %w", eerr)
			}
		}
		return takeReadableFutureEnd(sub, sub.resources, sub.resolve, elemDesc, h)

	case binary.PrimitiveDesc:
		if d.Prim == "error-context" {
			return resolveHandleArg(sub, sub.resources, nil, sub.resolve, desc, v)
		}
		return v, nil
	default:
		return v, nil
	}
}

func hasNestedOwnedResources(result binary.TypeDesc, resolve abi.Resolver) bool {
	_, scalarOwn := result.(binary.OwnDesc)
	return !scalarOwn && typeContainsHandle(result, resolve, 0, ownedResource)
}

// pendingOwnedArg names a live handle from the caller's resource table.
// Lowering transfers it only after the provider has room for its borrows.
type pendingOwnedArg struct {
	source      *handleTable
	tag, handle uint32
}

func transferOwnedArgs(source *handleTable, dest *Instance, params []binary.TypeDesc, resolve abi.Resolver, args []abi.Value) error {
	_, err := transferOwned(source, dest.resources, func(move func(uint32, uint32, uint32) (uint32, error)) (abi.Value, error) {
		transfer := func(value abi.Value, desc binary.TypeDesc, _ int) (abi.Value, error) {
			arg, ok := value.(pendingOwnedArg)
			if !ok {
				return value, nil
			}
			own, ok := desc.(binary.OwnDesc)
			if !ok {
				return nil, fmt.Errorf("expected an owned resource type, got %T", desc)
			}
			return move(arg.tag, arg.handle, dest.canonTag(own.ResourceType))
		}
		for i, arg := range args {
			if i >= len(params) {
				break
			}
			var err error
			args[i], err = walkHandleValue(arg, params[i], resolve, transfer, 0)
			if err != nil {
				return nil, fmt.Errorf("param %d: %w", i, err)
			}
		}
		return nil, nil
	})
	return err
}

func moveNestedOwnedResult(target *guestAsyncTarget, dest *handleTable, value abi.Value) (abi.Value, error) {
	provider, export := target.sub, target.be
	if provider == nil || export == nil || target.provToImp == nil {
		return nil, fmt.Errorf("missing provider for delegated resource result")
	}
	if export.home != nil {
		provider = export.home
	}
	return transferOwned(provider.resources, dest, func(move func(uint32, uint32, uint32) (uint32, error)) (abi.Value, error) {
		return walkHandleValue(value, export.resultType, export.resolve, func(v abi.Value, td binary.TypeDesc, _ int) (abi.Value, error) {
			own, ok := td.(binary.OwnDesc)
			if !ok {
				return v, nil
			}
			handle, ok := v.(uint32)
			if !ok {
				return nil, fmt.Errorf("expected an owned resource handle, got %T", v)
			}
			tag, ok := target.provToImp(own.ResourceType)
			if !ok {
				return nil, fmt.Errorf("consumer has no binding for resource type %d", own.ResourceType)
			}
			return move(provider.canonTag(own.ResourceType), handle, tag)
		}, 0)
	})
}

// transferOwned reserves all destination handles before releasing any source
// handle. Failed validation or allocation restores the destination table.
func transferOwned(src, dest *handleTable, prepare func(func(uint32, uint32, uint32) (uint32, error)) (abi.Value, error)) (abi.Value, error) {
	// The shared scheduler serializes transfers within a composition.
	// Public table operations acquire only one of these locks.
	src.mu.Lock()
	defer src.mu.Unlock()
	if src != dest {
		dest.mu.Lock()
		defer dest.mu.Unlock()
	}
	if src.closed || dest.closed {
		return nil, errHandleTableClosed
	}
	type transfer struct{ source, destination uint32 }
	var transfers []transfer
	seen := make(map[uint32]struct{})
	slots, free := len(dest.entries), dest.free
	result, err := prepare(func(sourceTag, handle, destTag uint32) (uint32, error) {
		if _, duplicate := seen[handle]; duplicate {
			return 0, fmt.Errorf("owned resource handle %d appears more than once in the transfer", handle)
		}
		entry, err := src.lookupTransferableOwn(sourceTag, handle)
		if err != nil {
			return 0, err
		}
		seen[handle] = struct{}{}
		if src == dest {
			if sourceTag != destTag {
				return 0, fmt.Errorf("resource handle %d cannot change type in the same table", handle)
			}
			return handle, nil
		}
		if uint32(len(dest.entries)-len(dest.free)) >= dest.limit {
			return 0, errHandleTableFull
		}
		minted := dest.addEntryLocked(&resourceEntry{typeIdx: destTag, rep: entry.rep, own: true})
		transfers = append(transfers, transfer{source: handle, destination: minted})
		return minted, nil
	})
	if err != nil {
		for _, move := range transfers {
			dest.entries[move.destination-1] = nil
		}
		dest.entries, dest.free = dest.entries[:slots], free
		return nil, err
	}
	for _, move := range transfers {
		src.removeEntryLocked(move.source)
	}
	return result, nil
}

// resultDescs returns the bound export's single result type, if any.
func resultDescs(be *boundExport) []binary.TypeDesc {
	if be.hasResult {
		return []binary.TypeDesc{be.resultType}
	}
	return nil
}
