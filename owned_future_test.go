package component_test

import (
	"context"
	_ "embed"
	"reflect"
	"testing"
	"time"

	component "github.com/wago-org/component-model"
)

//go:embed testdata/owned_future.wasm
var ownedFutureWasm []byte

func TestFutureTransfersNestedOwnedResource(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	const tag = 0x10001
	tbl := component.NewTypeTable()
	value := tbl.Result(tbl.Option(tbl.Own(tag)), component.TypeRef{})
	future := tbl.Future(value)
	resolve := tbl.Resolver()
	var dropped []uint32
	options := []component.Option{
		component.WithResourceTag("host", "handle", tag),
		component.WithHostResourceDtor(tag, func(_ context.Context, rep uint32) error {
			dropped = append(dropped, rep)
			return nil
		}),
		component.WithInstanceImport("host", "open", func(call component.HostCall, _ []component.Value) ([]component.Value, error) {
			writer, out, err := call.Instance.NewFutureWithResolver(resolve(*value.TypeIndex), resolve)
			if err != nil {
				return nil, err
			}
			writer.Set(component.ResultValue{Payload: uint32(77)}, func(component.CopyResult) { writer.Close() })
			return []component.Value{out}, nil
		}, tbl.Func(nil, future), resolve),
	}
	err = rt.WithInstance(ctx, ownedFutureWasm, func(in *component.Instance) error {
		result, err := in.Invoke(ctx, "run")
		if err == nil {
			if !reflect.DeepEqual(result, []component.Value{uint32(42)}) {
				t.Errorf("run returned %v, want [42]", result)
			}
			if !reflect.DeepEqual(dropped, []uint32{77}) {
				t.Errorf("resource destructor received %v, want [77]", dropped)
			}
		}
		return err
	}, options...)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(dropped, []uint32{77}) {
		t.Errorf("closing the instance produced resource destructions %v, want [77]", dropped)
	}
}
