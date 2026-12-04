package binary

import (
	"fmt"
	"slices"
	"strings"
)

// validateComponentInstantiationTypes checks statically-resolvable component
// definitions. Resource imports are generative, so matching a `sub resource`
// argument records a substitution which every later `eq` bound and function
// signature must consistently use.
func validateComponentInstantiationTypes(c *Component) error {
	for instanceIndex, instance := range c.Instances {
		if instance.Kind != 0 {
			continue
		}
		child, local := localNestedComponent(c, instance.ComponentIdx)
		if !local {
			continue
		}
		args := make(map[string]InstantiateArg, len(instance.Args))
		for _, arg := range instance.Args {
			args[arg.Name] = arg
		}
		matcher := componentTypeMatcher{
			expected: child, actual: c, resources: make(map[uint32]string), unknownResources: make(map[uint32]struct{}),
		}
		for importIndex, im := range child.Imports {
			arg, found := args[im.Name]
			if !found {
				return fmt.Errorf("component instance %d is missing import named %q", instanceIndex, im.Name)
			}
			if arg.Sort != im.ExternType {
				return fmt.Errorf("component instance %d argument %q has sort %#x, expected %#x", instanceIndex, im.Name, arg.Sort, im.ExternType)
			}
			switch im.ExternType {
			case 0x02:
				matcher.seen = nil
				if !matcher.matchRef(*im.ValueType, c.ValueSpace[arg.SortIdx]) {
					return fmt.Errorf("component instance %d value argument %q has an incompatible type", instanceIndex, im.Name)
				}
			case 0x03:
				childIndex, found := importedTypeIndex(child, uint32(importIndex))
				if !found {
					continue
				}
				if !im.TypeEqBound {
					if !isResourceTypeIndex(c, arg.SortIdx) {
						if !typeIndexStaticallyKnown(c, arg.SortIdx) {
							matcher.unknownResources[child.ResourceDefIndex(childIndex)] = struct{}{}
							continue
						}
						return fmt.Errorf("component instance %d argument %q is not a resource type", instanceIndex, im.Name)
					}
					identity, known := componentResourceIdentity(c, arg.SortIdx, 0)
					if !known {
						matcher.unknownResources[child.ResourceDefIndex(childIndex)] = struct{}{}
						continue
					}
					matcher.resources[child.ResourceDefIndex(childIndex)] = identity
					continue
				}
				if !matcher.matchTypeArgument(im.TypeEqIndex, arg.SortIdx) {
					return fmt.Errorf("component instance %d type argument %q does not match its equality bound", instanceIndex, im.Name)
				}
			case 0x01:
				expected, err := child.ResolveType(im.ExternIndex)
				if err != nil {
					continue
				}
				view, found := componentFunctionView(c, arg.SortIdx, 0)
				if !found {
					continue
				}
				matcher.seen = nil
				matcher.actualResolve = view.resolve
				matcher.actualResourceIdentity = view.resourceIdentity
				if !matcher.matchDesc(expected, view.desc) {
					return fmt.Errorf("component instance %d function argument %q has an incompatible type", instanceIndex, im.Name)
				}
				matcher.actualResolve = nil
				matcher.actualResourceIdentity = nil
			case 0x05:
				expectedType, err := child.ResolveType(im.ExternIndex)
				expected, ok := expectedType.(InstanceDesc)
				if err != nil || !ok {
					continue
				}
				actual, known := componentInstanceDesc(c, arg.SortIdx)
				if known && !instanceExportSortsMatch(expected, actual) {
					return fmt.Errorf("component instance %d instance argument %q has an incompatible export", instanceIndex, im.Name)
				}
				if name, mismatch := incompatibleInstanceFunction(child, expected, c, arg.SortIdx); mismatch {
					return fmt.Errorf("component instance %d instance argument %q function %q has an incompatible type", instanceIndex, im.Name, name)
				}
			}
		}
	}
	return nil
}

func componentInstanceDesc(c *Component, index uint32) (InstanceDesc, bool) {
	return resolveComponentInstanceDesc(c, index, 0)
}

func resolveComponentInstanceDesc(c *Component, index uint32, depth int) (InstanceDesc, bool) {
	if depth > resolveInstanceMaxDepth || uint64(index) >= uint64(len(c.ComponentInstanceSpace)) {
		return InstanceDesc{}, false
	}
	entry := c.ComponentInstanceSpace[index]
	switch entry.Kind {
	case ComponentInstanceFromImport:
		if uint64(entry.Import) >= uint64(len(c.Imports)) {
			return InstanceDesc{}, false
		}
		desc, err := c.ResolveType(c.Imports[entry.Import].ExternIndex)
		instance, ok := desc.(InstanceDesc)
		return instance, err == nil && ok
	case ComponentInstanceFromExport:
		if uint64(entry.Export) >= uint64(len(c.Exports)) {
			return InstanceDesc{}, false
		}
		export := c.Exports[entry.Export]
		if export.Ascribed && export.AscribedExternType == 0x05 {
			desc, err := c.ResolveType(export.AscribedTypeIndex)
			instance, ok := desc.(InstanceDesc)
			return instance, err == nil && ok
		}
		return resolveComponentInstanceDesc(c, export.ExternIndex, depth+1)
	case ComponentInstanceFromDefinition:
		if uint64(entry.Instance) >= uint64(len(c.Instances)) {
			return InstanceDesc{}, false
		}
		definition := c.Instances[entry.Instance]
		if definition.Kind != 0x01 {
			return InstanceDesc{}, false
		}
		return inlineInstanceDesc(c, definition), true
	case ComponentInstanceFromAlias:
		if uint64(entry.Alias) >= uint64(len(c.Aliases)) {
			return InstanceDesc{}, false
		}
		alias := c.Aliases[entry.Alias]
		if alias.TargetKind != 0x00 || uint64(alias.InstanceIdx) >= uint64(len(c.ComponentInstanceSpace)) {
			return InstanceDesc{}, false
		}
		source := c.ComponentInstanceSpace[alias.InstanceIdx]
		if source.Kind != ComponentInstanceFromDefinition || uint64(source.Instance) >= uint64(len(c.Instances)) {
			return InstanceDesc{}, false
		}
		definition := c.Instances[source.Instance]
		if definition.Kind != 0x00 {
			return InstanceDesc{}, false
		}
		child, local := localNestedComponent(c, definition.ComponentIdx)
		if !local {
			return InstanceDesc{}, false
		}
		for _, export := range child.Exports {
			if export.Name != alias.Name || export.ExternType != 0x05 {
				continue
			}
			if export.Ascribed && export.AscribedExternType == 0x05 {
				desc, err := child.ResolveType(export.AscribedTypeIndex)
				instance, ok := desc.(InstanceDesc)
				return instance, err == nil && ok
			}
			return resolveComponentInstanceDesc(child, export.ExternIndex, depth+1)
		}
	}
	return InstanceDesc{}, false
}

