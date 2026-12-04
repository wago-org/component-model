package component_test

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"testing"

	component "github.com/wago-org/component-model"
)

//go:embed testdata/guest-nested-async-result.wasm
var guestNestedAsyncResult []byte

func TestGuestReturnsNestedStream(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	for _, name := range []string{"pair", "async-pair"} {
		t.Run(name, func(t *testing.T) {
			err := rt.WithInstance(ctx, guestNestedAsyncResult, func(in *component.Instance) error {
				results, err := in.Invoke(ctx, name)
				if err != nil {
					return err
				}
				if len(results) != 1 {
					return fmt.Errorf("returned %v, want one result", results)
				}
				pair, ok := results[0].([]component.Value)
				if !ok || len(pair) != 2 || pair[1] != uint32(42) {
					return fmt.Errorf("returned %v, want a stream and 42", results)
				}
				handle, ok := pair[0].(uint32)
				if !ok {
					return fmt.Errorf("returned stream as %T, want a handle", pair[0])
				}
				stream, err := in.TakeStream(handle)
				if err != nil {
					return err
				}
				var dropped bool
				stream.ReadBytes(make([]byte, 1), func(result component.CopyResult, size uint32) {
					dropped = result == component.CopyDropped && size == 0
				})
				if !dropped {
					stream.Cancel()
					stream.Close()
					return fmt.Errorf("the returned stream should already have a closed writer")
				}
				stream.Close()
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, test := range []struct{ export, message string }{
		{"invalid", "unknown stream handle"},
		{"duplicate", "appears more than once"},
	} {
		t.Run(test.export, func(t *testing.T) {
			err := rt.WithInstance(ctx, guestNestedAsyncResult, func(in *component.Instance) error {
				_, err := in.Invoke(ctx, test.export)
				return err
			})
			if err == nil || !strings.Contains(err.Error(), test.message) {
				t.Fatalf("got %v, want %q", err, test.message)
			}
		})
	}
}

//go:embed testdata/guest-forwarded-stream-result.wasm
var guestForwardedStreamResult []byte

func TestGuestForwardsNestedStreamResult(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	result, err := rt.Call(ctx, guestForwardedStreamResult, "run")
	if err != nil {
		t.Fatal(err)
	}
	if len(result) != 1 || result[0] != uint32(42) {
		t.Fatalf("returned %v, want [42]", result)
	}
}
