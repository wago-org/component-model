package instance

import (
	"context"
	"fmt"
	"math"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
)

type boundHostExport struct {
	imported     *hostImport
	async        bool
	resolve      abi.Resolver
	params       []hostParamPlan
	resultCount  int
	result       binary.TypeDesc
	resultNested bool
}

func bindHostReexport(comp *binary.Component, cfg *config, index uint32, members []string, iface binary.Import, name string) (*boundExport, error) {
	hi := cfg.hostInterfaceFunc(iface, name)
	if hi == nil {
		return nil, nil
	}
	if target := hi.asyncTarget; target != nil && target.sub != nil && target.be != nil {
		be := *target.be
		if be.home == nil {
			be.home = target.sub
		}
		return &be, nil
	}
	if hi.fn == nil && hi.instanceFn == nil && hi.asyncFn == nil {
		return nil, nil
	}

	var fd binary.FuncDesc
	var resolve abi.Resolver
	switch {
	case hi.declared:
		var err error
		tag := func(resource binary.DeclaredResource) (uint32, bool) {
			if resource.Name == "" {
				return resourceTag(comp, cfg, resource.TypeIndex), true
			}
			owner := resource.Interface
			if owner.Name == "" {
				owner = iface
			}
			return cfg.hostResourceTag(owner, resource.Name)
		}
		if iface.ExternType == 0x01 {
			fd, err = comp.DeclaredFunctionType(index, tag)
		} else {
			fd, err = comp.DeclaredInstanceFunctionType(index, members, name, tag)
		}
		if err != nil {
			return nil, fmt.Errorf("component/instance: re-export %q %q: %w", iface.Name, name, err)
		}
	case hi.customFD != nil:
		fd, resolve = *hi.customFD, hi.customResolve
	default:
		fd, resolve = synthFuncDesc(hi.params, hi.results)
	}
	if hi.typed != nil {
		bound := *hi
		if err := bound.bindTypedSignature(fd, resolve, fd.Async); err != nil {
			return nil, fmt.Errorf("component/instance: re-export %q %q: %w", iface.Name, name, err)
		}
		hi = &bound
	}
	params, err := buildHostParamPlans(fd, resolve)
	if err != nil {
		return nil, fmt.Errorf("component/instance: re-export %q %q: %w", iface.Name, name, err)
	}
	count, result, _, nested, err := buildHostResultPlan(fd, resolve)
	if err != nil {
		return nil, fmt.Errorf("component/instance: re-export %q %q: %w", iface.Name, name, err)
	}
	async := fd.Async && hi.asyncFn != nil
	if !async && hi.fn == nil && hi.instanceFn == nil {
		return nil, fmt.Errorf("component/instance: re-export %q %q: a synchronous export needs a synchronous host function", iface.Name, name)
	}
	host := &boundHostExport{imported: hi, async: async, resolve: resolve, params: params, resultCount: count, result: result, resultNested: nested}
	paramTypes := make([]binary.TypeDesc, len(params))
	for i, param := range params {
		paramTypes[i] = param.pt
	}
	return &boundExport{fd: fd, resolve: resolve, host: host, paramTypes: paramTypes, hasResult: count == 1, resultType: result}, nil
}

func reexportedFunctionImport(comp *binary.Component, index uint32) (binary.Import, bool) {
	index = comp.LocalFunctionOrigin(index)
	if uint64(index) < uint64(len(comp.ComponentFuncSpace)) {
		entry := comp.ComponentFuncSpace[index]
		if entry.Kind == binary.ComponentFuncFromImport && uint64(entry.Import) < uint64(len(comp.Imports)) {
			return comp.Imports[entry.Import], true
		}
	}
	return binary.Import{}, false
}