func inlineInstanceDesc(c *Component, definition Instance) InstanceDesc {
	desc := InstanceDesc{
		Exports: make(map[string]TypeRef), CoreModules: make(map[string]*CoreModuleType),
		TypeExports: make(map[string]uint32), OtherExports: make(map[string]byte), ExternalValid: true,
	}
	visibleTypes := make(map[uint32]struct{})
	for _, export := range definition.Exports {
		if export.Sort == 0x03 {
			visibleTypes[c.ResourceDefIndex(export.SortIdx)] = struct{}{}
		}
	}
	for _, export := range definition.Exports {
		switch export.Sort {
		case 0x01:
			// The declaration fixes the export sort even when its function
			// type lives in a different component's type index space.
			desc.Exports[export.Name] = TypeRef{}
			if function, known, err := c.componentFunctionDesc(export.SortIdx, 0); err == nil && known {
				desc.Exports[export.Name] = TypeRef{Definition: &function}
				if err := c.validateDescVisibility(function, false, make(map[uint32]struct{}), func(index uint32, _ TypeDesc) bool {
					_, found := visibleTypes[c.ResourceDefIndex(index)]
					return found
				}); err != nil {
					desc.ExternalValid = false
				}
			}
		case 0x03:
			desc.TypeExports[export.Name] = export.SortIdx
			if typ, err := c.ResolveType(export.SortIdx); err == nil {
				if err := c.validateDescVisibility(typ, true, make(map[uint32]struct{}), func(index uint32, _ TypeDesc) bool {
					_, found := visibleTypes[c.ResourceDefIndex(index)]
					return found
				}); err != nil {
					desc.ExternalValid = false
				}
			}
		case 0x00:
			if export.CoreSort == 0x11 {
				desc.CoreModules[export.Name] = nil
			} else {
				desc.OtherExports[export.Name] = export.Sort
			}
		default:
			desc.OtherExports[export.Name] = export.Sort
		}
	}
	return desc
}

func instanceExportSortsMatch(expected, actual InstanceDesc) bool {
	for name := range expected.Exports {
		if _, found := actual.Exports[name]; !found {
			return false
		}
	}
	for name := range expected.TypeExports {
		if _, found := actual.TypeExports[name]; !found {
			return false
		}
	}
	for name := range expected.CoreModules {
		if _, found := actual.CoreModules[name]; !found {
			return false
		}
	}
	for name, sort := range expected.OtherExports {
		if actual.OtherExports[name] != sort {
			return false
		}
	}
	return true
}

func incompatibleInstanceFunction(child *Component, expected InstanceDesc, parent *Component, actualIndex uint32) (string, bool) {
	names := make([]string, 0, len(expected.Exports))
	for name := range expected.Exports {
		names = append(names, name)
	}
	slices.Sort(names)
	resolveExpected := func(index uint32) (TypeDesc, error) {
		return resolveInstanceLocalType(child, expected, index, 0)
	}
	for _, name := range names {
		ref := expected.Exports[name]
		expectedType, known := typeRefDefinition(ref, resolveExpected)
		actual, found := instanceFunctionView(parent, actualIndex, name, 0)
		if !known || !found {
			continue
		}
		want, wantErr := structuralFunctionType(expectedType, resolveExpected)
		got, gotErr := structuralFunctionType(actual.desc, actual.resolve)
		// Resource identity can depend on arguments supplied to either
		// component. Leave those signatures to the resource-aware binding.
		if wantErr != nil || gotErr != nil {
			continue
		}
		matcher := componentTypeMatcher{expected: child, actual: parent}
		if !matcher.matchDesc(want, got) {
			return name, true
		}
	}
	return "", false
}

// structuralFunctionType expands references in a signature that has no
// nominal resources, so it can be compared outside its defining type space.
func structuralFunctionType(desc TypeDesc, resolve func(uint32) (TypeDesc, error)) (TypeDesc, error) {
	if _, ok := desc.(FuncDesc); !ok {
		return nil, fmt.Errorf("expected a function type")
	}
	cache := make(map[uint32]TypeDesc)
	var expand func(TypeDesc, int) (TypeDesc, error)
	expand = func(current TypeDesc, depth int) (TypeDesc, error) {
		if depth > maxComponentTypeDepth {
			return nil, fmt.Errorf("structural type is too deeply nested")
		}
		switch current.(type) {
		case ResourceDesc, OwnDesc, BorrowDesc:
			return nil, fmt.Errorf("structural type depends on resource identity")
		}
		var err error
		mapped := MapTypeReferences(current, func(ref TypeRef) TypeRef {
			if err != nil || ref.Primitive != "" {
				return ref
			}
			var child TypeDesc
			if ref.TypeIndex != nil {
				index := *ref.TypeIndex
				child = cache[index]
				if child == nil {
					child, err = resolve(index)
					if err == nil {
						child, err = expand(child, depth+1)
					}
					cache[index] = child
				}
			} else if ref.Definition != nil {
				child, err = expand(*ref.Definition, depth+1)
			} else {
				err = fmt.Errorf("unresolved structural type reference")
			}
			if primitive, ok := child.(PrimitiveDesc); ok {
				return TypeRef{Primitive: primitive.Prim}
			}
			return TypeRef{Definition: &child}
		})
		return mapped, err
	}
	return expand(desc, 0)
}

func localNestedComponent(c *Component, index uint32) (*Component, bool) {
	if len(c.componentSpace) == 0 {
		if uint64(index) < uint64(len(c.NestedComponents)) {
			return c.NestedComponents[index], true
		}
		return nil, false
	}
	if uint64(index) >= uint64(len(c.componentSpace)) {
		return nil, false
	}
	entry := c.componentSpace[index]
	if entry.kind != componentFromDefinition || uint64(entry.index) >= uint64(len(c.NestedComponents)) {
		return nil, false
	}
	return c.NestedComponents[entry.index], true
}

