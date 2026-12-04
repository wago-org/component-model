package binary

import (
	"fmt"

	corewasm "github.com/wago-org/wago/src/core/compiler/wasm"
)

const maxCoreFunctionResolutionDepth = 64

func coreFunctionSignature(c *Component, index uint32, depth int) (*corewasm.CompType, bool, error) {
	if depth > maxCoreFunctionResolutionDepth || uint64(index) >= uint64(len(c.CoreFuncSpace)) {
		return nil, false, nil
	}
	entry := c.CoreFuncSpace[index]
	switch entry.Kind {
	case CoreFuncFromAlias:
		if uint64(entry.Alias) >= uint64(len(c.Aliases)) {
			return nil, false, nil
		}
		alias := c.Aliases[entry.Alias]
		if alias.Sort != 0x00 || alias.CoreSort != 0x00 || alias.TargetKind != 0x01 {
			return nil, false, nil
		}
		return coreInstanceFunctionSignature(c, alias.InstanceIdx, alias.Name, depth+1)
	case CoreFuncFromCanon:
		if uint64(entry.Canon) >= uint64(len(c.Canons)) {
			return nil, false, nil
		}
		canon := c.Canons[entry.Canon]
		if canon.Kind != CanonKindLower {
			return nil, false, nil
		}
		signature, err := c.loweredCoreFunctionType(canon)
		return signature, err == nil, nil
	default:
		return nil, false, nil
	}
}

// LoweredCoreTypeNames returns the flattened core signature of a lowering
// whose function type is defined in this component's type space.
func (c *Component) LoweredCoreTypeNames(canon Canon) (params, results []string, err error) {
	signature, err := c.loweredCoreFunctionType(canon)
	if err != nil {
		return nil, nil, err
	}
	for _, param := range signature.Params {
		params = append(params, param.String())
	}
	for _, result := range signature.Results {
		results = append(results, result.String())
	}
	return params, results, nil
}

func (c *Component) loweredCoreFunctionType(canon Canon) (*corewasm.CompType, error) {
	if canon.Kind != CanonKindLower {
		return nil, fmt.Errorf("canonical definition is not a lowering")
	}
	typeIndex, known := c.localFuncType(canon.FuncIdx)
	if !known {
		return nil, fmt.Errorf("cannot resolve lowered function type at index %d", canon.FuncIdx)
	}
	desc, err := c.ResolveType(typeIndex)
	if err != nil {
		return nil, err
	}
	function, ok := desc.(FuncDesc)
	if !ok {
		return nil, fmt.Errorf("lowered function type %d is not a function", typeIndex)
	}
	params, results, err := canonicalCoreSignature(c, function, canon)
	if err != nil {
		return nil, err
	}
	return &corewasm.CompType{Kind: corewasm.CompFunc, Params: params, Results: results}, nil
}

func coreInstanceFunctionSignature(c *Component, index uint32, name string, depth int) (*corewasm.CompType, bool, error) {
	instance, local := coreInstanceDefinition(c, index, depth)
	if !local {
		return nil, false, nil
	}
	if instance.Kind == 0x01 {
		for _, exported := range instance.Exports {
			if exported.Name == name && exported.Sort == 0x00 {
				return coreFunctionSignature(c, exported.CoreSortIdx, depth+1)
			}
		}
		return nil, false, nil
	}
	if uint64(instance.ModuleIdx) >= uint64(len(c.CoreModuleSpace)) {
		return nil, false, nil
	}
	moduleEntry := c.CoreModuleSpace[instance.ModuleIdx]
	if moduleEntry.Kind != CoreModuleFromDefinition {
		return nil, false, nil
	}
	module, err := decodedCoreModule(c, moduleEntry.Index)
	if err != nil {
		return nil, false, fmt.Errorf("decode core module %d: %w", instance.ModuleIdx, err)
	}
	for _, exported := range module.Exports {
		if exported.Name != name || exported.Index.Kind != corewasm.ExternFunc {
			continue
		}
		signature, ok := module.FuncSignature(exported.Index.Index)
		return signature, ok, nil
	}
	return nil, false, nil
}

func sameCoreSignature(actual *corewasm.CompType, params, results []corewasm.ValType) bool {
	if actual == nil || actual.Kind != corewasm.CompFunc || len(actual.Params) != len(params) || len(actual.Results) != len(results) {
		return false
	}
	for i := range params {
		if actual.Params[i] != params[i] {
			return false
		}
	}
	for i := range results {
		if actual.Results[i] != results[i] {
			return false
		}
	}
	return true
}
