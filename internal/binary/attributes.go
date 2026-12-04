package binary

import (
	"fmt"
	"strings"
)

func (a NameAttributes) present() bool {
	return a.Implements != "" || a.VersionSuffix != "" || a.ExternalID != nil
}

// Instantiation binds by name, including when an import carries metadata
// such as an implements annotation.
func validateAnnotatedBindings(c *Component) error {
	if err := validateResourceFunctionImports(c); err != nil {
		return err
	}
	if err := validateResourceFunctionExports(c); err != nil {
		return err
	}
	if err := validateInlineInstanceResourceFunctions(c); err != nil {
		return err
	}
	for _, im := range c.Imports {
		if im.ExternType == 0x04 {
			// The direct definition index is insufficient when components
			// enter the index space through imports or aliases.
			return nil
		}
	}
	for _, alias := range c.Aliases {
		if alias.Sort == 0x04 {
			return nil
		}
	}
	for _, instance := range c.Instances {
		if instance.Kind != 0 {
			continue
		}
		child, local := localNestedComponent(c, instance.ComponentIdx)
		if !local {
			continue
		}
		var arguments map[string]struct{}
		for _, im := range child.Imports {
			if !im.NameAttributes.present() {
				continue
			}
			if arguments == nil {
				arguments = make(map[string]struct{}, len(instance.Args))
				for _, arg := range instance.Args {
					arguments[arg.Name] = struct{}{}
				}
			}
			if _, found := arguments[im.Name]; !found {
				return fmt.Errorf("component instantiation missing import named %q", im.Name)
			}
		}
	}
	return nil
}

func validateResourceFunctionExports(c *Component) error {
	resources := make(map[uint32]map[string]struct{})
	for _, export := range c.Exports {
		if export.ExternType == 0x03 {
			if isResourceTypeIndex(c, export.ExternIndex) {
				identity := c.ResourceDefIndex(export.ExternIndex)
				names := resources[identity]
				if names == nil {
					names = make(map[string]struct{})
					resources[identity] = names
				}
				names[export.Name] = struct{}{}
			}
			continue
		}
		role, expectedName, annotated := annotatedResourceName(export.Name)
		if !annotated {
			continue
		}
		if role == "[static" {
			if !containsResourceName(resources, expectedName) {
				return fmt.Errorf("export %q requires a resource export named %q", export.Name, expectedName)
			}
			continue
		}
		typeIndex, known := c.localFuncType(export.ExternIndex)
		if !known {
			continue
		}
		typ, err := c.ResolveType(typeIndex)
		if err != nil {
			continue
		}
		fn, ok := typ.(FuncDesc)
		if !ok {
			return fmt.Errorf("export %q does not name a function type", export.Name)
		}
		resourceIndex, ok := resourceFunctionType(c, fn, role == "[constructor")
		if !ok {
			return fmt.Errorf("export %q has incompatible resource signature", export.Name)
		}
		actualNames, found := resources[c.ResourceDefIndex(resourceIndex)]
		if !found {
			return fmt.Errorf("export %q: resource used in function does not have a name in this context", export.Name)
		}
		if _, found := actualNames[expectedName]; !found {
			for actualName := range actualNames {
				return fmt.Errorf("export %q does not match resource name %q", export.Name, actualName)
			}
		}
	}
	return nil
}

func validateInlineInstanceResourceFunctions(c *Component) error {
	for _, instance := range c.Instances {
		if instance.Kind != 0x01 {
			continue
		}
		resourceNames := make(map[string]struct{})
		for _, export := range instance.Exports {
			if export.Sort == 0x03 {
				if isResourceTypeIndex(c, export.SortIdx) {
					resourceNames[export.Name] = struct{}{}
				}
				continue
			}
			role, resourceName, annotated := annotatedResourceName(export.Name)
			if !annotated {
				continue
			}
			if _, found := resourceNames[resourceName]; !found {
				return fmt.Errorf("inline instance export %q requires a resource export named %q", export.Name, resourceName)
			}
			if role != "[static" {
				// A bag-of-exports instance type abstracts a type export to a
				// fresh resource. A function over the component's private source
				// resource therefore cannot use that public name.
				return fmt.Errorf("inline instance export %q: resource used in function does not have a name in this context", export.Name)
			}
		}
	}
	return nil
}

