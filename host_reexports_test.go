package component_test

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	component "github.com/wago-org/component-model"
)

//go:embed testdata/host-reexports.wasm
var hostReexports []byte

//go:embed testdata/host-reexports-async.wasm
var asyncHostReexports []byte

//go:embed testdata/host-reexports-async-composed.wasm
var composedAsyncHostReexports []byte

//go:embed testdata/host-reexports-async-lower.wasm
var loweredAsyncHostReexports []byte

func TestHostInterfaceReexports(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	const tag, rep = uint32(1201), uint32(77)
	calls := 0
	options := []component.Option{
		component.WithStrictHostImports(),
		component.WithResourceTag("host", "item", tag),
		component.WithDeclaredInstanceImport("host", "make", func(call component.HostCall, _ []component.Value) ([]component.Value, error) {
			if call.Instance == nil {
				return nil, fmt.Errorf("missing callback instance")
			}
			return []component.Value{rep}, nil
		}),
		component.WithDeclaredImport("host", "inspect", func(_ context.Context, args []component.Value) ([]component.Value, error) {
			return args, nil
		}),
		component.WithDeclaredImport("host", "increment", func(_ context.Context, args []component.Value) ([]component.Value, error) {
			calls++
			return []component.Value{args[0].(uint32) + 1}, nil
		}),
		component.WithDeclaredImport("external", "", func(_ context.Context, args []component.Value) ([]component.Value, error) {
			return []component.Value{args[0].(uint32) + 1}, nil
		}),
		component.WithDeclaredImport("host#text", "join", func(_ context.Context, args []component.Value) ([]component.Value, error) {
			return []component.Value{args[0].(string) + args[1].(string)}, nil
		}),
	}
	var instance *component.Instance
	err = rt.WithInstance(ctx, hostReexports, func(in *component.Instance) error {
		instance = in
		if !slices.Contains(in.InstanceExports(), "api") {
			return fmt.Errorf("api missing from %v", in.InstanceExports())
		}
		for _, name := range []string{"direct", "increment", "api#increment"} {
			result, err := in.Invoke(ctx, name, uint32(41))
			if err != nil || !reflect.DeepEqual(result, []component.Value{uint32(42)}) {
				return fmt.Errorf("%s result = %v, error = %v", name, result, err)
			}
		}
		if _, err := in.Invoke(ctx, "api#increment", "wrong type"); err == nil || !strings.Contains(err.Error(), "param 0") || calls != 2 {
			return fmt.Errorf("invalid argument returned %v, with %d callbacks", err, calls)
		}
		text := strings.Repeat("é", 64)
		joined, err := in.CallExport(ctx, "api#text", "join", text, "!")
		if err != nil || !reflect.DeepEqual(joined, []component.Value{text + "!"}) {
			return fmt.Errorf("nested string result = %v, error = %v", joined, err)
		}
		made, err := in.CallExport(ctx, "api", "make")
		if err != nil || len(made) != 1 {
			return fmt.Errorf("make result = %v, error = %v", made, err)
		}
		handle, ok := made[0].(uint32)
		if !ok {
			return fmt.Errorf("resource returned unexpected handle %v", made[0])
		}
		if _, err := in.InvokeExport(ctx, "api", "missing"); err == nil || !strings.Contains(err.Error(), "api#missing") {
			return fmt.Errorf("missing interface member: %v", err)
		}
		inspected, err := in.InvokeExport(ctx, "api", "inspect", handle)
		if err != nil || !reflect.DeepEqual(inspected, []component.Value{rep}) {
			return fmt.Errorf("borrow result = %v, error = %v", inspected, err)
		}
		return in.Resources().Drop(tag, handle)
	}, options...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := instance.Invoke(ctx, "api#increment", uint32(41)); err == nil || calls != 2 {
		t.Fatalf("closed instance returned %v with %d callbacks", err, calls)
	}
}

func TestAsyncHostInterfaceReexports(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	const tag = uint32(1202)
	var external *component.AsyncCall
	option := component.WithDeclaredAsyncImport("host", "read", func(_ context.Context, args []component.Value, call *component.AsyncCall) error {
		switch args[0].(uint32) {
		case 1:
			return call.Resolve(args)
		case 2:
			call.Defer(func() { _ = call.Resolve(args) })
		default:
			external = call
		}
		return nil
	})
	err = rt.WithInstance(ctx, asyncHostReexports, func(in *component.Instance) error {
		for _, rep := range []uint32{1, 2} {
			handle := in.Resources().NewOwn(tag, rep)
			result, err := in.InvokeExport(ctx, "api", "read", handle)
			if err != nil || !reflect.DeepEqual(result, []component.Value{rep}) {
				return fmt.Errorf("invoke rep %d = %v, error = %v", rep, result, err)
			}
			if err := in.Resources().Drop(tag, handle); err != nil {
				return err
			}
		}
		handle := in.Resources().NewOwn(tag, 3)
		pending, err := in.CallAsync(ctx, "api#read", handle)
		if err != nil {
			return err
		}
		if external == nil || !external.CanDefer() {
			return fmt.Errorf("host callback cannot resolve externally")
		}
		if err := in.Resources().Drop(tag, handle); err == nil {
			return fmt.Errorf("pending callback lost its borrow")
		}
		completion := make(chan error, 1)
		call := external
		go func() { completion <- call.Resolve([]component.Value{uint32(3)}) }()
		result, err := pending.Await(ctx)
		if err != nil || !reflect.DeepEqual(result, []component.Value{uint32(3)}) {
			return fmt.Errorf("await = %v, error = %v", result, err)
		}
		if err := <-completion; err != nil {
			return err
		}
		if err := in.Resources().Drop(tag, handle); err != nil {
			return err
		}

		handle = in.Resources().NewOwn(tag, 4)
		pending, err = in.CallAsync(ctx, "api#read", handle)
		if err != nil {
			return err
		}
		if err := pending.Cancel(ctx); err != nil {
			return err
		}
		if err := external.Resolve([]component.Value{uint32(4)}); err == nil {
			return fmt.Errorf("cancelled callback accepted a late result")
		}
		return in.Resources().Drop(tag, handle)
	}, component.WithStrictHostImports(), component.WithResourceTag("host", "item", tag), option)
	if err != nil {
		t.Fatal(err)
	}
}

func TestAsyncHostInterfaceReexportsThroughComposition(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	var calledIn *component.Instance
	option := component.WithDeclaredAsyncImport("host", "double", func(ctx context.Context, args []component.Value, call *component.AsyncCall) error {
		calledIn = call.HostCall(ctx).Instance
		return call.Resolve([]component.Value{2 * args[0].(uint32)})
	})
	err = rt.WithInstance(ctx, composedAsyncHostReexports, func(in *component.Instance) error {
		return in.InvokeWithResult(ctx, "api#double", func(host component.HostCall, results []component.Value, finish func(error)) {
			if calledIn == in || host.Instance != calledIn {
				finish(fmt.Errorf("the re-export lost its owning instance"))
				return
			}
			if !reflect.DeepEqual(results, []component.Value{uint32(42)}) {
				finish(fmt.Errorf("composed async re-export returned %v, want [42]", results))
				return
			}
			finish(nil)
		}, uint32(21))
	}, component.WithStrictHostImports(), option)
	if err != nil {
		t.Fatal(err)
	}
}

func TestHostFuncAsync(t *testing.T) {
	t.Run("explicit", func(t *testing.T) {
		testAsyncHostFunction(t, func(fn func(context.Context, uint32) (uint32, error)) component.Option {
			adapter := component.HostFunc(func(ctx context.Context, args []component.Value) ([]component.Value, error) {
				value, err := fn(ctx, args[0].(uint32))
				if err != nil {
					return nil, err
				}
				return []component.Value{value}, nil
			})
			return component.WithDeclaredAsyncImport("host", "double", adapter.Async())
		})
	})
	t.Run("typed", func(t *testing.T) {
		testAsyncHostFunction(t, func(fn func(context.Context, uint32) (uint32, error)) component.Option {
			return component.WithHostFunction("host", "double", fn)
		})
	})
}

func testAsyncHostFunction(t *testing.T, register func(func(context.Context, uint32) (uint32, error)) component.Option) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	failure := errors.New("host callback failed")
	for _, mode := range []string{"inline", "deferred", "error", "panic", "guest cancelled", "invocation cancelled"} {
		t.Run(mode, func(t *testing.T) {
			started := make(chan struct{})
			returned := make(chan struct{})
			option := register(func(ctx context.Context, value uint32) (uint32, error) {
				close(started)
				defer close(returned)
				switch mode {
				case "error":
					return 0, failure
				case "panic":
					panic(failure)
				case "guest cancelled", "invocation cancelled":
					<-ctx.Done()
					return 0, ctx.Err()
				}
				return 2 * value, nil
			})
			err := rt.WithInstance(ctx, loweredAsyncHostReexports, func(in *component.Instance) error {
				if mode == "inline" {
					value, err := component.OneResult[uint32](in.Invoke(ctx, "run", uint32(21)))
					if value != 42 || err != nil {
						return fmt.Errorf("inline call returned %v, %v, want 42", value, err)
					}
					return nil
				}
				invokeCtx, cancelInvoke := context.WithCancel(ctx)
				defer cancelInvoke()
				export := "run-deferred"
				if mode == "guest cancelled" {
					export = "run-cancel"
				}
				pending, err := in.CallAsync(invokeCtx, export, uint32(21))
				var results []component.Value
				if err == nil {
					if mode == "invocation cancelled" {
						select {
						case <-started:
						case <-ctx.Done():
							return ctx.Err()
						}
						cancelInvoke()
					}
					results, err = pending.Await(ctx)
				}
				switch mode {
				case "error", "panic":
					if !errors.Is(err, failure) {
						return fmt.Errorf("got %v, want host error", err)
					}
				case "invocation cancelled":
					if !errors.Is(err, context.Canceled) {
						return fmt.Errorf("got %v, want invocation cancellation", err)
					}
				case "guest cancelled":
					// Canonical subtask state 4 is cancelled-before-returned.
					if err != nil || !reflect.DeepEqual(results, []component.Value{uint32(4)}) {
						return fmt.Errorf("got %v, %v, want cancelled subtask", results, err)
					}
				default:
					if err != nil || !reflect.DeepEqual(results, []component.Value{uint32(42)}) {
						return fmt.Errorf("got %v, %v, want [42]", results, err)
					}
				}
				return nil
			}, component.WithStrictHostImports(), option)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "guest cancelled" {
				// The guest may cancel before the goroutine enters the callback.
				return
			}
			select {
			case <-returned:
			case <-ctx.Done():
				t.Fatal("host callback did not return")
			}
		})
	}
}

