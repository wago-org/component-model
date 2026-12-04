package component_test

import (
	"context"
	_ "embed"
	"reflect"
	"testing"

	component "github.com/wago-org/component-model"
)

//go:embed testdata/guest-nested-stream-argument.wasm
var guestNestedStreamArgument []byte

func TestGuestAcceptsNestedStreamArgument(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	err = rt.WithInstance(ctx, guestNestedStreamArgument, func(in *component.Instance) error {
		for _, name := range []string{"flat", "spilled"} {
			writer, stream, err := in.NewStream(component.PrimitiveDesc{Prim: "u8"})
			if err != nil {
				return err
			}
			defer writer.Close()
			done := writer.Done()
			args := []component.Value{[]component.Value{stream, uint32(42)}}
			want := uint32(42)
			if name == "spilled" {
				for i := uint32(1); i <= 15; i++ {
					args = append(args, i)
				}
				want += 15
			}
			result, err := in.Invoke(ctx, name, args...)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(result, []component.Value{want}) {
				t.Errorf("%s returned %v, want [%d]", name, result, want)
			}
			select {
			case <-done:
			default:
				t.Errorf("%s did not drop the readable stream end", name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