func importedTypeIndex(c *Component, importIndex uint32) (uint32, bool) {
	for index, entry := range c.TypeSpace {
		if entry.Kind == TypeSpaceImport && entry.Import == importIndex {
			return uint32(index), true
		}
	}
	return 0, false
}

type functionTypeView struct {
	desc             TypeDesc
	resolve          func(uint32) (TypeDesc, error)
	resourceIdentity func(uint32) (string, bool)
	resource         func(uint32) (DeclaredResource, bool)
}

// DeclaredResource identifies a resource by its local interface member name
// or, if Name is empty, by an index in the component's type space.
type DeclaredResource struct {
	Name      string
	TypeIndex uint32
	Interface Import
}

// DeclaredFunctionType resolves a function in its declaration scope and
// substitutes the host tags for its resource types.
func (c *Component) DeclaredFunctionType(index uint32, resourceTag func(DeclaredResource) (uint32, bool)) (FuncDesc, error) {
	declaredScope, declaredIndex := c.declaredInstanceFunction(index)
	var view functionTypeView
	if declaredScope == nil {
		var ok bool
		view, ok = componentFunctionView(c, index, 0)
		if !ok {
			return FuncDesc{}, fmt.Errorf("cannot resolve declared function type at index %d", index)
		}
	}
	return c.bindDeclaredFunctionType(declaredScope, declaredIndex, view, resourceTag)
}

// DeclaredInstanceFunctionType resolves a function on an imported instance
// even when no component function alias was declared for that member.
func (c *Component) DeclaredInstanceFunctionType(instance uint32, path []string, name string, resourceTag func(DeclaredResource) (uint32, bool)) (FuncDesc, error) {
	scope := c.declaredInstanceAt(instance, path)
	if scope != nil {
		if ref, ok := scope.instance.Exports[name]; ok && ref.TypeIndex != nil {
			return c.bindDeclaredFunctionType(scope, *ref.TypeIndex, functionTypeView{}, resourceTag)
		}
	}
	return FuncDesc{}, fmt.Errorf("component instance %d has no function %q", instance, name)
}

// DeclaredInstanceType returns the type of an imported instance or member.
func (c *Component) DeclaredInstanceType(instance uint32, path []string) (InstanceDesc, bool) {
	if scope := c.declaredInstanceAt(instance, path); scope != nil {
		return scope.instance, true
	}
	return InstanceDesc{}, false
}

func (c *Component) bindDeclaredFunctionType(declaredScope *declaredInstanceScope, declaredIndex uint32, view functionTypeView, resourceTag func(DeclaredResource) (uint32, bool)) (FuncDesc, error) {
	type declarationKey struct {
		index uint32
		scope *declaredInstanceScope
	}
	cache := make(map[declarationKey]TypeDesc)
	tagResource := func(index uint32, scope *declaredInstanceScope) (uint32, error) {
		var resource DeclaredResource
		var found bool
		if declaredScope != nil {
			var err error
			resource, found, err = c.declaredResourceType(scope, index)
			if err != nil {
				return 0, err
			}
		} else if view.resource != nil {
			resource, found = view.resource(index)
		}
		if found {
			if tag, ok := resourceTag(resource); ok {
				return tag, nil
			}
			if resource.Name != "" {
				return 0, fmt.Errorf("resource %q needs a host resource tag", resource.Name)
			}
		}
		return 0, fmt.Errorf("resource type %d needs an explicit host signature", index)
	}
	var bind func(TypeDesc, *declaredInstanceScope, int) (TypeDesc, error)
	resolve := func(index uint32, scope *declaredInstanceScope, depth int) (TypeDesc, error) {
		if depth > maxComponentTypeDepth {
			return nil, fmt.Errorf("declared function type is too deeply nested")
		}
		key := declarationKey{index, scope}
		if desc, ok := cache[key]; ok {
			return desc, nil
		}
		var desc TypeDesc
		var err error
		if declaredScope == nil {
			desc, err = view.resolve(index)
		} else {
			desc, scope, _, err = c.declaredTypeSource(scope, index)
		}
		if err != nil {
			return nil, err
		}
		desc, err = bind(desc, scope, depth)
		if err == nil {
			cache[key] = desc
		}
		return desc, err
	}
	bind = func(desc TypeDesc, scope *declaredInstanceScope, depth int) (TypeDesc, error) {
		switch resource := desc.(type) {
		case OwnDesc:
			tag, err := tagResource(resource.ResourceType, scope)
			return OwnDesc{ResourceType: tag}, err
		case BorrowDesc:
			tag, err := tagResource(resource.ResourceType, scope)
			return BorrowDesc{ResourceType: tag}, err
		}
		if typeDescReferencesResource(nil, desc, 0, nil) {
			return nil, fmt.Errorf("a captured resource-bearing type needs an explicit host signature")
		}
		return rebaseTypeReferences(desc, func(index uint32) (TypeDesc, error) {
			return resolve(index, scope, depth+1)
		})
	}
	var desc TypeDesc
	var err error
	if declaredScope != nil {
		desc, err = resolve(declaredIndex, declaredScope, 0)
	} else {
		desc, err = bind(view.desc, nil, 0)
	}
	if err != nil {
		return FuncDesc{}, err
	}
	fd, ok := desc.(FuncDesc)
	if !ok {
		return FuncDesc{}, fmt.Errorf("declared function has type %T, want function", desc)
	}
	return fd, nil
}

type declaredInstanceScope struct {
	instance InstanceDesc
	parent   *declaredInstanceScope
	imported Import
}

// DeclaredResourceExport resolves a resource export of an imported instance to
// its declaration, including equality aliases through nested interfaces.
func (c *Component) DeclaredResourceExport(instance uint32, name string) (DeclaredResource, bool) {
	return c.DeclaredResourceExportAt(instance, nil, name)
}

// DeclaredResourceExportAt resolves a resource inside a nested instance export.
func (c *Component) DeclaredResourceExportAt(instance uint32, path []string, name string) (DeclaredResource, bool) {
	scope := c.declaredInstanceAt(instance, path)
	if scope == nil {
		return DeclaredResource{}, false
	}
	index, ok := scope.instance.TypeExports[name]
	if !ok {
		return DeclaredResource{}, false
	}
	resource, found, err := c.declaredResourceType(scope, index)
	return resource, found && err == nil
}