func TestPendingCallSeparatesInvocationAndWaitCancellation(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	var external *component.AsyncCall
	option := component.WithDeclaredAsyncImport("host", "double", func(_ context.Context, _ []component.Value, call *component.AsyncCall) error {
		external = call
		return nil
	})
	err = rt.WithInstance(ctx, loweredAsyncHostReexports, func(in *component.Instance) error {
		invokeCtx, cancelInvoke := context.WithCancel(ctx)
		defer cancelInvoke()
		pending, err := in.CallAsync(invokeCtx, "run-deferred", uint32(22))
		if err != nil {
			return err
		}
		if external == nil || !external.CanDefer() {
			return fmt.Errorf("host import did not park for external completion")
		}
		waitCtx, cancelWait := context.WithCancel(ctx)
		cancelWait()
		if _, err := pending.Await(waitCtx); !errors.Is(err, context.Canceled) {
			return fmt.Errorf("cancelled wait returned %v", err)
		}
		select {
		case <-pending.Done():
			return fmt.Errorf("cancelled wait ended the invocation")
		default:
		}

		timer := time.AfterFunc(20*time.Millisecond, cancelInvoke)
		defer timer.Stop()
		if _, err := pending.Await(ctx); !errors.Is(err, context.Canceled) {
			return fmt.Errorf("waiting on a cancelled invocation returned %v", err)
		}
		select {
		case <-pending.Done():
		default:
			return fmt.Errorf("cancelled invocation is still pending")
		}
		if err := external.Resolve([]component.Value{uint32(44)}); err == nil {
			return fmt.Errorf("cancelled invocation accepted a late completion")
		}
		return nil
	}, component.WithStrictHostImports(), option)
	if err != nil {
		t.Fatal(err)
	}
}

