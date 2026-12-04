package engine

import (
	"context"
	"errors"
	"testing"

	core "github.com/wago-org/wago"
)

func TestCompiledModuleClosesRuntimeModule(t *testing.T) {
	rt := core.NewRuntime()
	defer rt.Close()
	ctx := context.Background()
	native, err := rt.Compile([]byte{0, 'a', 's', 'm', 1, 0, 0, 0})
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &compiledModule{mod: native}
	if err := wrapped.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Instantiate(ctx, native); err == nil || err.Error() != "wago: Instantiate: module is closed" {
		t.Fatalf("instantiate after closing the component wrapper = %v, want closed runtime module", err)
	}
	if err := wrapped.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestI32ConsumerPreservesReturnedAndPanickedErrors(t *testing.T) {
	fault := errors.New("destructor failed")
	for _, tc := range []struct {
		name string
		fn   GoI32ConsumerFunc
		want error
	}{
		{"success", func(context.Context, uint32) error { return nil }, nil},
		{"returned", func(context.Context, uint32) error { return fault }, fault},
		{"panicked", func(context.Context, uint32) error { panic(fault) }, fault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.fn.capturePanic(context.Background(), 19)
			if (tc.want == nil && got != nil) || (tc.want != nil && got != tc.want) {
				t.Fatalf("captured fault = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMemoryReadsCurrentWagoMemory(t *testing.T) {
	mem, err := core.NewMemory(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := mem.Close(); err != nil {
			t.Errorf("close memory: %v", err)
		}
	}()

	copy(mem.UnsafeBytes()[7:], []byte("wago"))
	wrapped := &memory{mem: mem}
	view, ok := wrapped.Bytes()
	if !ok || len(view) != 1<<16 {
		t.Fatalf("Bytes() returned %d bytes, %v", len(view), ok)
	}
	if got := string(view[7:11]); got != "wago" {
		t.Fatalf("memory bytes = %q, want %q", got, "wago")
	}
	view[7] = 'W'
	if got := string(mem.UnsafeBytes()[7:11]); got != "Wago" {
		t.Fatalf("Wago memory bytes = %q, want %q", got, "Wago")
	}
}
