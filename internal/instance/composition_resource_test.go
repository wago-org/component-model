package instance

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
)

func TestNestedOwnedResultRollsBackIfDestinationIsFull(t *testing.T) {
	source, dest := newHandleTable(), newHandleTable()
	const sourceTag, destTag = uint32(1), uint32(9)
	first := source.NewOwn(sourceTag, 10)
	second := source.NewOwn(sourceTag, 20)
	own := binary.TypeDesc(binary.OwnDesc{ResourceType: sourceTag})
	ref := binary.TypeRef{Definition: &own}
	target := &guestAsyncTarget{
		sub: &Instance{resources: source},
		be: &boundExport{resultType: binary.RecordDesc{Fields: []binary.RecordField{
			{Name: "left", Type: ref}, {Name: "right", Type: ref},
		}}},
		provToImp: func(tag uint32) (uint32, bool) { return destTag, tag == sourceTag },
	}
	value := []abi.Value{first, second}
	if err := dest.SetLimit(1); err != nil {
		t.Fatal(err)
	}
	if _, err := moveNestedOwnedResult(target, dest, value); !errors.Is(err, errHandleTableFull) {
		t.Fatalf("transfer error = %v, want handle table full", err)
	}
	for i, handle := range []uint32{first, second} {
		if rep, err := source.Rep(sourceTag, handle); err != nil || rep != uint32((i+1)*10) {
			t.Fatalf("source handle %d after rollback = %d, %v", handle, rep, err)
		}
	}
	if err := dest.SetLimit(2); err != nil {
		t.Fatal(err)
	}
	result, err := moveNestedOwnedResult(target, dest, value)
	if err != nil || !reflect.DeepEqual(result, []abi.Value{uint32(1), uint32(2)}) {
		t.Fatalf("retried transfer = %v, %v", result, err)
	}
	if _, err := source.Rep(sourceTag, first); err == nil {
		t.Fatal("the source retained the transferred resource")
	}
}

func TestNestedBorrowArgumentUsesCallScope(t *testing.T) {
	const tag = uint32(3)
	resources := newHandleTable()
	provider := &Instance{resources: resources}
	scope := &task{inst: provider}
	borrow := binary.TypeDesc(binary.BorrowDesc{ResourceType: tag})
	record := binary.RecordDesc{Fields: []binary.RecordField{
		{Name: "handle", Type: binary.TypeRef{Definition: &borrow}},
	}}
	result, err := mapArgsToProvider(provider, []binary.TypeDesc{record}, nil, []abi.Value{[]abi.Value{uint32(77)}}, scope)
	if err != nil {
		t.Fatal(err)
	}
	handle := result[0].([]abi.Value)[0].(uint32)
	if rep, err := resources.Rep(tag, handle); err != nil || rep != 77 || scope.numBorrows != 1 {
		t.Fatalf("nested borrow = %d, %v; scope holds %d borrows", rep, err, scope.numBorrows)
	}
	if err := resources.Drop(tag, handle); err != nil || scope.numBorrows != 0 {
		t.Fatalf("drop = %v; scope holds %d borrows", err, scope.numBorrows)
	}
}

