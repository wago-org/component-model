package engine

import (
	"context"
	"reflect"
	"sync"
	"testing"
)

func TestHostSlotReuseKeepsSeparateActiveBuffers(t *testing.T) {
	ctx := context.Background()
	var binding hostFunction
	binding.fn = GoModuleFunc(func(ctx context.Context, mod Module, stack []uint64) {
		value := stack[0]
		if value == 1 {
			params, results := []uint64{9, 5}, []uint64{0}
			binding.callCoreWithCopiedParams(ctx, mod, params, results)
			if results[0] != 14 || params[0] != 9 {
				t.Errorf("nested call arguments %v or result %v changed unexpectedly", params, results)
			}
		}
		if stack[0] != value {
			t.Errorf("caller slot = %d after re-entry, want %d", stack[0], value)
		}
		for i := 1; i < len(stack); i++ {
			stack[0] += stack[i]
		}
	})
	for _, params := range [][]uint64{{1, 6}, {80, 7}, {2, 3, 4, 5, 6, 7, 8, 9, 10}} {
		before := append([]uint64(nil), params...)
		results := []uint64{0}
		binding.callCoreWithCopiedParams(ctx, nil, params, results)
		var want uint64
		for _, slot := range params {
			want += slot
		}
		if results[0] != want || !reflect.DeepEqual(params, before) {
			t.Fatalf("arguments = %v, want %v; result = %d, want %d", params, before, results[0], want)
		}
	}

	var active sync.WaitGroup
	active.Add(2)
	release := make(chan struct{})
	binding.fn = GoModuleFunc(func(_ context.Context, _ Module, stack []uint64) {
		active.Done()
		<-release
		stack[0] += stack[1]
	})
	got := make(chan uint64, 2)
	for _, value := range []uint64{10, 50} {
		go func() {
			results := []uint64{0}
			binding.callCoreWithCopiedParams(ctx, nil, []uint64{value, 1}, results)
			got <- results[0]
		}()
	}
	active.Wait()
	close(release)
	if a, b := <-got, <-got; (a != 11 || b != 51) && (a != 51 || b != 11) {
		t.Fatalf("concurrent results were %d and %d, want 11 and 51", a, b)
	}
}
