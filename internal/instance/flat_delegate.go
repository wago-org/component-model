package instance

import (
	"context"
	"fmt"
	"slices"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
	api "github.com/wago-org/component-model/internal/engine"
)

// bindFlatIntegerDelegate connects matching lift and lower signatures without
// allocating Go values between core calls. Full-width integers and aggregates
// made only from them have no canonical-ABI validity checks or side effects.
func bindFlatIntegerDelegate(caller *Instance, hi *hostImport, params []hostParamPlan, result binary.TypeDesc, resolve abi.Resolver, coreParams, coreResults []api.ValueType) api.GoModuleFunction {
	tgt := hi.asyncTarget
	if caller == nil || hi.lineage || hi.instanceFn != nil || tgt == nil || tgt.sub == nil || tgt.be == nil {
		return nil
	}
	be := tgt.be
	provider := tgt.sub
	if be.home != nil {
		provider = be.home
	}
	if be.asyncCallback || be.stackful || provider.syncTaskNeeded || be.postReturnFn != nil ||
		be.coreFn == nil || be.flattenErr != nil || be.resultErr != nil || be.paramsSpill || be.tooManyResults != 0 ||
		be.hasResult != (result != nil) || len(params) != len(be.paramTypes) {
		return nil
	}
	def := be.coreFn.Definition()
	if !slices.Equal(coreParams, def.ParamTypes()) || !slices.Equal(coreResults, def.ResultTypes()) {
		return nil
	}
	for i, param := range params {
		if !flatIntegerType(param.pt, resolve, 0) || !equalElementTypes(caller, resolve, param.pt, provider, be.resolve, be.paramTypes[i], 0) {
			return nil
		}
	}
	if result != nil && (!flatIntegerType(result, resolve, 0) || !equalElementTypes(caller, resolve, result, provider, be.resolve, be.resultType, 0)) {
		return nil
	}
	stackSize := max(len(coreParams), len(coreResults))
	return api.FlatIntegerDelegateFunc(func(ctx context.Context, _ api.Module, stack []uint64) {
		requireMayLeave(caller, "canon lower")
		ctx = api.SynchronousReentryContext(ctx)
		if !syncCallContains(ctx, provider) {
			provider.syncCallMu.Lock()
			defer provider.syncCallMu.Unlock()
			ctx = context.WithValue(ctx, syncCallContextKey{}, &syncCallContext{instance: provider, parent: syncCallFrom(ctx)})
		}
		if provider.poisoned.Load() {
			panic(fmt.Errorf("component/instance: export %q: cannot enter component instance", tgt.exportName))
		}
		for i, kind := range coreParams {
			if kind == api.ValueTypeI32 {
				stack[i] = api.EncodeU32(api.DecodeU32(stack[i]))
			}
		}
		caller.inHostCall++
		defer func() { caller.inHostCall-- }()
		if err := callCoreWithStack(ctx, be.coreFn, stack[:stackSize]); err != nil {
			provider.poisoned.Store(true)
			panic(fmt.Errorf("component/instance: export %q: call core func %q: %w", tgt.exportName, be.funcName, wrapUnreachableTrap(err)))
		}
		if len(coreResults) == 1 && coreResults[0] == api.ValueTypeI32 {
			stack[0] = api.EncodeU32(api.DecodeU32(stack[0]))
		}
	})
}

func flatIntegerType(typ binary.TypeDesc, resolve abi.Resolver, depth int) bool {
	if depth > maxResourceWalkDepth {
		return false
	}
	check := func(ref *binary.TypeRef) bool {
		typ, err := resolveTypeRef(ref, resolve)
		return err == nil && flatIntegerType(typ, resolve, depth+1)
	}
	switch typ := typ.(type) {
	case binary.PrimitiveDesc:
		return typ.Prim == "u32" || typ.Prim == "s32" || typ.Prim == "u64" || typ.Prim == "s64"
	case binary.TupleDesc:
		for i := range typ.Elements {
			if !check(&typ.Elements[i]) {
				return false
			}
		}
		return true
	case binary.FixedLengthListDesc:
		return check(&typ.Element)
	case binary.RecordDesc:
		for i := range typ.Fields {
			if !check(&typ.Fields[i].Type) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