func TestNestedBorrowArgumentsRollBackIfProviderIsFull(t *testing.T) {
	const tag = uint32(3)
	resources := newHandleTable()
	provider := &Instance{resources: resources}
	scope, otherScope := &task{inst: provider}, &task{inst: provider}
	otherHandle, err := resources.NewBorrowScoped(tag, 31, otherScope)
	if err != nil {
		t.Fatal(err)
	}
	if err := resources.SetLimit(2); err != nil {
		t.Fatal(err)
	}
	borrow := binary.TypeDesc(binary.BorrowDesc{ResourceType: tag})
	ref := binary.TypeRef{Definition: &borrow}
	params := []binary.TypeDesc{binary.RecordDesc{Fields: []binary.RecordField{
		{Name: "left", Type: ref}, {Name: "right", Type: ref},
	}}}
	args := []abi.Value{[]abi.Value{uint32(47), uint32(58)}}
	if _, err := mapArgsToProvider(provider, params, nil, args, scope); !errors.Is(err, errHandleTableFull) {
		t.Fatalf("mapping error = %v, want handle table full", err)
	}
	if scope.numBorrows != 0 {
		t.Fatalf("scope still has %d borrows", scope.numBorrows)
	}
	if rep, err := resources.Rep(tag, otherHandle); err != nil || rep != 31 || otherScope.numBorrows != 1 {
		t.Fatalf("unrelated borrow = (%d, %v), scope holds %d borrows", rep, err, otherScope.numBorrows)
	}
	if err := resources.SetLimit(3); err != nil {
		t.Fatal(err)
	}
	out, err := mapArgsToProvider(provider, params, nil, args, scope)
	if err != nil {
		t.Fatal(err)
	}
	for i, handle := range out[0].([]abi.Value) {
		want := args[0].([]abi.Value)[i].(uint32)
		if rep, err := resources.Rep(tag, handle.(uint32)); err != nil || rep != want {
			t.Fatalf("retry borrow %d = (%d, %v), want %d", i, rep, err, want)
		}
	}
}

func TestSiblingBorrowArgumentsRollBackIfProviderIsFull(t *testing.T) {
	const tag = uint32(3)
	borrow := binary.TypeDesc(binary.BorrowDesc{ResourceType: tag})
	ref := binary.TypeRef{Definition: &borrow}
	params := []binary.TypeDesc{binary.RecordDesc{Fields: []binary.RecordField{
		{Name: "left", Type: ref}, {Name: "right", Type: ref},
	}}}
	fd, resolve := synthFuncDesc(params, nil)
	export := &boundExport{fd: fd, resolve: resolve, paramTypes: params}
	translate := func(tag uint32) (uint32, bool) { return tag, true }
	for _, deferred := range []bool{false, true} {
		name := "resolved"
		if deferred {
			name = "deferred"
		}
		t.Run(name, func(t *testing.T) {
			table := newHandleTable()
			provider := &Instance{resources: table}
			if err := table.SetLimit(1); err != nil {
				t.Fatal(err)
			}
			var hi *hostImport
			if deferred {
				target := &guestAsyncTarget{sub: provider, be: export, exportName: "run", provToImp: translate}
				hi = delegatingHostImportDeferred(target, fd, resolve)
			} else {
				hi = delegatingHostImport(provider, "run", export, translate)
			}
			args := []abi.Value{[]abi.Value{uint32(47), uint32(58)}}
			if _, err := hi.fn(context.Background(), args); !errors.Is(err, errHandleTableFull) {
				t.Fatalf("mapping error = %v, want handle table full", err)
			}
			if _, err := table.TryNewOwn(tag, 91); err != nil {
				t.Fatalf("provider slot remained reserved after failed call: %v", err)
			}
		})
	}
}