func TestAsyncHostCallKeepsItsOriginalScheduler(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	var current *component.AsyncCall
	option := component.WithDeclaredAsyncImport("host", "double", func(_ context.Context, _ []component.Value, call *component.AsyncCall) error {
		current = call
		return nil
	})
	err = rt.WithInstance(ctx, loweredAsyncHostReexports, func(in *component.Instance) error {
		var previous *component.AsyncCall
		for _, input := range []uint32{21, 22} {
			pending, err := in.CallAsync(ctx, "run-deferred", input)
			if err != nil {
				return err
			}
			if previous != nil {
				if err := previous.HostCall(ctx).Post(func() error { return errors.New("stale scheduler work ran") }); err == nil {
					return errors.New("old host call accepted work during a new invocation")
				}
			}
			if err := current.Resolve([]component.Value{2 * input}); err != nil {
				return err
			}
			if result, err := pending.Await(ctx); err != nil || !reflect.DeepEqual(result, []component.Value{2 * input}) {
				return fmt.Errorf("input %d: got %v, %v", input, result, err)
			}
			previous = current
		}
		return nil
	}, component.WithStrictHostImports(), option)
	if err != nil {
		t.Fatal(err)
	}
}

func TestAsyncHostInterfaceReexportsLoweredBySibling(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	var owners []*component.Instance
	var external *component.AsyncCall
	option := component.WithDeclaredAsyncImport("host", "double", func(ctx context.Context, args []component.Value, call *component.AsyncCall) error {
		owners = append(owners, call.HostCall(ctx).Instance)
		value := args[0].(uint32)
		if value == 22 {
			external = call
			return nil
		}
		return call.Resolve([]component.Value{2 * value})
	})
	err = rt.WithInstance(ctx, loweredAsyncHostReexports, func(in *component.Instance) error {
		for _, name := range []string{"api#double", "run"} {
			values, err := in.Invoke(ctx, name, uint32(21))
			if err != nil || !reflect.DeepEqual(values, []component.Value{uint32(42)}) {
				return fmt.Errorf("%s returned %v, %v, want [42]", name, values, err)
			}
		}
		pending, err := in.CallAsync(ctx, "run-deferred", uint32(22))
		if err != nil {
			return err
		}
		if external == nil || !external.CanDefer() {
			return fmt.Errorf("forwarded callback cannot complete externally")
		}
		completion := make(chan error, 1)
		go func() { completion <- external.Resolve([]component.Value{uint32(44)}) }()
		if values, err := pending.Await(ctx); err != nil || !reflect.DeepEqual(values, []component.Value{uint32(44)}) {
			return fmt.Errorf("deferred lowering returned %v, %v, want [44]", values, err)
		}
		if err := <-completion; err != nil {
			return err
		}
		if len(owners) != 3 || owners[0] == nil || owners[0] == in || owners[0] != owners[1] || owners[0] != owners[2] {
			return fmt.Errorf("the lowering lost the host import's owning instance")
		}
		return nil
	}, component.WithStrictHostImports(), option)
	if err != nil {
		t.Fatal(err)
	}
}

