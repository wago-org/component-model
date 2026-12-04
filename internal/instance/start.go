package instance

import (
	"context"
	"fmt"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
)

func needsOrderedInstantiation(comp *binary.Component, cfg *config) bool {
	if comp.HasStart() || len(comp.ValueAliases) != 0 || cfg.orderedInstantiation {
		return true
	}
	for _, imported := range cfg.componentImports {
		if imported.definition != nil && imported.definition.HasStart() {
			return true
		}
	}
	return false
}

func validateComponentStart(comp *binary.Component) error {
	if start := comp.Start; start != nil {
		for _, index := range start.Args {
			if err := rejectValueHandle(comp, comp.ValueSpace[index]); err != nil {
				return fmt.Errorf("component/instance: start function %d: %w", start.FuncIdx, err)
			}
		}
		for i := range start.ResultCount {
			if err := rejectValueHandle(comp, comp.ValueSpace[start.ValueIndex+i]); err != nil {
				return fmt.Errorf("component/instance: start function %d: %w", start.FuncIdx, err)
			}
		}
	}
	return nil
}

func runComponentStart(ctx context.Context, comp *binary.Component, cfg *config, graph *graphCore, children map[int]*Instance) error {
	start := comp.Start
	if start == nil {
		return nil
	}
	// A child may have reset this shared scheduler flag after it finished.
	sched := graph.instance.sched
	previous := sched.instantiating
	sched.instantiating = true
	defer func() { sched.instantiating = previous }()

	name := fmt.Sprintf("start function %d", start.FuncIdx)
	be, err := bindFuncExportGraph(comp, cfg, start.FuncIdx, graph.componentFunc, graph.coreFuncTarget, graph.liftMemory, graph.resolve, name, cfg.compileCache, children)
	if err != nil {
		return fmt.Errorf("component/instance: bind %s: %w", name, err)
	}
	count := len(be.fd.Results.Named)
	if be.fd.Results.Unnamed != nil {
		count = 1
	}
	if len(be.fd.Params) != len(start.Args) || uint32(count) != start.ResultCount {
		return fmt.Errorf("component/instance: %s has an incompatible bound signature", name)
	}
	resolveBound := func(index uint32) (binary.TypeDesc, error) {
		if be.resolve != nil {
			if typ := be.resolve(index); typ != nil {
				return typ, nil
			}
		}
		return nil, fmt.Errorf("bound type %d is unavailable", index)
	}
	for i, index := range start.Args {
		if !comp.BoundValueTypeMatches(comp.ValueSpace[index], be.fd.Params[i].Type, resolveBound) {
			return fmt.Errorf("component/instance: %s argument %d has an incompatible bound type", name, i)
		}
	}
	if result := be.fd.Results.Unnamed; result != nil {
		if !comp.BoundValueTypeMatches(comp.ValueSpace[start.ValueIndex], *result, resolveBound) {
			return fmt.Errorf("component/instance: %s has an incompatible bound result type", name)
		}
	} else {
		for i, result := range be.fd.Results.Named {
			if !comp.BoundValueTypeMatches(comp.ValueSpace[start.ValueIndex+uint32(i)], result.Type, resolveBound) {
				return fmt.Errorf("component/instance: %s result %d has an incompatible bound type", name, i)
			}
		}
	}

	var args []abi.Value
	if len(start.Args) != 0 {
		args = make([]abi.Value, len(start.Args))
		for i, index := range start.Args {
			value, err := graph.takeValue(index, children)
			if err != nil {
				return fmt.Errorf("component/instance: %s argument %d: %w", name, i, err)
			}
			args[i] = value
		}
	}
	results, err := graph.instance.invokeBound(ctx, be, name, args)
	if err != nil {
		return fmt.Errorf("component/instance: %s: %w", name, err)
	}
	if uint32(len(results)) != start.ResultCount {
		return fmt.Errorf("component/instance: %s returned %d values, expected %d", name, len(results), start.ResultCount)
	}
	for i, result := range results {
		index := start.ValueIndex + uint32(i)
		value, err := copyComponentValue(comp, comp.ValueSpace[index], result)
		if err != nil {
			return fmt.Errorf("component/instance: %s result %d: %w", name, i, err)
		}
		graph.values[index] = value
	}
	return nil
}