func TestOwnedArgsRollBackIfProviderIsFull(t *testing.T) {
	source, dest := newHandleTable(), newHandleTable()
	const sourceTag, destTag = uint32(9), uint32(3)
	first := source.NewOwn(sourceTag, 11)
	second := source.NewOwn(sourceTag, 22)
	third := source.NewOwn(sourceTag, 33)
	record := func(tag uint32) binary.TypeDesc {
		own := binary.TypeDesc(binary.OwnDesc{ResourceType: tag})
		ref := binary.TypeRef{Definition: &own}
		return binary.RecordDesc{Fields: []binary.RecordField{
			{Name: "first", Type: ref}, {Name: "second", Type: ref},
		}}
	}
	plans := []hostParamPlan{
		{pt: binary.OwnDesc{ResourceType: sourceTag}, hasHandles: true},
		{pt: record(sourceTag), hasHandles: true},
	}
	deferOwnedArgs(plans, nil)
	scalar, err := plans[0].liftHandles(nil, source, nil, first, nil)
	if err != nil {
		t.Fatal(err)
	}
	received, err := plans[1].liftHandles(nil, source, nil, []abi.Value{second, third}, nil)
	if err != nil {
		t.Fatal(err)
	}
	provider := &Instance{resources: dest}
	params := []binary.TypeDesc{binary.OwnDesc{ResourceType: destTag}, record(destTag)}
	if err := dest.SetLimit(2); err != nil {
		t.Fatal(err)
	}
	if _, err := mapArgsToProvider(provider, params, nil, []abi.Value{scalar, received}, nil); !errors.Is(err, errHandleTableFull) {
		t.Fatalf("transfer error = %v, want handle table full", err)
	}
	for i, h := range []uint32{first, second, third} {
		if rep, err := source.Rep(sourceTag, h); err != nil || rep != uint32(11*(i+1)) {
			t.Fatalf("source handle %d after rollback = %d, %v", h, rep, err)
		}
	}
	if err := dest.SetLimit(3); err != nil {
		t.Fatal(err)
	}
	args, err := mapArgsToProvider(provider, params, nil, []abi.Value{scalar, received}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(args, []abi.Value{uint32(1), []abi.Value{uint32(2), uint32(3)}}) {
		t.Fatalf("retried transfer = %v", args)
	}
}

func TestOwnedTransferRestoresReusedAndNewSlots(t *testing.T) {
	source, dest := newHandleTable(), newHandleTable()
	const tag = uint32(1)
	first := source.NewOwn(tag, 11)
	second := source.NewOwn(tag, 12)
	third := source.NewOwn(tag, 13)
	freed := dest.NewOwn(tag, 21)
	live := dest.NewOwn(tag, 22)
	if err := dest.Drop(tag, freed); err != nil {
		t.Fatal(err)
	}
	if err := dest.SetLimit(3); err != nil {
		t.Fatal(err)
	}
	_, err := transferOwned(source, dest, func(move func(uint32, uint32, uint32) (uint32, error)) (abi.Value, error) {
		for _, handle := range []uint32{first, second, third} {
			if _, err := move(tag, handle, tag); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	if !errors.Is(err, errHandleTableFull) {
		t.Fatalf("transfer = %v, want handle table full", err)
	}
	if rep, err := dest.Rep(tag, live); err != nil || rep != 22 {
		t.Fatalf("retained handle = %d, %v", rep, err)
	}
	if _, exists := dest.getEntry(freed); exists {
		t.Fatal("failed transfer left a resource in the reused slot")
	}
	if _, exists := dest.getEntry(live + 1); exists {
		t.Fatal("failed transfer left a resource in the new slot")
	}
	if h := dest.NewOwn(tag, 31); h != freed {
		t.Fatalf("first slot after rollback = %d, want %d", h, freed)
	}
	if h := dest.NewOwn(tag, 32); h != live+1 {
		t.Fatalf("second slot after rollback = %d, want %d", h, live+1)
	}
}

func TestPlainOwnedArgsRollBackIfProviderIsFull(t *testing.T) {
	source, dest := newHandleTable(), newHandleTable()
	const firstTag, secondTag = uint32(9), uint32(11)
	first := source.NewOwn(firstTag, 41)
	second := source.NewOwn(secondTag, 73)
	plans := []hostParamPlan{
		{pt: binary.OwnDesc{ResourceType: firstTag}, hasHandles: true},
		{pt: binary.OwnDesc{ResourceType: secondTag}, hasHandles: true},
	}
	deferOwnedArgs(plans, nil)
	provider := &Instance{resources: dest}
	params := []binary.TypeDesc{binary.OwnDesc{ResourceType: 1}, binary.OwnDesc{ResourceType: 2}}
	args := []abi.Value{first, second}
	for i := range args {
		var err error
		args[i], err = plans[i].liftHandles(nil, source, nil, args[i], nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := dest.SetLimit(1); err != nil {
		t.Fatal(err)
	}
	if _, err := mapArgsToProvider(provider, params, nil, args, nil); !errors.Is(err, errHandleTableFull) {
		t.Fatalf("transfer error = %v, want handle table full", err)
	}
	if rep, err := source.Rep(firstTag, first); err != nil || rep != 41 {
		t.Fatalf("first source handle after rollback = %d, %v", rep, err)
	}
	if rep, err := source.Rep(secondTag, second); err != nil || rep != 73 {
		t.Fatalf("second source handle after rollback = %d, %v", rep, err)
	}
	if err := dest.SetLimit(2); err != nil {
		t.Fatal(err)
	}
	moved, err := mapArgsToProvider(provider, params, nil, args, nil)
	if err != nil || !reflect.DeepEqual(moved, []abi.Value{uint32(1), uint32(2)}) {
		t.Fatalf("retried transfer = %v, %v", moved, err)
	}
	if rep, err := dest.Rep(1, 1); err != nil || rep != 41 {
		t.Fatalf("first destination handle = %d, %v", rep, err)
	}
	if rep, err := dest.Rep(2, 2); err != nil || rep != 73 {
		t.Fatalf("second destination handle = %d, %v", rep, err)
	}
}

func TestOwnedAndBorrowedArgsRollBackTogether(t *testing.T) {
	source := newHandleTable()
	provider := &Instance{resources: newHandleTable()}
	scope := &task{inst: provider}
	const sourceTag, destTag = uint32(9), uint32(3)
	owner := source.NewOwn(sourceTag, 41)
	lender := source.NewOwn(sourceTag, 73)
	plans := []hostParamPlan{
		{pt: binary.OwnDesc{ResourceType: sourceTag}, hasHandles: true},
		{pt: binary.BorrowDesc{ResourceType: sourceTag}, hasHandles: true},
	}
	deferOwnedArgs(plans, nil)
	owned, err := plans[0].liftHandles(nil, source, nil, owner, nil)
	if err != nil {
		t.Fatal(err)
	}
	borrowed, err := plans[1].liftHandles(nil, source, nil, lender, func(tag, handle uint32) {
		if err := source.Lend(tag, handle); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := source.Unlend(sourceTag, lender); err != nil {
			t.Error(err)
		}
	}()
	params := []binary.TypeDesc{binary.OwnDesc{ResourceType: destTag}, binary.BorrowDesc{ResourceType: destTag}}
	args := []abi.Value{owned, borrowed}
	if err := provider.resources.SetLimit(1); err != nil {
		t.Fatal(err)
	}
	if _, err := mapArgsToProvider(provider, params, nil, args, scope); !errors.Is(err, errHandleTableFull) {
		t.Fatalf("mapping error = %v, want handle table full", err)
	}
	if rep, err := source.Rep(sourceTag, owner); err != nil || rep != 41 {
		t.Fatalf("source owner after rollback = (%d, %v), want (41, nil)", rep, err)
	}
	if scope.numBorrows != 0 {
		t.Fatalf("callee scope still holds %d borrows", scope.numBorrows)
	}
	if err := provider.resources.SetLimit(2); err != nil {
		t.Fatal(err)
	}
	out, err := mapArgsToProvider(provider, params, nil, args, scope)
	if err != nil {
		t.Fatal(err)
	}
	if rep, err := provider.resources.TakeOwn(destTag, out[0].(uint32)); err != nil || rep != 41 {
		t.Fatalf("transferred owner = (%d, %v), want (41, nil)", rep, err)
	}
	if rep, err := provider.resources.Rep(destTag, out[1].(uint32)); err != nil || rep != 73 {
		t.Fatalf("scoped borrow = (%d, %v), want (73, nil)", rep, err)
	}
	if _, err := source.Rep(sourceTag, owner); err == nil {
		t.Fatal("source still owns the transferred resource")
	}
	if err := provider.resources.Drop(destTag, out[1].(uint32)); err != nil || scope.numBorrows != 0 {
		t.Fatalf("drop = %v, scope still holds %d borrows", err, scope.numBorrows)
	}
}