//go:embed testdata/host-reexports-async-resource.wasm
var asyncHostResourceReexports []byte

func TestAsyncHostResourceReexportsDroppedBySibling(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	const tag, rep = uint32(1203), uint32(77)
	type stateKey struct{}
	var dropped []uint32
	err = rt.WithInstance(ctx, asyncHostResourceReexports, func(in *component.Instance) error {
		for i, name := range []string{"run", "run-inline", "run-grouped"} {
			if _, err := in.Invoke(ctx, name); err != nil {
				return err
			}
			if len(dropped) != i+1 || dropped[i] != rep {
				return fmt.Errorf("%s left resource destructors = %v, want %d calls with rep %d", name, dropped, i+1, rep)
			}
		}
		return nil
	}, component.WithStrictHostImports(),
		component.WithResourceTag("host", "item", tag),
		component.WithHostState(stateKey{}, rep),
		component.WithDeclaredAsyncImport("host", "make", func(ctx context.Context, _ []component.Value, call *component.AsyncCall) error {
			if state := call.HostCall(ctx).Instance.HostState(stateKey{}); state != rep {
				return fmt.Errorf("host state = %v, want %d", state, rep)
			}
			return call.Resolve([]component.Value{rep})
		}),
		component.WithHostResourceDtor(tag, func(_ context.Context, value uint32) error {
			dropped = append(dropped, value)
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(dropped, []uint32{rep, rep, rep}) {
		t.Fatalf("resource destructors after close = %v, want [%d %d %d]", dropped, rep, rep, rep)
	}
}

//go:embed testdata/host-resource-type-argument.wasm
var hostResourceTypeArgument []byte

func TestForwardedHostResourceTypeArgument(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()

	const tag, rep = uint32(1204), uint32(88)
	type stateKey struct{}
	var dropped []uint32
	err = rt.WithInstance(ctx, hostResourceTypeArgument, func(in *component.Instance) error {
		if _, err := in.Invoke(ctx, "run"); err != nil {
			return err
		}
		if !reflect.DeepEqual(dropped, []uint32{rep}) {
			return fmt.Errorf("guest drop called destructors with %v, want [%d]", dropped, rep)
		}
		return nil
	}, component.WithStrictHostImports(),
		component.WithResourceTag("host", "item", tag),
		component.WithHostState(stateKey{}, rep),
		component.WithDeclaredInstanceImport("host", "make", func(call component.HostCall, _ []component.Value) ([]component.Value, error) {
			if state := call.Instance.HostState(stateKey{}); state != rep {
				return nil, fmt.Errorf("host state = %v, want %d", state, rep)
			}
			return []component.Value{rep}, nil
		}),
		component.WithHostResourceDtor(tag, func(_ context.Context, value uint32) error {
			dropped = append(dropped, value)
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(dropped, []uint32{rep}) {
		t.Fatalf("resource destructors after close = %v, want [%d]", dropped, rep)
	}
}

//go:embed testdata/guest-resource-type-arguments.wasm
var guestResourceTypeArguments []byte

func TestForwardedGuestResourceTypeArguments(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, guestResourceTypeArguments, func(in *component.Instance) error {
		if _, err := in.Invoke(ctx, "run"); err != nil {
			return err
		}
		if _, err := in.Invoke(ctx, "run-grouped"); err != nil {
			return err
		}
		for _, check := range []struct {
			name string
			want uint32
		}{{"count-first", 52}, {"count-second", 20}} {
			result, err := in.Invoke(ctx, check.name)
			if err != nil || !reflect.DeepEqual(result, []component.Value{check.want}) {
				return fmt.Errorf("%s = %v, %v; want [%d]", check.name, result, err, check.want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

//go:embed testdata/guest-resource-package.wasm
var guestResourcePackage []byte

func TestNestedGuestResourcePackage(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, guestResourcePackage, func(in *component.Instance) error {
		for _, export := range []string{"run", "run-relayed"} {
			if _, err := in.Invoke(ctx, export); err != nil {
				return err
			}
		}
		for _, check := range []struct {
			name string
			want uint32
		}{{"count-first", 22}, {"count-second", 26}} {
			result, err := in.Invoke(ctx, check.name)
			if err != nil || !reflect.DeepEqual(result, []component.Value{check.want}) {
				return fmt.Errorf("%s = %v, %v; want [%d]", check.name, result, err, check.want)
			}
		}
		return nil
	}, component.WithStrictHostImports())
	if err != nil {
		t.Fatal(err)
	}
}

//go:embed testdata/guest-resource-async-record.wasm
var guestResourceAsyncRecord []byte

func TestForwardedGuestResourceInAsyncRecord(t *testing.T) {
	ctx := context.Background()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, guestResourceAsyncRecord, func(in *component.Instance) error {
		if _, err := in.Invoke(ctx, "run"); err != nil {
			return err
		}
		result, err := in.Invoke(ctx, "count")
		if err != nil || !reflect.DeepEqual(result, []component.Value{uint32(65)}) {
			return fmt.Errorf("provider destructor count = %v, %v; want [65]", result, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