func (c *Component) declaredResourceType(scope *declaredInstanceScope, index uint32) (DeclaredResource, bool, error) {
	desc, origin, target, err := c.declaredTypeSource(scope, index)
	if err != nil {
		return DeclaredResource{}, false, err
	}
	if _, resource := desc.(ResourceDesc); !resource {
		return DeclaredResource{}, false, nil
	}
	if origin == nil {
		return DeclaredResource{TypeIndex: target}, true, nil
	}
	resource, found := origin.instance.declaredResource(target)
	resource.Interface = origin.imported
	return resource, found, nil
}

// Return the declaration and its original scope. Rebase references only after
// resource indices have been translated using the interface that owns them.
func (c *Component) declaredTypeSource(scope *declaredInstanceScope, index uint32) (TypeDesc, *declaredInstanceScope, uint32, error) {
	for depth := 0; depth <= maxTypeAliasDepth; depth++ {
		if scope == nil {
			desc, err := c.ResolveType(index)
			return desc, nil, index, err
		}
		if uint64(index) >= uint64(len(scope.instance.Types)) {
			break
		}
		if target, ok := scope.instance.localAliases[index]; ok {
			index = target
			continue
		}
		if target, ok := scope.instance.outerAliases[index]; ok {
			if lexical := scope.instance.outerComponent; lexical != nil {
				desc, err := lexical.resolveCapturedType(target, 0, 1, make(map[uint32]TypeDesc))
				return desc, nil, target, err
			}
			scope, index = nil, target
			continue
		}
		if alias, ok := scope.instance.enclosingAliases[index]; ok {
			for hop := uint32(0); hop < alias.count && scope != nil; hop++ {
				scope = scope.parent
			}
			if scope == nil {
				break
			}
			index = alias.index
			continue
		}
		if desc := scope.instance.Types[index]; desc != nil {
			return desc, scope, index, nil
		}
		break
	}
	return nil, nil, 0, fmt.Errorf("instance-local type index %d is unavailable", index)
}

func (c *Component) declaredInstanceFunction(index uint32) (*declaredInstanceScope, uint32) {
	for depth := 0; depth < resolveInstanceMaxDepth && uint64(index) < uint64(len(c.ComponentFuncSpace)); depth++ {
		entry := c.ComponentFuncSpace[index]
		switch entry.Kind {
		case ComponentFuncFromExport:
			if uint64(entry.Export) < uint64(len(c.Exports)) && !c.Exports[entry.Export].Ascribed {
				index = c.Exports[entry.Export].ExternIndex
				continue
			}
		case ComponentFuncFromAlias:
			if uint64(entry.Alias) < uint64(len(c.Aliases)) {
				alias := c.Aliases[entry.Alias]
				if alias.TargetKind == 0 && alias.Sort == 1 {
					if scope := c.declaredInstanceScope(alias.InstanceIdx, 0); scope != nil {
						if ref, ok := scope.instance.Exports[alias.Name]; ok && ref.TypeIndex != nil {
							return scope, *ref.TypeIndex
						}
					}
				}
			}
		}
		break
	}
	return nil, 0
}

func (c *Component) declaredInstanceScope(index uint32, depth int) *declaredInstanceScope {
	if depth >= resolveInstanceMaxDepth || uint64(index) >= uint64(len(c.ComponentInstanceSpace)) {
		return nil
	}
	entry := c.ComponentInstanceSpace[index]
	switch entry.Kind {
	case ComponentInstanceFromImport:
		if uint64(entry.Import) < uint64(len(c.Imports)) {
			imported := c.Imports[entry.Import]
			desc, err := c.ResolveType(imported.ExternIndex)
			if instance, ok := desc.(InstanceDesc); err == nil && ok {
				return &declaredInstanceScope{instance: instance, imported: imported}
			}
		}
	case ComponentInstanceFromExport:
		if uint64(entry.Export) < uint64(len(c.Exports)) {
			return c.declaredInstanceScope(c.Exports[entry.Export].ExternIndex, depth+1)
		}
	case ComponentInstanceFromAlias:
		if uint64(entry.Alias) < uint64(len(c.Aliases)) {
			alias := c.Aliases[entry.Alias]
			if alias.TargetKind == 0 && alias.Sort == 5 {
				return c.declaredChildInstance(c.declaredInstanceScope(alias.InstanceIdx, depth+1), alias.Name)
			}
		}
	}
	return nil
}

func (c *Component) declaredInstanceAt(index uint32, path []string) *declaredInstanceScope {
	scope := c.declaredInstanceScope(index, 0)
	for _, member := range path {
		scope = c.declaredChildInstance(scope, member)
		if scope == nil {
			break
		}
	}
	return scope
}

func (c *Component) declaredChildInstance(parent *declaredInstanceScope, name string) *declaredInstanceScope {
	if parent != nil {
		if index, ok := parent.instance.InstanceExports[name]; ok {
			desc, lexicalParent, _, err := c.declaredTypeSource(parent, index)
			if instance, ok := desc.(InstanceDesc); err == nil && ok {
				if instance.outerComponent == nil {
					instance.outerComponent = parent.instance.outerComponent
				}
				return &declaredInstanceScope{instance: instance, parent: lexicalParent, imported: parent.imported.NestedInstance(name)}
			}
		}
	}
	return nil
}

func componentFunctionView(c *Component, index uint32, depth int) (functionTypeView, bool) {
	if depth > resolveInstanceMaxDepth || uint64(index) >= uint64(len(c.ComponentFuncSpace)) {
		return functionTypeView{}, false
	}
	entry := c.ComponentFuncSpace[index]
	switch entry.Kind {
	case ComponentFuncFromImport:
		if uint64(entry.Import) >= uint64(len(c.Imports)) {
			return functionTypeView{}, false
		}
		desc, err := c.ResolveType(c.Imports[entry.Import].ExternIndex)
		return componentFunctionLocalView(c, desc, err)
	case ComponentFuncFromCanonLift:
		if uint64(entry.Canon) >= uint64(len(c.Canons)) {
			return functionTypeView{}, false
		}
		desc, err := c.ResolveType(c.Canons[entry.Canon].TypeIdx)
		return componentFunctionLocalView(c, desc, err)
	case ComponentFuncFromExport:
		if uint64(entry.Export) >= uint64(len(c.Exports)) {
			return functionTypeView{}, false
		}
		export := c.Exports[entry.Export]
		if export.Ascribed && export.AscribedExternType == 0x01 {
			desc, err := c.ResolveType(export.AscribedTypeIndex)
			return componentFunctionLocalView(c, desc, err)
		}
		return componentFunctionView(c, export.ExternIndex, depth+1)
	case ComponentFuncFromAlias:
		if uint64(entry.Alias) >= uint64(len(c.Aliases)) {
			return functionTypeView{}, false
		}
		alias := c.Aliases[entry.Alias]
		if alias.TargetKind != 0x00 || uint64(alias.InstanceIdx) >= uint64(len(c.ComponentInstanceSpace)) {
			return functionTypeView{}, false
		}
		return instanceFunctionView(c, alias.InstanceIdx, alias.Name, depth+1)
	}
	return functionTypeView{}, false
}

