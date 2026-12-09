package component_test

import (
	"context"
	"testing"

	component "github.com/wago-org/component-model"
	"github.com/wago-org/wago"
)

func newComponentRuntime(t testing.TB, ctx context.Context, opts ...component.RuntimeOption) (*component.Runtime, error) {
	t.Helper()
	wagoRT := wago.NewRuntime()
	t.Cleanup(func() { _ = wagoRT.Close() })
	return component.NewRuntime(ctx, wagoRT, opts...)
}