func isResourceTypeIndex(c *Component, index uint32) bool {
	if typ, err := c.ResolveType(index); err == nil {
		_, resource := typ.(ResourceDesc)
		return resource
	}
	index = c.ResourceDefIndex(index)
	if uint64(index) >= uint64(len(c.TypeSpace)) {
		return false
	}
	entry := c.TypeSpace[index]
	if entry.Kind == TypeSpaceImport && uint64(entry.Import) < uint64(len(c.Imports)) &&
		c.Imports[entry.Import].ExternType == 0x03 && !c.Imports[entry.Import].TypeEqBound {
		return true
	}
	_, known := componentResourceIdentity(c, index, 0)
	return known
}

func containsResourceName(resources map[uint32]map[string]struct{}, name string) bool {
	for _, resourceNames := range resources {
		if _, found := resourceNames[name]; found {
			return true
		}
	}
	return false
}

type resourceImport struct {
	position  uint32
	typeIndex uint32
}

func validateResourceFunctionImports(c *Component) error {
	var resources map[string]resourceImport
	for i, im := range c.Imports {
		if len(im.Name) == 0 || im.Name[0] != '[' {
			continue
		}
		role, name, annotated := annotatedResourceName(im.Name)
		if !annotated {
			continue
		}
		if resources == nil {
			resources = make(map[string]resourceImport)
			for index, entry := range c.TypeSpace {
				if entry.Kind != TypeSpaceImport {
					continue
				}
				decl := c.Imports[entry.Import]
				if decl.TypeEqBound {
					typ, err := c.ResolveType(decl.TypeEqIndex)
					if _, resource := typ.(ResourceDesc); !resource && err == nil {
						continue
					}
				}
				resources[decl.Name] = resourceImport{entry.Import, uint32(index)}
			}
		}
		res, found := resources[name]
		if !found || res.position >= uint32(i) {
			return fmt.Errorf("import %q requires a preceding resource import named %q", im.Name, name)
		}
		if role == "[static" {
			continue
		}
		typ, err := c.ResolveType(im.ExternIndex)
		if err != nil {
			continue // A type from an unresolved outer component is checked when linked.
		}
		fn, ok := typ.(FuncDesc)
		if !ok {
			return fmt.Errorf("import %q does not name a function type", im.Name)
		}
		index, ok := resourceFunctionType(c, fn, role == "[constructor")
		if !ok || c.ResourceDefIndex(index) != c.ResourceDefIndex(res.typeIndex) {
			return fmt.Errorf("import %q has incompatible signature for resource %q", im.Name, name)
		}
	}
	return nil
}

func annotatedResourceName(name string) (role, resource string, annotated bool) {
	role, resource, found := strings.Cut(name, "]")
	if !found {
		return "", "", false
	}
	switch role {
	case "[constructor":
		return role, resource, true
	case "[method", "[static":
		resource, _, _ = strings.Cut(propertyName(resource), ".")
		return role, resource, true
	default:
		return "", "", false
	}
}

func resourceFunctionType(c *Component, fn FuncDesc, constructor bool) (uint32, bool) {
	if !constructor {
		if len(fn.Params) == 0 || fn.Params[0].Name != "self" {
			return 0, false
		}
		borrow, ok := resolveTypeRef(c, &fn.Params[0].Type).(BorrowDesc)
		return borrow.ResourceType, ok
	}
	result := fn.Results.Unnamed
	if result == nil && len(fn.Results.Named) == 1 {
		result = &fn.Results.Named[0].Type
	}
	typ := resolveTypeRef(c, result)
	if nested, ok := typ.(ResultDesc); ok {
		typ = resolveTypeRef(c, nested.Ok)
	}
	own, ok := typ.(OwnDesc)
	return own.ResourceType, ok
}

func resourceFunctionTypeInScope(scope *componentTypeScope, fn FuncDesc, constructor bool) (uint32, bool) {
	resolve := func(ref *TypeRef) TypeDesc {
		if ref == nil || ref.TypeIndex == nil {
			return nil
		}
		return scope.resolve(*ref.TypeIndex)
	}
	if !constructor {
		if len(fn.Params) == 0 || fn.Params[0].Name != "self" {
			return 0, false
		}
		borrow, ok := resolve(&fn.Params[0].Type).(BorrowDesc)
		return borrow.ResourceType, ok
	}
	result := fn.Results.Unnamed
	if result == nil && len(fn.Results.Named) == 1 {
		result = &fn.Results.Named[0].Type
	}
	typ := resolve(result)
	if nested, ok := typ.(ResultDesc); ok {
		typ = resolve(nested.Ok)
	}
	own, ok := typ.(OwnDesc)
	return own.ResourceType, ok
}

func resolveTypeRef(c *Component, ref *TypeRef) TypeDesc {
	if ref == nil || ref.TypeIndex == nil {
		return nil
	}
	typ, _ := c.ResolveType(*ref.TypeIndex)
	return typ
}