func componentFunctionLocalView(c *Component, desc TypeDesc, err error) (functionTypeView, bool) {
	if err != nil {
		return functionTypeView{}, false
	}
	if _, ok := desc.(FuncDesc); !ok {
		return functionTypeView{}, false
	}
	return functionTypeView{
		desc: desc, resolve: c.ResolveType,
		resourceIdentity: func(index uint32) (string, bool) { return componentResourceIdentity(c, index, 0) },
		resource: func(index uint32) (DeclaredResource, bool) {
			return DeclaredResource{TypeIndex: index}, true
		},
	}, true
}

func instanceFunctionView(c *Component, instanceIndex uint32, name string, depth int) (functionTypeView, bool) {
	if depth > resolveInstanceMaxDepth || uint64(instanceIndex) >= uint64(len(c.ComponentInstanceSpace)) {
		return functionTypeView{}, false
	}
	entry := c.ComponentInstanceSpace[instanceIndex]
	switch entry.Kind {
	case ComponentInstanceFromExport:
		if uint64(entry.Export) >= uint64(len(c.Exports)) {
			return functionTypeView{}, false
		}
		return instanceFunctionView(c, c.Exports[entry.Export].ExternIndex, name, depth+1)
	case ComponentInstanceFromImport:
		if uint64(entry.Import) >= uint64(len(c.Imports)) {
			return functionTypeView{}, false
		}
		typ, err := c.ResolveType(c.Imports[entry.Import].ExternIndex)
		instance, ok := typ.(InstanceDesc)
		if err != nil || !ok {
			return functionTypeView{}, false
		}
		ref, found := instance.Exports[name]
		if !found || ref.TypeIndex == nil {
			return functionTypeView{}, false
		}
		desc, err := resolveInstanceLocalType(c, instance, *ref.TypeIndex, 0)
		if err != nil {
			return functionTypeView{}, false
		}
		return functionTypeView{
			desc:     desc,
			resolve:  func(index uint32) (TypeDesc, error) { return resolveInstanceLocalType(c, instance, index, 0) },
			resource: instance.declaredResource,
			resourceIdentity: func(index uint32) (string, bool) {
				return importedInstanceResourceIdentity(c, instance, entry.Import, index)
			},
		}, true
	case ComponentInstanceFromAlias:
		instance, ok := importedInstanceDescriptor(c, instanceIndex, depth)
		if !ok {
			return functionTypeView{}, false
		}
		ref, ok := instance.Exports[name]
		if !ok || ref.TypeIndex == nil {
			return functionTypeView{}, false
		}
		resolve := func(index uint32) (TypeDesc, error) {
			return resolveInstanceLocalType(c, instance, index, 0)
		}
		desc, err := resolve(*ref.TypeIndex)
		return functionTypeView{
			desc:     desc,
			resolve:  resolve,
			resource: instance.declaredResource,
		}, err == nil
	case ComponentInstanceFromDefinition:
		if uint64(entry.Instance) >= uint64(len(c.Instances)) {
			return functionTypeView{}, false
		}
		definition := c.Instances[entry.Instance]
		if definition.Kind == 0x01 {
			for _, export := range definition.Exports {
				if export.Name == name && export.Sort == 0x01 {
					return componentFunctionView(c, export.SortIdx, depth+1)
				}
			}
			return functionTypeView{}, false
		}
		child, local := localNestedComponent(c, definition.ComponentIdx)
		if !local {
			return functionTypeView{}, false
		}
		for _, export := range child.Exports {
			if export.Name != name || export.ExternType != 0x01 {
				continue
			}
			var desc TypeDesc
			var err error
			if export.Ascribed && export.AscribedExternType == 0x01 {
				desc, err = child.ResolveType(export.AscribedTypeIndex)
			} else {
				view, known := componentFunctionView(child, export.ExternIndex, depth+1)
				if !known {
					return functionTypeView{}, false
				}
				desc = view.desc
			}
			if err != nil {
				return functionTypeView{}, false
			}
			return functionTypeView{
				desc: desc, resolve: child.ResolveType,
				resourceIdentity: func(index uint32) (string, bool) {
					return instantiatedChildResourceIdentity(c, definition, entry.Instance, child, index)
				},
			}, true
		}
	}
	return functionTypeView{}, false
}

func importedInstanceDescriptor(c *Component, index uint32, depth int) (InstanceDesc, bool) {
	if depth > resolveInstanceMaxDepth || uint64(index) >= uint64(len(c.ComponentInstanceSpace)) {
		return InstanceDesc{}, false
	}
	entry := c.ComponentInstanceSpace[index]
	switch entry.Kind {
	case ComponentInstanceFromImport:
		if uint64(entry.Import) < uint64(len(c.Imports)) {
			desc, err := c.ResolveType(c.Imports[entry.Import].ExternIndex)
			instance, ok := desc.(InstanceDesc)
			return instance, err == nil && ok
		}
	case ComponentInstanceFromExport:
		if uint64(entry.Export) < uint64(len(c.Exports)) {
			return importedInstanceDescriptor(c, c.Exports[entry.Export].ExternIndex, depth+1)
		}
	case ComponentInstanceFromAlias:
		if uint64(entry.Alias) < uint64(len(c.Aliases)) {
			alias := c.Aliases[entry.Alias]
			if alias.TargetKind == 0 && alias.Sort == 5 {
				parent, ok := importedInstanceDescriptor(c, alias.InstanceIdx, depth+1)
				if ok {
					nested, err := c.ResolveInstanceExport(parent, alias.Name)
					return nested, err == nil
				}
			}
		}
	}
	return InstanceDesc{}, false
}