func bindHostInstanceReexport(comp *binary.Component, cfg *config, index uint32, members []string, iface binary.Import, qualified string, exports map[string]*boundExport, remaining *uint64, depth int) error {
	if depth > 64 {
		return fmt.Errorf("component/instance: export %q is nested too deeply", qualified)
	}
	desc, ok := comp.DeclaredInstanceType(index, members)
	if !ok {
		return fmt.Errorf("component/instance: export %q has no imported instance type", qualified)
	}
	for name := range desc.Exports {
		bound, err := bindHostReexport(comp, cfg, index, members, iface, name)
		if err != nil {
			return err
		}
		if bound == nil {
			continue
		}
		path, err := boundInstanceExportPath(qualified, name, remaining)
		if err != nil {
			return err
		}
		exports[path] = bound
	}
	for name := range desc.InstanceExports {
		path, err := boundInstanceExportPath(qualified, name, remaining)
		if err != nil {
			return err
		}
		if err := bindHostInstanceReexport(comp, cfg, index, append(members, name), iface.NestedInstance(name), path, exports, remaining, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func (h *boundHostExport) invoke(ctx context.Context, in *Instance, name string, args []abi.Value) (results []abi.Value, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	in.sched.callMu.Lock()
	closing := in.sched.closing
	in.sched.callMu.Unlock()
	if closing || !in.mayLeave {
		return nil, fmt.Errorf("component/instance: export %q: cannot enter component instance", name)
	}
	prepared, lent, err := h.prepareArgs(in, name, args)
	defer releaseHostExportLends(in, lent)
	if err != nil {
		return nil, err
	}
	in.inHostCall++
	defer func() { in.inHostCall-- }()
	defer recoverHostExport(name, &err)
	if h.imported.instanceFn != nil {
		results, err = h.imported.instanceFn(newHostCall(ctx, in), prepared)
	} else {
		results, err = h.imported.fn(ctx, prepared)
	}
	if err != nil {
		return nil, fmt.Errorf("component/instance: export %q: %w", name, err)
	}
	return h.finishResult(in, name, results)
}

func (h *boundHostExport) prepareArgs(in *Instance, name string, args []abi.Value) ([]abi.Value, []lentHandle, error) {
	var scratch hostReexportMemory
	for i, value := range args {
		if err := scratch.check(value, h.params[i].pt, h.resolve); err != nil {
			return nil, nil, fmt.Errorf("component/instance: export %q param %d: %w", name, i, err)
		}
	}
	var lent []lentHandle
	prepared := args
	copied := false
	for i, plan := range h.params {
		if h.imported.byteListArguments && plan.byteList {
			if items, ok := args[i].([]abi.Value); ok {
				if !copied {
					prepared = append([]abi.Value(nil), args...)
					copied = true
				}
				data := make([]byte, len(items))
				for j, item := range items {
					data[j] = byte(item.(uint32)) // The canonical ABI check above validated each value.
				}
				prepared[i] = data
			}
		}
		if !plan.hasHandles {
			continue
		}
		if !copied {
			prepared = append([]abi.Value(nil), args...)
			copied = true
		}
		value, err := plan.liftHandles(in, in.resources, h.resolve, args[i], func(tag, handle uint32) {
			if in.resources.Lend(tag, handle) == nil {
				lent = append(lent, lentHandle{tag: tag, handle: handle})
			}
		})
		if err != nil {
			return nil, lent, fmt.Errorf("component/instance: export %q param %d: %w", name, i, err)
		}
		prepared[i] = value
	}
	return prepared, lent, nil
}

func releaseHostExportLends(in *Instance, lent []lentHandle) {
	for _, l := range lent {
		_ = in.resources.Unlend(l.tag, l.handle)
	}
}

func recoverHostExport(name string, err *error) {
	if p := recover(); p != nil {
		if cause, ok := p.(error); ok {
			*err = fmt.Errorf("component/instance: export %q: %w", name, cause)
		} else {
			*err = fmt.Errorf("component/instance: export %q: host panic: %v", name, p)
		}
	}
}

func (h *boundHostExport) finishResult(in *Instance, name string, results []abi.Value) ([]abi.Value, error) {
	if len(results) != h.resultCount {
		return nil, fmt.Errorf("component/instance: export %q returned %d results, want %d", name, len(results), h.resultCount)
	}
	if h.resultCount == 0 {
		return nil, nil
	}
	if h.resultCount != 1 {
		return nil, fmt.Errorf("component/instance: export %q declares multiple results", name)
	}
	result, err := lowerHostValue(in.resources, h.result, results[0], h.resolve, h.resultNested)
	if err == nil {
		var scratch hostReexportMemory
		err = scratch.check(result, h.result, h.resolve)
	}
	if err != nil {
		return nil, fmt.Errorf("component/instance: export %q result: %w", name, err)
	}
	return []abi.Value{result}, nil
}

func (h *boundHostExport) startAsync(p *PendingCall, args []abi.Value) (err error) {
	in := p.in
	prepared, lent, err := h.prepareArgs(in, p.name, args)
	p.hostLends = lent
	if err != nil {
		return err
	}
	st := newSubtask()
	st.state = subtaskStarted
	st.resolveFn = func(results []abi.Value) error {
		result, err := h.finishResult(in, p.name, results)
		if err != nil {
			return err
		}
		p.releaseHostLends()
		return p.t.returnValues(result)
	}
	call := &AsyncCall{in: in, st: st}
	ctx := p.registerAsyncCall(call)
	in.inHostCall++
	defer func() { in.inHostCall-- }()
	defer recoverHostExport(p.name, &err)
	if err := h.imported.asyncFn(ctx, prepared, call); err != nil {
		return fmt.Errorf("component/instance: export %q: %w", p.name, err)
	}
	return nil
}

// The Canonical ABI checks argument and result shapes even when no core
// module is involved. Temporary memory is local to the call and reused.
type hostReexportMemory []byte

func (m *hostReexportMemory) Bytes() ([]byte, bool) { return *m, true }

func (m *hostReexportMemory) check(value abi.Value, typ binary.TypeDesc, resolve abi.Resolver) error {
	*m = (*m)[:0]
	var flat [abi.MaxFlatParams]abi.CoreValue
	_, err := abi.LowerFlatInto(flat[:0], value, typ, resolve, abi.Realloc{Call: m.allocate, Memory: m}, *m)
	return err
}

func (m *hostReexportMemory) allocate(_ context.Context, _, _, align, size uint32) (uint32, error) {
	mask := uint64(align) - 1
	start := (uint64(len(*m)) + mask) &^ mask
	end := start + uint64(size)
	if end > math.MaxUint32 || end > uint64(math.MaxInt) {
		return 0, fmt.Errorf("component/instance: host value exceeds canonical memory")
	}
	*m = append(*m, make([]byte, int(end)-len(*m))...)
	return uint32(start), nil
}
