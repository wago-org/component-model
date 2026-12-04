package component_test

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"testing"

	component "github.com/wago-org/component-model"
)

//go:embed testdata/local-lower.wasm
var localLower []byte

//go:embed testdata/local-lower-async.wasm
var localLowerAsync []byte

func TestLoweringLocalLiftTrapsOnCall(t *testing.T) {
	for _, fixture := range []struct {
		name string
		wasm []byte
	}{{"sync", localLower}, {"async export alias", localLowerAsync}} {
		t.Run(fixture.name, func(t *testing.T) {
			ctx := context.Background()
			rt, err := component.NewRuntime(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rt.Close()
			err = rt.WithInstance(ctx, fixture.wasm, func(in *component.Instance) error {
				got, err := in.Invoke(ctx, "ping")
				if err != nil || len(got) != 1 || got[0] != uint32(7) {
					return fmt.Errorf("ping = %v, %v; want [7]", got, err)
				}
				_, err = in.Invoke(ctx, "run")
				if err == nil || !strings.Contains(err.Error(), "cannot enter component instance") {
					return fmt.Errorf("run error = %v; want re-entry trap", err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