func resolveInstanceLocalType(c *Component, instance InstanceDesc, index uint32, depth int) (TypeDesc, error) {
	if depth > maxTypeAliasDepth || uint64(index) >= uint64(len(instance.Types)) {
		return nil, fmt.Errorf("instance-local type index %d is unavailable", index)
	}
	if target, found := instance.localAliases[index]; found {
		return resolveInstanceLocalType(c, instance, target, depth+1)
	}
	if outer, found := instance.outerAliases[index]; found {
		if instance.outerComponent != nil {
			c = instance.outerComponent
		}
		return c.resolveCapturedType(outer, 0, 1, make(map[uint32]TypeDesc))
	}
	if instance.Types[index] == nil {
		return nil, fmt.Errorf("instance-local type index %d is unresolved", index)
	}
	desc := instance.Types[index]
	if nested, ok := desc.(InstanceDesc); ok && nested.outerComponent == nil {
		nested.outerComponent = instance.outerComponent
		desc = nested
	}
	return desc, nil
}

func importedInstanceResourceIdentity(c *Component, instance InstanceDesc, importIndex, index uint32) (string, bool) {
	root := index
	for depth := 0; depth <= maxTypeAliasDepth; depth++ {
		if target, found := instance.localAliases[root]; found {
			root = target
			continue
		}
		if outer, found := instance.outerAliases[root]; found {
			return componentResourceIdentity(c, outer, 0)
		}
		break
	}
	if uint64(root) >= uint64(len(instance.Types)) {
		return "", false
	}
	if _, resource := instance.Types[root].(ResourceDesc); !resource {
		return "", false
	}
	for exportName, exportIndex := range instance.TypeExports {
		candidate := exportIndex
		for depth := 0; depth <= maxTypeAliasDepth; depth++ {
			if target, found := instance.localAliases[candidate]; found {
				candidate = target
				continue
			}
			break
		}
		if candidate == root {
			return fmt.Sprintf("import-instance:%d:%s", importIndex, exportName), true
		}
	}
	return "", false
}

func instantiatedChildResourceIdentity(parent *Component, definition Instance, definitionIndex uint32, child *Component, index uint32) (string, bool) {
	root := child.ResourceDefIndex(index)
	if uint64(root) < uint64(len(child.TypeSpace)) {
		entry := child.TypeSpace[root]
		if entry.Kind == TypeSpaceImport && uint64(entry.Import) < uint64(len(child.Imports)) {
			name := child.Imports[entry.Import].Name
			for _, arg := range definition.Args {
				if arg.Name == name && arg.Sort == 0x03 {
					return componentResourceIdentity(parent, arg.SortIdx, 0)
				}
			}
		}
	}
	identity, known := componentResourceIdentity(child, index, 0)
	if !known {
		return "", false
	}
	return fmt.Sprintf("instance:%d:%s", definitionIndex, identity), true
}

// A type exported by an instantiated component keeps that component's
// descriptor indices, with resource identities substituted at instantiation.
func instantiatedTypeArgument(c *Component, index uint32) (functionTypeView, bool) {
	index = c.ResourceDefIndex(index)
	if uint64(index) >= uint64(len(c.TypeSpace)) {
		return functionTypeView{}, false
	}
	entry := c.TypeSpace[index]
	if entry.Kind != TypeSpaceAlias || uint64(entry.Alias) >= uint64(len(c.Aliases)) {
		return functionTypeView{}, false
	}
	alias := c.Aliases[entry.Alias]
	if alias.TargetKind != 0 || alias.Sort != 3 || uint64(alias.InstanceIdx) >= uint64(len(c.ComponentInstanceSpace)) {
		return functionTypeView{}, false
	}
	instance := c.ComponentInstanceSpace[alias.InstanceIdx]
	if instance.Kind != ComponentInstanceFromDefinition || uint64(instance.Instance) >= uint64(len(c.Instances)) {
		return functionTypeView{}, false
	}
	definition := c.Instances[instance.Instance]
	if definition.Kind != 0 {
		return functionTypeView{}, false
	}
	child, local := localNestedComponent(c, definition.ComponentIdx)
	if !local {
		return functionTypeView{}, false
	}
	for _, export := range child.Exports {
		if export.ExternType == 3 && export.Name == alias.Name {
			desc, err := child.ResolveType(export.ExternIndex)
			return functionTypeView{
				desc: desc, resolve: child.ResolveType,
				resourceIdentity: func(index uint32) (string, bool) {
					return instantiatedChildResourceIdentity(c, definition, instance.Instance, child, index)
				},
			}, err == nil
		}
	}
	return functionTypeView{}, false
}

type componentTypeMatcher struct {
	expected, actual       *Component
	resources              map[uint32]string
	unknownResources       map[uint32]struct{}
	seen                   map[[2]uint32]struct{}
	actualResolve          func(uint32) (TypeDesc, error)
	actualResourceIdentity func(uint32) (string, bool)
}

func (m *componentTypeMatcher) matchTypeArgument(expected, actual uint32) bool {
	m.seen = nil
	if _, resource := m.resources[m.expected.ResourceDefIndex(expected)]; resource {
		return m.matchIndex(expected, actual)
	}
	view, scoped := instantiatedTypeArgument(m.actual, actual)
	if !scoped {
		return m.matchIndex(expected, actual)
	}
	desc, err := m.expected.ResolveType(expected)
	if err != nil {
		return false
	}
	m.actualResolve, m.actualResourceIdentity = view.resolve, view.resourceIdentity
	matched := m.matchDesc(desc, view.desc)
	m.actualResolve, m.actualResourceIdentity = nil, nil
	return matched
}

func (m *componentTypeMatcher) matchIndex(expected, actual uint32) bool {
	expected = m.expected.ResourceDefIndex(expected)
	if m.actualResolve == nil {
		actual = m.actual.ResourceDefIndex(actual)
	}
	if _, unknown := m.unknownResources[expected]; unknown {
		return true
	}
	if mapped, found := m.resources[expected]; found {
		var actualIdentity string
		var known bool
		if m.actualResourceIdentity != nil {
			actualIdentity, known = m.actualResourceIdentity(actual)
		} else {
			actualIdentity, known = componentResourceIdentity(m.actual, actual, 0)
		}
		return known && mapped == actualIdentity
	}
	pair := [2]uint32{expected, actual}
	if _, found := m.seen[pair]; found {
		return true
	}
	if m.seen == nil {
		m.seen = make(map[[2]uint32]struct{})
	}
	m.seen[pair] = struct{}{}
	expectedDesc, expectedErr := m.expected.ResolveType(expected)
	var actualDesc TypeDesc
	var actualErr error
	if m.actualResolve != nil {
		actualDesc, actualErr = m.actualResolve(actual)
	} else {
		actualDesc, actualErr = m.actual.ResolveType(actual)
	}
	if expectedErr != nil || actualErr != nil {
		return false
	}
	return m.matchDesc(expectedDesc, actualDesc)
}

