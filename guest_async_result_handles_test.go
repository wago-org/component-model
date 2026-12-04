package component_test

import (
	"context"
	_ "embed"
	"testing"

	component "github.com/wago-org/component-model"
)

//go:embed testdata/guest-async-result-handles.wasm
var guestAsyncResultHandles []byte

func TestTakeGuestStreamAndFuture(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, guestAsyncResultHandles, func(in *component.Instance) error {
		out, err := in.Invoke(ctx, "open-stream")
		if err != nil {
			return err
		}
		handle := out[0].(uint32)
		if _, err := in.TakeFuture(handle); err == nil {
			t.Error("a stream handle was accepted as a future")
		}
		stream, err := in.TakeStream(handle)
		if err != nil {
			return err
		}
		if _, err := in.TakeStream(handle); err == nil {
			t.Error("the same stream was taken twice")
		}
		var streamDone bool
		stream.ReadBytes(make([]byte, 1), func(result component.CopyResult, n uint32) {
			streamDone = true
			if result != component.CopyDropped || n != 0 {
				t.Errorf("closed stream read = %v, %d", result, n)
			}
		})
		if !streamDone {
			t.Error("the closed stream did not complete its read")
			stream.Cancel()
		}
		stream.Close()

		out, err = in.Invoke(ctx, "open-future")
		if err != nil {
			return err
		}
		handle = out[0].(uint32)
		future, err := in.TakeFuture(handle)
		if err != nil {
			return err
		}
		if _, err := in.TakeFuture(handle); err == nil {
			t.Error("the same future was taken twice")
		}
		var received bool
		future.Get(func(result component.CopyResult, value component.Value) {
			received = true
			if result != component.CopyCompleted || value != uint32(42) {
				t.Errorf("future returned %v, %v, want completed with 42", result, value)
			}
		})
		if _, err := in.Invoke(ctx, "resolve-future"); err != nil {
			future.Cancel()
			future.Close()
			return err
		}
		if !received {
			t.Error("the guest did not resolve the future")
			future.Cancel()
		}
		future.Close()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