func componentResourceIdentity(c *Component, index uint32, depth int) (string, bool) {
	if depth > resolveInstanceMaxDepth || uint64(index) >= uint64(len(c.TypeSpace)) {
		return "", false
	}
	entry := c.TypeSpace[index]
	if entry.Kind == TypeSpaceAlias && uint64(entry.Alias) < uint64(len(c.Aliases)) {
		alias := c.Aliases[entry.Alias]
		if alias.Sort == 0x03 && alias.TargetKind == 0x00 {
			return instanceResourceIdentity(c, alias.InstanceIdx, alias.Name, depth+1)
		}
	}
	root := c.ResourceDefIndex(index)
	if resolved, err := c.ResolveType(root); err == nil {
		if _, resource := resolved.(ResourceDesc); !resource {
			return "", false
		}
		return fmt.Sprintf("local:%d", root), true
	}
	if uint64(root) < uint64(len(c.TypeSpace)) {
		entry := c.TypeSpace[root]
		if entry.Kind == TypeSpaceImport && uint64(entry.Import) < uint64(len(c.Imports)) {
			im := c.Imports[entry.Import]
			if im.ExternType == 0x03 && !im.TypeEqBound {
				return fmt.Sprintf("local:%d", root), true
			}
		}
	}
	return "", false
}

func instanceResourceIdentity(c *Component, instanceIndex uint32, exportName string, depth int) (string, bool) {
	return instanceResourcePathIdentity(c, instanceIndex, []string{exportName}, depth)
}

func instanceResourcePathIdentity(c *Component, instanceIndex uint32, path []string, depth int) (string, bool) {
	if depth > resolveInstanceMaxDepth || len(path) == 0 || uint64(instanceIndex) >= uint64(len(c.ComponentInstanceSpace)) {
		return "", false
	}
	entry := c.ComponentInstanceSpace[instanceIndex]
	switch entry.Kind {
	case ComponentInstanceFromImport:
		return fmt.Sprintf("import-instance:%d:%s", entry.Import, strings.Join(path, "/")), true
	case ComponentInstanceFromExport:
		if uint64(entry.Export) >= uint64(len(c.Exports)) {
			return "", false
		}
		return instanceResourcePathIdentity(c, c.Exports[entry.Export].ExternIndex, path, depth+1)
	case ComponentInstanceFromAlias:
		if uint64(entry.Alias) >= uint64(len(c.Aliases)) {
			return "", false
		}
		alias := c.Aliases[entry.Alias]
		if alias.TargetKind != 0x00 {
			return "", false
		}
		return instanceResourcePathIdentity(c, alias.InstanceIdx, append([]string{alias.Name}, path...), depth+1)
	case ComponentInstanceFromDefinition:
		if uint64(entry.Instance) >= uint64(len(c.Instances)) {
			return "", false
		}
		definition := c.Instances[entry.Instance]
		if definition.Kind == 0x01 {
			for _, export := range definition.Exports {
				if export.Name != path[0] {
					continue
				}
				if len(path) == 1 && export.Sort == 0x03 {
					return componentResourceIdentity(c, export.SortIdx, depth+1)
				}
				if len(path) > 1 && export.Sort == 0x05 {
					return instanceResourcePathIdentity(c, export.SortIdx, path[1:], depth+1)
				}
			}
			return "", false
		}
		child, local := localNestedComponent(c, definition.ComponentIdx)
		if !local {
			if uint64(definition.ComponentIdx) < uint64(len(c.componentSpace)) {
				componentEntry := c.componentSpace[definition.ComponentIdx]
				if componentEntry.kind == componentFromImport && uint64(componentEntry.index) < uint64(len(c.Imports)) {
					typ, err := c.ResolveType(c.Imports[componentEntry.index].ExternIndex)
					if component, ok := typ.(ComponentDesc); err == nil && ok {
						if len(path) == 1 {
							identity, found := component.ResourceExports[path[0]]
							if !found {
								return "", false
							}
							return fmt.Sprintf("component-instance:%d:resource:%d", entry.Instance, identity), true
						}
					}
				}
			}
			return "", false
		}
		for exportIndex, export := range child.Exports {
			if export.Name != path[0] {
				continue
			}
			if len(path) > 1 && export.ExternType == 0x05 {
				if parentInstance, ok := instantiatedChildInstanceArgument(c, definition, child, export.ExternIndex); ok {
					return instanceResourcePathIdentity(c, parentInstance, path[1:], depth+1)
				}
				return "", false
			}
			if len(path) != 1 || export.ExternType != 0x03 {
				continue
			}
			if export.Ascribed && !export.AscribedTypeBound {
				return fmt.Sprintf("instance:%d:fresh-export:%d", entry.Instance, exportIndex), true
			}
			childRoot := child.ResourceDefIndex(export.ExternIndex)
			if uint64(childRoot) < uint64(len(child.TypeSpace)) {
				childEntry := child.TypeSpace[childRoot]
				if childEntry.Kind == TypeSpaceImport && uint64(childEntry.Import) < uint64(len(child.Imports)) {
					name := child.Imports[childEntry.Import].Name
					for _, arg := range definition.Args {
						if arg.Name == name && arg.Sort == 0x03 {
							return componentResourceIdentity(c, arg.SortIdx, depth+1)
						}
					}
				}
			}
			childIdentity, ok := componentResourceIdentity(child, export.ExternIndex, depth+1)
			if !ok {
				return "", false
			}
			return fmt.Sprintf("instance:%d:%s", entry.Instance, childIdentity), true
		}
	}
	return "", false
}

func instantiatedChildInstanceArgument(parent *Component, definition Instance, child *Component, childIndex uint32) (uint32, bool) {
	for depth := 0; depth <= resolveInstanceMaxDepth && uint64(childIndex) < uint64(len(child.ComponentInstanceSpace)); depth++ {
		entry := child.ComponentInstanceSpace[childIndex]
		switch entry.Kind {
		case ComponentInstanceFromExport:
			if uint64(entry.Export) >= uint64(len(child.Exports)) {
				return 0, false
			}
			childIndex = child.Exports[entry.Export].ExternIndex
		case ComponentInstanceFromImport:
			if uint64(entry.Import) >= uint64(len(child.Imports)) {
				return 0, false
			}
			name := child.Imports[entry.Import].Name
			for _, arg := range definition.Args {
				if arg.Name == name && arg.Sort == 0x05 {
					return arg.SortIdx, true
				}
			}
			return 0, false
		default:
			return 0, false
		}
	}
	return 0, false
}

func typeIndexStaticallyKnown(c *Component, index uint32) bool {
	if _, err := c.ResolveType(index); err == nil {
		return true
	}
	index = c.ResourceDefIndex(index)
	if uint64(index) >= uint64(len(c.TypeSpace)) {
		return false
	}
	entry := c.TypeSpace[index]
	return entry.Kind == TypeSpaceImport && uint64(entry.Import) < uint64(len(c.Imports)) &&
		c.Imports[entry.Import].ExternType == 0x03 && !c.Imports[entry.Import].TypeEqBound
}

func (m *componentTypeMatcher) matchRef(expected, actual TypeRef) bool {
	if expected.TypeIndex != nil && actual.TypeIndex != nil {
		return m.matchIndex(*expected.TypeIndex, *actual.TypeIndex)
	}
	// Instance export aliases can carry an inline definition for an
	// instance-local type that has no index in the enclosing component.
	actualResolve := m.actualResolve
	if actualResolve == nil {
		actualResolve = m.actual.ResolveType
	}
	expectedDesc, expectedOK := typeRefDefinition(expected, m.expected.ResolveType)
	actualDesc, actualOK := typeRefDefinition(actual, actualResolve)
	return expectedOK && actualOK && m.matchDesc(expectedDesc, actualDesc)
}

func typeRefDefinition(ref TypeRef, resolve func(uint32) (TypeDesc, error)) (TypeDesc, bool) {
	if ref.Definition != nil {
		return *ref.Definition, true
	}
	if ref.Primitive != "" {
		return PrimitiveDesc{Prim: ref.Primitive}, true
	}
	if ref.TypeIndex != nil {
		desc, err := resolve(*ref.TypeIndex)
		return desc, err == nil
	}
	return nil, false
}

func (m *componentTypeMatcher) matchOptionalRef(expected, actual *TypeRef) bool {
	return expected == nil && actual == nil || expected != nil && actual != nil && m.matchRef(*expected, *actual)
}

func (m *componentTypeMatcher) matchDesc(expected, actual TypeDesc) bool {
	switch expected := expected.(type) {
	case PrimitiveDesc:
		actual, ok := actual.(PrimitiveDesc)
		return ok && expected.Prim == actual.Prim
	case ResourceDesc:
		_, ok := actual.(ResourceDesc)
		return ok
	case OwnDesc:
		actual, ok := actual.(OwnDesc)
		return ok && m.matchIndex(expected.ResourceType, actual.ResourceType)
	case BorrowDesc:
		actual, ok := actual.(BorrowDesc)
		return ok && m.matchIndex(expected.ResourceType, actual.ResourceType)
	case ListDesc:
		actual, ok := actual.(ListDesc)
		return ok && m.matchRef(expected.Element, actual.Element)
	case FixedLengthListDesc:
		actual, ok := actual.(FixedLengthListDesc)
		return ok && expected.Length == actual.Length && m.matchRef(expected.Element, actual.Element)
	case MapDesc:
		actual, ok := actual.(MapDesc)
		return ok && m.matchRef(expected.Key, actual.Key) && m.matchRef(expected.Value, actual.Value)
	case OptionDesc:
		actual, ok := actual.(OptionDesc)
		return ok && m.matchRef(expected.Element, actual.Element)
	case ResultDesc:
		actual, ok := actual.(ResultDesc)
		return ok && m.matchOptionalRef(expected.Ok, actual.Ok) && m.matchOptionalRef(expected.Err, actual.Err)
	case StreamDesc:
		actual, ok := actual.(StreamDesc)
		return ok && m.matchOptionalRef(expected.Element, actual.Element)
	case FutureDesc:
		actual, ok := actual.(FutureDesc)
		return ok && m.matchOptionalRef(expected.Element, actual.Element)
	case TupleDesc:
		actual, ok := actual.(TupleDesc)
		if !ok || len(expected.Elements) != len(actual.Elements) {
			return false
		}
		for i := range expected.Elements {
			if !m.matchRef(expected.Elements[i], actual.Elements[i]) {
				return false
			}
		}
		return true
	case RecordDesc:
		actual, ok := actual.(RecordDesc)
		if !ok || len(expected.Fields) != len(actual.Fields) {
			return false
		}
		for i := range expected.Fields {
			if expected.Fields[i].Name != actual.Fields[i].Name || !m.matchRef(expected.Fields[i].Type, actual.Fields[i].Type) {
				return false
			}
		}
		return true
	case VariantDesc:
		actual, ok := actual.(VariantDesc)
		if !ok || len(expected.Cases) != len(actual.Cases) {
			return false
		}
		for i := range expected.Cases {
			if expected.Cases[i].Name != actual.Cases[i].Name || !m.matchOptionalRef(expected.Cases[i].Type, actual.Cases[i].Type) {
				return false
			}
		}
		return true
	case FlagsDesc:
		actual, ok := actual.(FlagsDesc)
		return ok && slices.Equal(expected.Names, actual.Names)
	case EnumDesc:
		actual, ok := actual.(EnumDesc)
		return ok && slices.Equal(expected.Cases, actual.Cases)
	case FuncDesc:
		actual, ok := actual.(FuncDesc)
		if !ok || expected.Async != actual.Async || len(expected.Params) != len(actual.Params) || len(expected.Results.Named) != len(actual.Results.Named) {
			return false
		}
		for i := range expected.Params {
			if expected.Params[i].Name != actual.Params[i].Name || !m.matchRef(expected.Params[i].Type, actual.Params[i].Type) {
				return false
			}
		}
		if !m.matchOptionalRef(expected.Results.Unnamed, actual.Results.Unnamed) {
			return false
		}
		for i := range expected.Results.Named {
			if expected.Results.Named[i].Name != actual.Results.Named[i].Name || !m.matchRef(expected.Results.Named[i].Type, actual.Results.Named[i].Type) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
