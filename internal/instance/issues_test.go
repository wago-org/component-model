package instance

import (
	"context"
	stdbinary "encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
	api "github.com/wago-org/component-model/internal/engine"
)

type testFuncDef struct{ params, results []api.ValueType }

func (d testFuncDef) ParamTypes() []api.ValueType  { return d.params }
func (d testFuncDef) ResultTypes() []api.ValueType { return d.results }

type testFunction struct {
	def  testFuncDef
	call func(context.Context, []uint64) error
}

func (f *testFunction) Definition() api.FunctionDefinition { return f.def }
func (f *testFunction) Call(ctx context.Context, args ...uint64) ([]uint64, error) {
	stack := append([]uint64(nil), args...)
	if err := f.CallWithStack(ctx, stack); err != nil {
		return nil, err
	}
	return stack[:len(f.def.results)], nil
}
func (f *testFunction) CallWithStack(ctx context.Context, stack []uint64) error {
	if f.call != nil {
		return f.call(ctx, stack)
	}
	return nil
}

type testMemory struct{ buf []byte }

func (m *testMemory) Bytes() ([]byte, bool) { return m.buf, true }

type testModule struct {
	mem   api.Memory
	funcs map[string]api.Function
	close func()
}

func TestHostByteListLifting(t *testing.T) {
	byteList := binary.ListDesc{Element: binary.TypeRef{Primitive: "u8"}}
	fd, resolve := synthFuncDesc([]binary.TypeDesc{byteList}, nil)
	tuple := binary.TupleDesc{Elements: []binary.TypeRef{fd.Params[0].Type}}
	plans, err := buildHostParamPlans(fd, resolve)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"sync-flat", "sync-spilled", "async-flat", "async-spilled", "default"} {
		t.Run(mode, func(t *testing.T) {
			mem := make([]byte, 64)
			stdbinary.LittleEndian.PutUint32(mem[0:], 32)
			stdbinary.LittleEndian.PutUint32(mem[4:], 2)
			copy(mem[32:], []byte{9, 200})
			mod := &testModule{mem: &testMemory{buf: mem}}
			flat := []uint64{32, 2}
			var args []abi.Value
			var err error
			switch mode {
			case "sync-flat", "default":
				args, _, err = liftHostArgsPlanned(nil, plans, resolve, flat, mod, nil, abi.UTF8, mode != "default")
			case "sync-spilled":
				args, _, err = liftHostArgsSpilled(nil, plans, tuple, resolve, 0, mod, nil, abi.UTF8, true)
			case "async-flat":
				args, err = liftAsyncHostArgsPlanned(nil, plans, resolve, flat, mod, nil, newSubtask(), abi.UTF8, true)
			case "async-spilled":
				args, err = liftAsyncHostArgsSpilled(nil, plans, tuple, resolve, 0, mod, nil, newSubtask(), abi.UTF8, true)
			}
			if err != nil || len(args) != 1 {
				t.Fatalf("arguments = %v, %v", args, err)
			}
			if mode == "default" {
				if got, ok := args[0].([]abi.Value); !ok || !slices.Equal(got, []abi.Value{uint32(9), uint32(200)}) {
					t.Fatalf("default argument = %#v", args[0])
				}
				return
			}
			mem[32] = 0
			if got, ok := args[0].([]byte); !ok || !slices.Equal(got, []byte{9, 200}) {
				t.Fatalf("owned byte argument = %#v", args[0])
			}
		})
	}
	if _, err := abi.LiftByteList(make([]byte, 64), 63, 2); err == nil {
		t.Fatal("byte list lifted past the end of memory")
	}
}

func TestResumableTaskContextAllowsTasklessCall(t *testing.T) {
	ctx := context.WithValue(context.Background(), struct{}{}, "value")
	if got := resumableTaskContext(ctx, nil); got != ctx {
		t.Fatal("task-less resumable context changed an ordinary context")
	}
}

func (*testModule) Name() string                                                   { return "test" }
func (m *testModule) Memory() api.Memory                                           { return m.mem }
func (m *testModule) ExportedFunction(name string) api.Function                    { return m.funcs[name] }
func (*testModule) ExportedFunctionDefinitions() map[string]api.FunctionDefinition { return nil }
func (*testModule) ExportedMemory(string) api.Memory                               { return nil }
func (*testModule) ExportedGlobal(string) api.Global                               { return nil }
func (m *testModule) Close(context.Context) error {
	if m.close != nil {
		m.close()
	}
	return nil
}

func TestBindAsyncLiftChecksResolvedCoreFunctionTypes(t *testing.T) {
	i32, i64 := api.ValueTypeI32, api.ValueTypeI64
	componentType := binary.FuncDesc{
		Async:  true,
		Params: []binary.FuncParam{{Name: "n", Type: binary.TypeRef{Primitive: "u32"}}},
	}
	for _, tc := range []struct {
		name     string
		entry    testFuncDef
		callback *testFuncDef
		wantErr  string
	}{
		{
			name:  "stackful",
			entry: testFuncDef{params: []api.ValueType{i32}},
		},
		{
			name:    "stackful wrong parameter type",
			entry:   testFuncDef{params: []api.ValueType{i64}},
			wantErr: `canon lift core function "run": has signature [i64] -> [], want [i32] -> []`,
		},
		{
			name:     "callback",
			entry:    testFuncDef{params: []api.ValueType{i32}, results: []api.ValueType{i32}},
			callback: &testFuncDef{params: []api.ValueType{i32, i32, i32}, results: []api.ValueType{i32}},
		},
		{
			name:     "callback wrong entry result type",
			entry:    testFuncDef{params: []api.ValueType{i32}, results: []api.ValueType{i64}},
			callback: &testFuncDef{params: []api.ValueType{i32, i32, i32}, results: []api.ValueType{i32}},
			wantErr:  `canon lift core function "run": has signature [i32] -> [i64], want [i32] -> [i32]`,
		},
		{
			name:     "callback wrong event types",
			entry:    testFuncDef{params: []api.ValueType{i32}, results: []api.ValueType{i32}},
			callback: &testFuncDef{params: []api.ValueType{i32, i32, i64}, results: []api.ValueType{i32}},
			wantErr:  "canonical option `callback` core function \"callback\": has signature [i32 i32 i64] -> [i32], want [i32 i32 i32] -> [i32]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canon := binary.Canon{Kind: binary.CanonKindLift, Opts: []binary.CanonOpt{{Kind: 0x06}}}
			mod := &testModule{funcs: map[string]api.Function{"run": &testFunction{def: tc.entry}}}
			if tc.callback != nil {
				canon.Opts = append(canon.Opts, binary.CanonOpt{Kind: 0x07, Idx: 1})
				mod.funcs["callback"] = &testFunction{def: *tc.callback}
			}
			comp := &binary.Component{
				Canons: []binary.Canon{canon},
				Types:  []binary.Type{{Descriptor: componentType}},
			}
			componentFunc := func(uint32) (bool, int, aliasTarget, error) { return true, 0, aliasTarget{}, nil }
			coreFuncTarget := func(index int) (api.Module, string, error) {
				if index == 0 {
					return mod, "run", nil
				}
				return mod, "callback", nil
			}
			_, err := bindFuncExportGraph(comp, nil, 0, componentFunc, coreFuncTarget, nil, nil, "command.run", nil, nil)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestReallocTrapPoisonsInstance(t *testing.T) {
	realloc := &testFunction{def: testFuncDef{params: []api.ValueType{api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32, api.ValueTypeI32}, results: []api.ValueType{api.ValueTypeI32}}, call: func(context.Context, []uint64) error {
		return errors.New("realloc trap")
	}}
	main := &testFunction{}
	mod := &testModule{mem: &testMemory{buf: make([]byte, 64)}, funcs: map[string]api.Function{"run": main, "cabi_realloc": realloc}}
	be := &boundExport{mod: mod, funcName: "run", fd: binary.FuncDesc{Params: []binary.FuncParam{{Name: "s", Type: binary.TypeRef{Primitive: "string"}}}}}
	finalizeBoundExport(be, nil, nil, nil, 0)
	in := &Instance{resources: newHandleTable(), sched: &sched{}}
	if _, err := in.invoke(context.Background(), be, "run", []abi.Value{"hello"}); err == nil {
		t.Fatal("expected realloc trap")
	}
	if _, err := in.invoke(context.Background(), &boundExport{}, "later", nil); err == nil || !strings.Contains(err.Error(), "cannot enter component instance") {
		t.Fatalf("second call error = %v, want poisoned-instance error", err)
	}
}

func TestIsolatedReallocReusesClearedTask(t *testing.T) {
	ctx := context.Background()
	caller, thread := new(task), new(guestThread)
	in := &Instance{activeTask: caller, activeThread: thread, mayLeave: true}
	var outerTask *task
	inner := in.isolateRealloc(abi.Realloc{Ctx: ctx, Call: func(context.Context, uint32, uint32, uint32, uint32) (uint32, error) {
		if in.activeTask == outerTask || in.activeTask.ctxStorage != [2]uint64{} {
			t.Fatal("nested allocation did not get fresh context slots")
		}
		in.activeTask.ctxStorage[0] = 23
		return 0, errors.New("allocator trap")
	}})
	outer := in.isolateRealloc(abi.Realloc{Ctx: ctx, Call: func(context.Context, uint32, uint32, uint32, uint32) (uint32, error) {
		if in.activeTask == caller || in.activeThread != nil || in.mayLeave ||
			in.activeTask.ctxStorage != [2]uint64{} || in.activeTask.ctx != ctx {
			t.Fatal("allocation did not enter an isolated task")
		}
		if outerTask != nil && in.activeTask != outerTask {
			t.Fatal("sequential allocations did not reuse the task")
		}
		outerTask = in.activeTask
		outerTask.ctxStorage[0] = 17
		if _, err := inner.Grow(0, 0, 1, 1); err == nil {
			t.Fatal("nested trap did not reach the allocator")
		}
		if in.activeTask != outerTask || outerTask.ctxStorage[0] != 17 {
			t.Fatal("nested trap changed the enclosing allocator task")
		}
		return 0, nil
	}})
	for range 2 {
		if _, err := outer.Grow(0, 0, 1, 1); err != nil {
			t.Fatal(err)
		}
		if in.activeTask != caller || in.activeThread != thread || !in.mayLeave {
			t.Fatal("allocator did not restore caller state")
		}
		if in.reallocTask.ctx != nil || in.reallocTask.inst != nil {
			t.Fatal("spare task retained call state")
		}
	}
}

func TestGuestResultLiftTrapPoisonsInstance(t *testing.T) {
	main := &testFunction{
		def: testFuncDef{results: []api.ValueType{api.ValueTypeI32}},
		call: func(_ context.Context, stack []uint64) error {
			stack[0] = 0xd800 // invalid Unicode scalar value
			return nil
		},
	}
	mod := &testModule{funcs: map[string]api.Function{"run": main}}
	be := &boundExport{
		mod:      mod,
		funcName: "run",
		fd: binary.FuncDesc{Results: binary.FuncResults{Named: []binary.FuncResult{{
			Name: "value",
			Type: binary.TypeRef{Primitive: "char"},
		}}}},
	}
	finalizeBoundExport(be, nil, nil, nil, 0)
	in := &Instance{resources: newHandleTable(), sched: &sched{}}
	if _, err := in.invoke(context.Background(), be, "run", nil); err == nil {
		t.Fatal("expected invalid guest result to trap")
	}
	if _, err := in.invoke(context.Background(), be, "later", nil); err == nil || !strings.Contains(err.Error(), "cannot enter component instance") {
		t.Fatalf("second call error = %v, want poisoned-instance error", err)
	}
}

func TestStaticResultShapeErrorDoesNotPoisonInstance(t *testing.T) {
	main := &testFunction{}
	mod := &testModule{funcs: map[string]api.Function{"run": main}}
	bad := &boundExport{
		mod:      mod,
		funcName: "run",
		fd: binary.FuncDesc{Results: binary.FuncResults{Named: []binary.FuncResult{{
			Name: "value",
			Type: binary.TypeRef{Primitive: "char"},
		}}}},
	}
	finalizeBoundExport(bad, nil, nil, nil, 0)
	in := &Instance{resources: newHandleTable(), sched: &sched{}}
	if _, err := in.invoke(context.Background(), bad, "bad", nil); err == nil {
		t.Fatal("expected static result-shape error")
	}

	good := &boundExport{mod: mod, funcName: "run"}
	finalizeBoundExport(good, nil, nil, nil, 0)
	if _, err := in.invoke(context.Background(), good, "good", nil); err != nil {
		t.Fatalf("later valid call failed after static result error: %v", err)
	}
}

func TestCanonicalLiftOptionsRequireGraphPath(t *testing.T) {
	for _, kind := range []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07} {
		comp := &binary.Component{Canons: []binary.Canon{{Kind: binary.CanonKindLift, Opts: []binary.CanonOpt{{Kind: kind}}}}}
		if !needsGraphPath(comp) {
			t.Fatalf("canon lift option %#x did not require graph path", kind)
		}
	}
}

func TestImportKeysUseComponentModelVersionCompatibility(t *testing.T) {
	tests := []struct {
		a, b  string
		equal bool
	}{
		{"wasi:io/streams@0.2.3", "wasi:io/streams@0.2.12", true},
		{"wasi:io/streams@0.2.6-rc.1", "wasi:io/streams@0.2.12+build.7", true},
		{"wasi:io/streams@0.2.3", "wasi:io/streams@0.3.0", false},
		{"example:pkg/api@1.1.0", "example:pkg/api@1.9.7", true},
		{"example:pkg/api@1.1.0", "example:pkg/api@2.0.0", false},
		{"example:pkg/api@0.0.5", "example:pkg/api@0.0.6", false},
		{"example:pkg/api@not-semver", "example:pkg/api@also-bad", false},
		{"example:pkg/api@1.2.3-01", "example:pkg/api@1.9.0", false},
		{"example:pkg/api@1.1.0#nested", "example:pkg/api@1.9.7#nested", true},
		{"example:pkg/api@1.1.0#nested", "example:pkg/api@2.0.0#nested", false},
		{"example:pkg/api@1.1.0#example:pkg/child@0.2.1", "example:pkg/api@1.9.7#example:pkg/child@0.2.4", true},
		{"example:pkg/api@1.1.0#example:pkg/child@0.2.1", "example:pkg/api@1.9.7#example:pkg/child@0.3.0", false},
	}
	for _, tc := range tests {
		a := mkImportKey(tc.a, "run")
		b := mkImportKey(tc.b, "run")
		if got := a == b; got != tc.equal {
			t.Errorf("mkImportKey(%q) == mkImportKey(%q) is %v, want %v (%q vs %q)", tc.a, tc.b, got, tc.equal, a.iface, b.iface)
		}
	}
}

func TestDuplicateCompatibleImportRegistrationIsRejected(t *testing.T) {
	fn := func(context.Context, []abi.Value) ([]abi.Value, error) { return nil, nil }
	cfg := newConfig([]Option{
		WithImport("wasi:io/streams@0.2.3", "run", fn, nil, nil),
		WithImport("wasi:io/streams@0.2.12", "run", fn, nil, nil),
	})
	if cfg.registrationErr == nil {
		t.Fatal("compatible duplicate registration was accepted")
	}
}

func TestDuplicateCanonicalStringEncodingIsRejected(t *testing.T) {
	comp := &binary.Component{Canons: []binary.Canon{{Kind: binary.CanonKindLift, Opts: []binary.CanonOpt{{Kind: 0x00}, {Kind: 0x01}}}}}
	if err := validateCanonicalStringEncodings(comp); err == nil {
		t.Fatal("multiple string encoding options were accepted")
	}
}

func TestAsyncExecutionLeaseExcludesOtherCalls(t *testing.T) {
	in := &Instance{}
	if !in.claimAsyncExecution() {
		t.Fatal("first async execution lease was rejected")
	}
	if in.claimAsyncExecution() {
		t.Fatal("second async execution lease was accepted")
	}
	if in.syncCallMu.TryLock() {
		in.syncCallMu.Unlock()
		t.Fatal("synchronous execution overlapped async lease")
	}
	in.releaseAsyncExecution()
	if !in.syncCallMu.TryLock() {
		t.Fatal("execution lease remained held after release")
	}
	in.syncCallMu.Unlock()
}

func TestCallOfAsyncExportWaitsForExecutionLease(t *testing.T) {
	in := &Instance{mayEnter: true, sched: &sched{}}
	if !in.claimAsyncExecution() {
		t.Fatal("could not claim async execution lease")
	}
	be := &boundExport{asyncCallback: true, funcName: "run"}
	done := make(chan error, 1)
	go func() {
		_, err := in.invoke(context.Background(), be, "run", nil)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("Call returned while async lease was held: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	in.releaseAsyncExecution()
	if err := <-done; err == nil {
		t.Fatal("Call unexpectedly succeeded")
	}
}

func TestCallAsyncCompletionQueuesEvenBeforeHostCallbackReturns(t *testing.T) {
	in := &Instance{sched: &sched{}}
	p := &PendingCall{in: in, done: make(chan struct{})}
	in.amu.Lock()
	in.pending = p
	in.amu.Unlock()
	st := newSubtask()
	st.resolveFn = func([]abi.Value) error {
		t.Fatal("completion applied off-driver")
		return nil
	}
	ac := &st.ac
	ac.in, ac.st = in, st
	ac.pending = p
	ac.inCall.Store(true)
	if err := ac.Resolve(nil); err != nil {
		t.Fatal(err)
	}
	in.amu.Lock()
	queued := len(in.mailbox)
	in.amu.Unlock()
	if queued != 1 {
		t.Fatalf("queued completions = %d, want 1", queued)
	}
}

func TestLateAsyncCompletionReturnsClosedError(t *testing.T) {
	in := &Instance{sched: &sched{}}
	p := &PendingCall{in: in, done: make(chan struct{})}
	st := newSubtask()
	ac := &st.ac
	ac.in, ac.st = in, st
	p.registerAsyncCall(ac)
	in.pending = p
	in.finishAsync(p, nil, errCallAsyncCancelled)
	if err := ac.Resolve(nil); !errors.Is(err, errAsyncCallClosed) {
		t.Fatalf("late Resolve error = %v, want ErrCallClosed", err)
	}
	if err := ac.ResolveCancelled(); !errors.Is(err, errAsyncCallClosed) {
		t.Fatalf("late ResolveCancelled error = %v, want ErrCallClosed", err)
	}
}

func TestConcurrentAsyncResolvesAreOneShot(t *testing.T) {
	in := &Instance{sched: &sched{}}
	p := &PendingCall{in: in, done: make(chan struct{})}
	in.pending = p
	st := newSubtask()
	ac := &st.ac
	ac.in, ac.st = in, st
	ac.pending = p
	errs := make(chan error, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			errs <- ac.Resolve(nil)
		}()
	}
	close(start)
	var successes, failures int
	for range 2 {
		if err := <-errs; err != nil {
			failures++
		} else {
			successes++
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("Resolve results: %d successes, %d failures; want 1 and 1", successes, failures)
	}
}

func TestNestedAsyncCompletionUsesRootPendingCall(t *testing.T) {
	scheduler := &sched{}
	root := &Instance{sched: scheduler}
	child := &Instance{sched: scheduler}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pending, err := root.startPendingCall(ctx, cancel, nil, "run")
	if err != nil {
		t.Fatal(err)
	}
	st := newSubtask()
	ac := &st.ac
	ac.in, ac.st = child, st
	childPending := child.sched.pending.Load()
	if childPending != pending {
		t.Fatal("nested component did not observe the root invocation")
	}
	hostCtx := childPending.registerAsyncCall(ac)
	if hostCtx != ctx {
		t.Fatal("nested import did not inherit the root invocation context")
	}
	if err := ac.Resolve(nil); err != nil {
		t.Fatal(err)
	}
	if len(root.mailbox) != 1 || len(child.mailbox) != 0 {
		t.Fatal("nested async completion did not reach the root scheduler mailbox")
	}
}

func TestClosingRootCancelsPendingNestedCall(t *testing.T) {
	scheduler := &sched{}
	root := &Instance{sched: scheduler}
	nested := &Instance{sched: scheduler}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if !nested.claimAsyncExecution() {
		t.Fatal("nested call could not acquire the execution lease")
	}
	pending, err := nested.startPendingCall(ctx, cancel, nil, "run")
	if err != nil {
		t.Fatal(err)
	}
	pending.releaseDriver()
	if err := root.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := pending.Await(context.Background()); !errors.Is(err, errCallAsyncCancelled) {
		t.Fatalf("pending nested call returned %v, want cancellation", err)
	}
}

func TestPendingCallDrainsExternalWorkWhileGuestKeepsYielding(t *testing.T) {
	in := &Instance{sched: &sched{}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	task := &task{}
	if !in.claimAsyncExecution() {
		t.Fatal("could not acquire execution lease")
	}
	pending, err := in.startPendingCall(ctx, cancel, task, "run")
	if err != nil {
		t.Fatal(err)
	}
	call := HostCall{Context: ctx, Instance: in, pending: pending}
	if err := call.Post(func() error {
		task.state = taskResolved
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var step func()
	steps := 0
	step = func() {
		steps++
		if steps == 128 {
			t.Fatal("external completion was starved by the runnable queue")
		}
		in.sched.enqueueVoid(step)
	}
	in.sched.enqueueVoid(step)
	if err := in.pumpPending(pending); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pending.Done():
	default:
		t.Fatal("external completion did not resolve the invocation")
	}
}

func TestSchedulerReturnsPostedGuestTrapAsError(t *testing.T) {
	want := errors.New("guest realloc trapped")
	scheduler := &sched{}
	scheduler.enqueue(func() error { panic(want) })
	if _, err := scheduler.step(); !errors.Is(err, want) {
		t.Fatalf("posted trap = %v, want %v", err, want)
	}
}

func TestSchedulerNestedStepPreservesPumpScope(t *testing.T) {
	s := &sched{}
	s.enqueue(func() error {
		s.enqueue(func() error { return nil })
		if progressed, err := s.step(); err != nil || !progressed {
			return fmt.Errorf("nested scheduler step = %v, %v", progressed, err)
		}
		if !s.pumping {
			return errors.New("nested step ended the outer scheduler scope")
		}
		return nil
	})
	if progressed, err := s.step(); err != nil || !progressed || s.pumping {
		t.Fatalf("scheduler step = %v, %v, pumping = %v", progressed, err, s.pumping)
	}
}

func TestSchedulerUnparkReleasesTaskReference(t *testing.T) {
	s := &sched{}
	first, middle, last := &guestTask{}, &guestTask{}, &guestTask{}
	s.park(first)
	s.park(middle)
	s.park(last)
	s.unpark(middle)
	if len(s.parked) != 2 || s.parked[0] != first || s.parked[1] != last {
		t.Fatal("unpark changed the order of the remaining tasks")
	}
	s.unpark(last)
	s.unpark(first)
	for _, task := range s.parked[:cap(s.parked)] {
		if task != nil {
			t.Fatal("scheduler retained an unparked task in the backing array")
		}
	}
}

func TestCancelStartingSubtaskReusesHandle(t *testing.T) {
	ctx := context.Background()
	s := &sched{}
	caller := &Instance{sched: s, resources: newHandleTable(), mayLeave: true}
	callee := &Instance{sched: s, mayEnter: true, backpressure: 1}
	target := &guestAsyncTarget{sub: callee, be: &boundExport{stackful: true}}
	lower, _, _, err := buildAsyncHostWrapper(caller, "callee", "run", &hostImport{asyncTarget: target}, caller.resources, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	cancel := subtaskCancelHostFuncGraph(caller, binary.Canon{}).fn
	drop := subtaskDropHostFunc(caller).fn
	s.enqueue(func() error {
		var stack [1]uint64
		for iteration := 0; iteration < 1000; iteration++ {
			lower.Call(ctx, nil, stack[:])
			state, handle := subtaskState(stack[0]&15), stack[0]>>4
			if state != subtaskStarting || handle != 1 {
				return fmt.Errorf("iteration %d: lower returned state %d and handle %d, want STARTING and handle 1", iteration, state, handle)
			}
			stack[0] = handle
			cancel.Call(ctx, nil, stack[:])
			if subtaskState(stack[0]) != subtaskCancelledBeforeStarted {
				return fmt.Errorf("iteration %d: cancellation returned state %d, want START_CANCELLED", iteration, stack[0])
			}
			if !s.pumping {
				return fmt.Errorf("iteration %d: cancellation cleared the enclosing scheduler scope", iteration)
			}
			stack[0] = handle
			drop.Call(ctx, nil, stack[:])
		}
		return nil
	})
	if progressed, err := s.step(); err != nil || !progressed {
		t.Fatalf("scheduler step = %v, %v", progressed, err)
	}
	if _, exists := caller.resources.getEntry(1); exists {
		t.Fatal("handle table retained the completed subtask")
	}
	if s.pumping || len(s.parked) != 0 || callee.numWaitingToEnter != 0 || s.liveGoroutines != 0 {
		t.Fatal("scheduler or handle table retained completed subtasks")
	}
}

func TestSubtaskCancelReservesEventDuringReentry(t *testing.T) {
	for _, async := range []bool{false, true} {
		t.Run(fmt.Sprintf("async=%t", async), func(t *testing.T) {
			ctx := context.Background()
			in := &Instance{sched: &sched{}, resources: newHandleTable(), mayLeave: true}
			st, set := newSubtask(), &waitableSet{}
			handle, setHandle, err := in.resources.addEntryPair(st, set)
			if err != nil {
				t.Fatal(err)
			}
			cancel := subtaskCancelHostFuncGraph(in, binary.Canon{Async: async}).fn
			join := waitableJoinHostFunc(in).fn
			runCancel := func() error {
				return (schedThunk{fe: func() error {
					stack := []uint64{uint64(handle)}
					cancel.Call(ctx, nil, stack)
					if subtaskState(stack[0]) != subtaskCancelledBeforeStarted {
						return fmt.Errorf("cancel returned state %d, want START_CANCELLED", stack[0])
					}
					return nil
				}}).run()
			}
			st.join(set)
			if err := runCancel(); err == nil || !strings.Contains(err.Error(), "belongs to a waitable set") || st.cancellationRequested {
				t.Fatalf("cancel of joined subtask = %v, requested = %v", err, st.cancellationRequested)
			}
			st.join(nil)
			st.onCancelHook = func() {
				st.resolve(subtaskCancelledBeforeStarted, nil)
				installSubtaskEvent(st, handle)
				joinErr := (schedThunk{fe: func() error {
					join.Call(ctx, nil, []uint64{uint64(handle), uint64(setHandle)})
					return nil
				}}).run()
				if joinErr == nil || !strings.Contains(joinErr.Error(), "waitable.join") {
					t.Fatalf("join during on-cancel callback = %v, want trap", joinErr)
				}
			}
			if err := runCancel(); err != nil || st.syncWaiter || st.inWaitableSet() || !st.resolveDelivered() {
				t.Fatalf("cancel = %v, waiter=%t, joined=%t, delivered=%t", err, st.syncWaiter, st.inWaitableSet(), st.resolveDelivered())
			}
		})
	}
}

func TestHandleTableLimit(t *testing.T) {
	table := newHandleTable()
	if err := table.SetLimit(1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := table.addEntryPair(&waitableSet{}, &waitableSet{}); !errors.Is(err, errHandleTableFull) {
		t.Fatalf("pair allocation = %v, want capacity error", err)
	}
	handle, err := table.TryNewOwn(7, 42)
	if err != nil || handle != 1 {
		t.Fatalf("own allocation = %d, %v, want handle 1", handle, err)
	}
	scope := &task{}
	if _, err := table.NewBorrowScoped(7, 42, scope); !errors.Is(err, errHandleTableFull) || scope.numBorrows != 0 {
		t.Fatalf("scoped borrow = %v, outstanding borrows = %d", err, scope.numBorrows)
	}
	if err := table.SetLimit(0); err != nil {
		t.Fatal(err)
	}
	if rep, err := table.TakeOwn(7, handle); err != nil || rep != 42 {
		t.Fatalf("existing handle after lowering limit = %d, %v", rep, err)
	}
	if _, err := table.TryNewOwn(7, 43); !errors.Is(err, errHandleTableFull) {
		t.Fatalf("own allocation at limit 0 = %v, want capacity error", err)
	}
	if err := table.SetLimit(1); err != nil {
		t.Fatal(err)
	}
	if reused, err := table.TryNewOwn(7, 43); err != nil || reused != handle {
		t.Fatalf("own allocation after raising limit = %d, %v, want handle %d", reused, err, handle)
	}
}

func TestPendingCallHasSingleDriver(t *testing.T) {
	in := &Instance{}
	p := &PendingCall{in: in, done: make(chan struct{})}
	if err := p.claimDriver(); err != nil {
		t.Fatal(err)
	}
	if err := p.claimDriver(); !errors.Is(err, errAsyncDriverActive) {
		t.Fatalf("second driver claim error = %v, want driver-active error", err)
	}
	p.releaseDriver()
	if err := p.claimDriver(); err != nil {
		t.Fatalf("driver claim after release: %v", err)
	}
	p.releaseDriver()
}

func TestStalePendingCallCannotClearNewAsyncCall(t *testing.T) {
	in := &Instance{}
	old := &PendingCall{in: in, done: make(chan struct{}), closed: true}
	close(old.done)
	current := &PendingCall{in: in, done: make(chan struct{})}
	in.pending = current
	in.finishAsync(old, nil, errCallAsyncCancelled)
	if in.pending != current {
		t.Fatal("stale finish changed the current async call")
	}
}

func TestCloseCancelsAsyncLeaseBeforeLocking(t *testing.T) {
	in := &Instance{resources: newHandleTable(), sched: &sched{}}
	if !in.claimAsyncExecution() {
		t.Fatal("could not claim async execution lease")
	}
	p := &PendingCall{in: in, done: make(chan struct{}), lease: true}
	in.pending = p
	if err := in.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
	default:
		t.Fatal("Close did not cancel pending call")
	}
}

func TestSynchronousInvocationsAreSerialized(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{}, 2)
	var active, maximum atomic.Int32
	fn := &testFunction{call: func(context.Context, []uint64) error {
		n := active.Add(1)
		for old := maximum.Load(); n > old && !maximum.CompareAndSwap(old, n); old = maximum.Load() {
		}
		started <- struct{}{}
		<-release
		active.Add(-1)
		return nil
	}}
	mod := &testModule{funcs: map[string]api.Function{"run": fn}}
	be := &boundExport{mod: mod, funcName: "run"}
	finalizeBoundExport(be, nil, nil, nil, 0)
	in := &Instance{resources: newHandleTable(), sched: &sched{}}
	done := make(chan error, 2)
	for range 2 {
		go func() { _, err := in.invoke(context.Background(), be, "run", nil); done <- err }()
	}
	<-started
	select {
	case <-started:
		t.Fatal("second synchronous call entered before the first returned")
	case <-time.After(20 * time.Millisecond):
	}
	release <- struct{}{}
	<-started
	release <- struct{}{}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if got := maximum.Load(); got != 1 {
		t.Fatalf("maximum concurrent calls = %d, want 1", got)
	}
}

func TestBoundCanonicalHostAdapterUsesSelectedMemory(t *testing.T) {
	for _, bound := range []bool{false, true} {
		in := &Instance{resources: newHandleTable(), mayLeave: true}
		caller := &testModule{mem: &testMemory{buf: []byte("caller")}}
		var target api.Module
		want := "caller"
		if bound {
			target = &testModule{mem: &testMemory{buf: []byte("target")}}
			want = "target"
		}
		var got any
		hi := &hostImport{
			params: []binary.TypeDesc{binary.PrimitiveDesc{Prim: "string"}},
			fn: func(_ context.Context, args []abi.Value) ([]abi.Value, error) {
				got = args[0]
				return nil, nil
			},
		}
		fn, _, _, err := buildHostWrapper(in, "test:pkg/host", "read", hi, in.resources, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, forwardable := fn.(api.GoStackFunc)
		if forwardable != bound {
			t.Fatalf("adapter with bound memory %v has forwardable = %v", bound, forwardable)
		}
		fn.Call(context.Background(), caller, []uint64{0, 6})
		if got != want {
			t.Fatalf("adapter with forwardable = %v read %q, want %q", forwardable, got, want)
		}
	}
}

func TestCanonicalHostAdapterForwardsWithoutCallerMemory(t *testing.T) {
	u32 := binary.PrimitiveDesc{Prim: "u32"}
	tuple := binary.TupleDesc{Elements: []binary.TypeRef{{Primitive: "u32"}, {Primitive: "u32"}}}
	bound := &testModule{mem: &testMemory{buf: make([]byte, 16)}}
	for _, tc := range []struct {
		name        string
		async       bool
		results     []binary.TypeDesc
		memory      api.Module
		forwardable bool
	}{
		{"flat sync result", false, []binary.TypeDesc{u32}, nil, runtime.Compiler == "tinygo"},
		{"spilled sync result", false, []binary.TypeDesc{tuple}, nil, false},
		{"no async result", true, nil, nil, true},
		{"spilled async result", true, []binary.TypeDesc{u32}, nil, false},
		{"async result in bound memory", true, []binary.TypeDesc{u32}, bound, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := &Instance{resources: newHandleTable(), mayLeave: true}
			hi := &hostImport{results: tc.results}
			build := buildHostWrapper
			if tc.async {
				build = buildAsyncHostWrapper
			}
			fn, _, _, err := build(in, "test:pkg/host", "read", hi, in.resources, tc.memory, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, forwardable := fn.(api.GoStackFunc); forwardable != tc.forwardable {
				t.Fatalf("forwardable = %v, want %v", forwardable, tc.forwardable)
			}
		})
	}
}

func TestHostImportErrorRestoresExecutionMarkers(t *testing.T) {
	wantErr := errors.New("host failed")
	in := &Instance{resources: newHandleTable(), mayLeave: true}
	hi := &hostImport{fn: func(context.Context, []abi.Value) ([]abi.Value, error) {
		return nil, wantErr
	}}
	fn, _, _, err := buildHostWrapper(in, "test:pkg/host", "fail", hi, in.resources, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	assertPanicsWith(t, wantErr.Error(), func() {
		fn.Call(context.Background(), &testModule{}, nil)
	})
	if got := in.inHostCall; got != 0 {
		t.Fatalf("inHostCall = %d after host error, want 0", got)
	}
}

func TestHostImportPanicRestoresExecutionMarkers(t *testing.T) {
	in := &Instance{resources: newHandleTable(), mayLeave: true}
	hi := &hostImport{fn: func(context.Context, []abi.Value) ([]abi.Value, error) {
		panic("host panicked")
	}}
	fn, _, _, err := buildHostWrapper(in, "test:pkg/host", "panic", hi, in.resources, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	assertPanicsWith(t, "host panicked", func() {
		fn.Call(context.Background(), &testModule{}, nil)
	})
	if got := in.inHostCall; got != 0 {
		t.Fatalf("inHostCall = %d after host panic, want 0", got)
	}
}

func TestAsyncHostImportErrorRestoresExecutionMarkers(t *testing.T) {
	wantErr := errors.New("async host failed")
	in := &Instance{resources: newHandleTable(), sched: &sched{}, mayLeave: true}
	handle := in.resources.NewOwn(3, 37)
	var call *AsyncCall
	hi := &hostImport{
		params: []binary.TypeDesc{binary.BorrowDesc{ResourceType: 3}},
		asyncFn: func(_ context.Context, _ []abi.Value, ac *AsyncCall) error {
			call = ac
			return wantErr
		},
	}
	fn, _, _, err := buildAsyncHostWrapper(in, "test:pkg/host", "fail", hi, in.resources, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	assertPanicsWith(t, wantErr.Error(), func() {
		fn.Call(context.Background(), &testModule{}, []uint64{uint64(handle)})
	})
	if got := in.inHostCall; got != 0 {
		t.Fatalf("inHostCall = %d after async host error, want 0", got)
	}
	if call == nil {
		t.Fatal("async host call was not invoked")
	}
	if call.inCall.Load() {
		t.Fatal("AsyncCall remained marked in-call after async host error")
	}
	if rep, err := in.resources.TakeOwn(3, handle); err != nil || rep != 37 {
		t.Fatalf("take after async host error = (%d, %v), want (37, nil)", rep, err)
	}
}

func TestAsyncHostImportPanicRestoresExecutionMarkers(t *testing.T) {
	in := &Instance{resources: newHandleTable(), sched: &sched{}, mayLeave: true}
	var call *AsyncCall
	hi := &hostImport{asyncFn: func(_ context.Context, _ []abi.Value, ac *AsyncCall) error {
		call = ac
		panic("async host panicked")
	}}
	fn, _, _, err := buildAsyncHostWrapper(in, "test:pkg/host", "panic", hi, in.resources, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	assertPanicsWith(t, "async host panicked", func() {
		fn.Call(context.Background(), &testModule{}, make([]uint64, 1))
	})
	if got := in.inHostCall; got != 0 {
		t.Fatalf("inHostCall = %d after async host panic, want 0", got)
	}
	if call == nil {
		t.Fatal("async host call was not invoked")
	}
	if call.inCall.Load() {
		t.Fatal("AsyncCall remained marked in-call after async host panic")
	}
}

func TestFailedHostArgumentLiftReleasesBorrows(t *testing.T) {
	for _, mode := range []struct {
		name  string
		build func(*Instance, string, string, *hostImport, *handleTable, api.Module, api.Function, ...abi.StringEncoding) (api.GoModuleFunction, []api.ValueType, []api.ValueType, error)
	}{
		{"sync", buildHostWrapper},
		{"async", buildAsyncHostWrapper},
	} {
		t.Run(mode.name, func(t *testing.T) {
			for _, layout := range []struct {
				name  string
				width int
			}{
				{"flat", 2},
				{"spilled", abi.MaxFlatParams + 1},
			} {
				t.Run(layout.name, func(t *testing.T) {
					const tag = 3
					in := &Instance{resources: newHandleTable(), sched: &sched{}, mayLeave: true}
					h := in.resources.NewOwn(tag, 37)
					params := make([]binary.TypeDesc, layout.width)
					params[0], params[1] = binary.BorrowDesc{ResourceType: tag}, binary.BorrowDesc{ResourceType: tag}
					for i := 2; i < len(params); i++ {
						params[i] = binary.PrimitiveDesc{Prim: "u32"}
					}
					fn, coreParams, _, err := mode.build(in, "test:pkg/host", "borrow", &hostImport{params: params}, in.resources, nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					mod := &testModule{}
					stack := []uint64{uint64(h), 0}
					if layout.name == "spilled" {
						mem := make([]byte, 4*layout.width)
						stdbinary.LittleEndian.PutUint32(mem, h)
						mod.mem = &testMemory{buf: mem}
						stack = []uint64{0}
					}
					if len(coreParams) != len(stack) {
						t.Fatalf("core parameter count = %d, want %d", len(coreParams), len(stack))
					}
					assertPanicsWith(t, "param 1: borrow", func() {
						fn.Call(context.Background(), mod, stack)
					})
					if rep, err := in.resources.TakeOwn(tag, h); err != nil || rep != 37 {
						t.Fatalf("take after failed lift = (%d, %v), want (37, nil)", rep, err)
					}
				})
			}
		})
	}
}

func assertPanicsWith(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		got := recover()
		if got == nil {
			t.Fatalf("did not panic; want panic containing %q", want)
		}
		if !strings.Contains(fmt.Sprint(got), want) {
			t.Fatalf("panic = %v, want text containing %q", got, want)
		}
	}()
	fn()
}

func TestHandleTableCloseDrainsHostResources(t *testing.T) {
	table := newHandleTable()
	var calls atomic.Int32
	wantErr := errors.New("dtor failed")
	table.registerHostDtor(7, func(context.Context, uint32) error {
		if calls.Add(1) == 1 {
			return wantErr
		}
		return nil
	})
	table.add(7, 10, true)
	table.add(7, 11, true)
	table.add(7, 12, false)
	if err := table.close(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("close error = %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("destructor calls = %d, want 2", got)
	}
	if err := table.close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("destructor calls after repeated close = %d, want 2", got)
	}
}

func TestInstanceCloseDrainsResourcesBeforeModules(t *testing.T) {
	var order []string
	table := newHandleTable()
	table.registerHostDtor(1, func(context.Context, uint32) error {
		order = append(order, "resource")
		return nil
	})
	table.add(1, 9, true)
	in := &Instance{resources: table, closers: []api.Module{&testModule{close: func() { order = append(order, "module") }}}}
	if err := in.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(order) != 2 || order[0] != "resource" || order[1] != "module" {
		t.Fatalf("close order = %v", order)
	}
}

func TestDropOwnedRunsTypedDestructorBeforeConsumingHandle(t *testing.T) {
	table := newHandleTable()
	wantErr := errors.New("destructor failed")
	fail := true
	table.registerDtor(7, func(context.Context, uint32) error {
		if fail {
			return wantErr
		}
		return nil
	})
	h := table.NewOwn(7, 42)
	if _, _, _, err := table.dropOwnedWithDtor(context.Background(), h); !errors.Is(err, wantErr) {
		t.Fatalf("drop error = %v, want destructor error", err)
	}
	if rep, err := table.Rep(7, h); err != nil || rep != 42 {
		t.Fatalf("handle after destructor error = (%d, %v), want live rep 42", rep, err)
	}
	fail = false
	typeIdx, rep, guestDtor, err := table.dropOwnedWithDtor(context.Background(), h)
	if err != nil || typeIdx != 7 || rep != 42 || !guestDtor {
		t.Fatalf("successful drop = (type %d, rep %d, guest %v, %v)", typeIdx, rep, guestDtor, err)
	}
	if _, err := table.Rep(7, h); err == nil {
		t.Fatal("handle remained live after successful destructor")
	}
}

func TestCanonicalDropKeepsDestructorBoundToRemovedHandle(t *testing.T) {
	table := newHandleTable()
	const resourceType = 7
	var destroyed []uint32
	table.registerDtor(resourceType, func(_ context.Context, rep uint32) error {
		destroyed = append(destroyed, rep)
		return nil
	})
	h := table.NewOwn(resourceType, 42)
	if err := table.Lend(resourceType, h); err != nil {
		t.Fatal(err)
	}
	if _, dtor, err := table.dropCanonical(resourceType, h); err == nil || dtor != nil {
		t.Fatal("dropping a lent handle must fail without exposing its destructor")
	}
	if err := table.Unlend(resourceType, h); err != nil {
		t.Fatal(err)
	}
	rep, dtor, err := table.dropCanonical(resourceType, h)
	if err != nil || dtor == nil {
		t.Fatalf("canonical drop: destructor present=%t, error=%v", dtor != nil, err)
	}
	scope := &task{}
	borrow, err := table.NewBorrowScoped(resourceType, 99, scope)
	if err != nil || borrow != h {
		t.Fatalf("borrow = (%d, %v), want reused handle %d", borrow, err, h)
	}
	if err := dtor(context.Background(), rep); err != nil {
		t.Fatal(err)
	}
	if len(destroyed) != 1 || destroyed[0] != 42 {
		t.Fatalf("destroyed representations = %v, want [42]", destroyed)
	}
	if _, dtor, err := table.dropCanonical(resourceType, borrow); err != nil || dtor != nil || scope.numBorrows != 0 {
		t.Fatalf("borrow drop: destructor present=%t, error=%v, remaining loans=%d", dtor != nil, err, scope.numBorrows)
	}
}

func TestDropResourceGuestDestructorTrapPoisonsAndRetainsHandle(t *testing.T) {
	table := newHandleTable()
	table.registerDtor(7, func(context.Context, uint32) error { return errors.New("guest trap") })
	h := table.NewOwn(7, 42)
	in := &Instance{resources: table}
	if err := in.DropResource(context.Background(), "diagnostic:only/type", "resource", h); err == nil {
		t.Fatal("expected destructor trap")
	}
	if !in.poisoned.Load() {
		t.Fatal("guest destructor trap did not poison instance")
	}
	if rep, err := table.Rep(7, h); err != nil || rep != 42 {
		t.Fatalf("handle after trap = (%d, %v), want live rep 42", rep, err)
	}
}

func TestPreparedInterfaceOptionMatchingPreservesOrder(t *testing.T) {
	const alias = "pkg:root/api@0.3.2"
	comp := &binary.Component{
		Imports: []binary.Import{
			{Name: "ignored", ExternType: 0x01},
			{Name: "root", ExternType: 0x05, NameAttributes: binary.NameAttributes{Implements: alias}},
			{Name: "repeat", ExternType: 0x05},
		},
		NestedComponents: []*binary.Component{{Imports: []binary.Import{
			{Name: "repeat", ExternType: 0x05},
			{Name: "nested", ExternType: 0x05},
		}}},
	}
	preparedNames := appendInterfaceImportNames([]string{}, comp)
	want := []string{"root", alias, "repeat", "repeat", "nested", "root", alias}
	for _, names := range [][]string{nil, preparedNames, preparedNames} {
		var visited []string
		recordMatch := func(target string) func(string) bool {
			return func(name string) bool {
				visited = append(visited, name)
				return name == target
			}
		}
		c := newConfig([]Option{WithMatchingInterfaceOptions(recordMatch("nested"), func() []Option {
			return []Option{WithMatchingInterfaceOptions(recordMatch(alias), func() []Option { return nil })}
		})})
		c.applyInterfaceOptions(comp, names)
		if !slices.Equal(visited, want) {
			t.Fatalf("visited %v, want %v", visited, want)
		}
	}
}

func TestCompileCacheCloseIsTerminalAndClearsMetadata(t *testing.T) {
	wasm := []byte{0, 'a', 's', 'm', 0x0d, 0, 1, 0}
	cache, owned, _, err := PrepareCompileCache(wasm)
	if err != nil {
		t.Fatal(err)
	}
	comp, linking, err := cache.getOrDecode(owned)
	if err != nil || comp != cache.preparedComponent || linking == nil || linking.importNames == nil ||
		len(linking.importNames) != 0 || linking.validationErr != nil || !linking.graph || len(cache.byComp) != 0 {
		t.Fatalf("prepared cache lookup = %p, %v; decoded cache has %d keys", comp, err, len(cache.byComp))
	}
	cache.byComp["component"] = comp
	cache.byABI[comp] = map[uint32]*boundExportABI{0: {}}
	cache.byPlan[comp] = &graphPlan{}
	if err := cache.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !cache.closed || len(cache.byComp) != 0 || len(cache.byABI) != 0 || len(cache.byPlan) != 0 {
		t.Fatalf("closed cache retained metadata: closed=%v comp=%d abi=%d plan=%d", cache.closed, len(cache.byComp), len(cache.byABI), len(cache.byPlan))
	}
	if cache.preparedComponent != nil || cache.preparedBytes != nil || cache.preparedLinking != nil {
		t.Fatal("closed cache retained the prepared component")
	}
	if _, _, err := cache.getOrDecode(nil); !errors.Is(err, errCompileCacheClosed) {
		t.Fatalf("getOrDecode after Close = %v, want closed error", err)
	}
	if err := cache.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestPreparedLinkingPreservesHostValidationOrder(t *testing.T) {
	wasm := []byte{
		0, 'a', 's', 'm', 0x0d, 0, 1, 0,
		7, 5, 1, 0x40, 0, 1, 0,
		10, 6, 1, 0, 1, 'f', 1, 0,
		9, 3, 0, 0, 0,
	}
	cache, owned, _, err := PrepareCompileCache(wasm)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	defer cache.Close(ctx)
	_, linking, err := cache.getOrDecode(owned)
	if err != nil || linking == nil || linking.validationErr != nil || !linking.graph {
		t.Fatalf("prepared linking = %+v, %v", linking, err)
	}
	inst, err := Instantiate(ctx, nil, owned, WithPreparedCompileCache(cache), WithStrictHostImports())
	if inst != nil || err == nil || err.Error() != missingHostImport("f", "").Error() {
		t.Fatalf("strict unresolved host import: instance=%v, err=%v", inst, err)
	}
}

func TestCompileCacheCloseRejectsInProgressGraphPlan(t *testing.T) {
	cache := NewCompileCache()
	comp := &binary.Component{}
	_, err := cache.graphPlanFor(comp, func() (*graphPlan, error) {
		if !cache.stateMu.TryLock() {
			t.Fatal("graph plan construction holds the cache state lock")
		}
		cache.stateMu.Unlock()
		if err := cache.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		return &graphPlan{}, nil
	})
	if !errors.Is(err, errCompileCacheClosed) {
		t.Fatalf("publish graph plan after closing cache = %v, want closed cache error", err)
	}
	if len(cache.byPlan) != 0 {
		t.Fatal("closed cache was repopulated with a graph plan")
	}
}

func TestCompileCacheCloseCannotRaceMetadataRepopulation(t *testing.T) {
	cache := NewCompileCache()
	comp := &binary.Component{}
	start := make(chan struct{})
	done := make(chan struct{}, 32)
	for i := range 32 {
		go func(idx int) {
			<-start
			cache.abiFor(comp, uint32(idx), func() *boundExportABI { return &boundExportABI{} })
			done <- struct{}{}
		}(i)
	}
	close(start)
	if err := cache.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 32 {
		<-done
	}
	if len(cache.byABI) != 0 {
		t.Fatalf("closed cache was repopulated with %d ABI entries", len(cache.byABI))
	}
}

type countingCompiler struct {
	api.Runtime
	compile       func(context.Context) (api.CompiledModule, error)
	observeSource func([]byte, bool)
	makeInstance  func(api.CompiledModule) (api.Module, error)
}

func (r countingCompiler) CompileModule(ctx context.Context, source []byte, owned bool) (api.CompiledModule, error) {
	if r.observeSource != nil {
		r.observeSource(source, owned)
	}
	return r.compile(ctx)
}

func (r countingCompiler) InstantiateModule(_ context.Context, mod api.CompiledModule, _ api.ModuleConfig) (api.Module, error) {
	return r.makeInstance(mod)
}

type cacheTestModule struct{}

func (*cacheTestModule) Close(context.Context) error           { return nil }
func (*cacheTestModule) FunctionImports() []api.CoreFuncImport { return nil }

func TestPreparedDirectComponentReusesCodeAndInitializesHostState(t *testing.T) {
	// A single core module exporting "run", lifted without additional options.
	wasm := []byte{
		0, 'a', 's', 'm', 0x0d, 0, 1, 0,
		1, 36, 0, 'a', 's', 'm', 1, 0, 0, 0,
		1, 5, 1, 0x60, 0, 1, 0x7f, 3, 2, 1, 0, 7, 7, 1, 3, 'r', 'u', 'n', 0, 0,
		10, 6, 1, 4, 0, 0x41, 7, 0x0b,
		2, 4, 1, 0, 0, 0,
		7, 5, 1, 0x40, 0, 0, 0x79,
		6, 9, 1, 0, 0, 1, 0, 3, 'r', 'u', 'n',
		8, 6, 1, 0, 0, 0, 0, 0,
		11, 9, 1, 0, 3, 'r', 'u', 'n', 1, 0, 0,
	}
	ctx := context.Background()
	cache, owned, comp, err := PrepareCompileCache(wasm)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close(ctx)
	if needsGraphPath(comp) || needsImportPath(comp) {
		t.Fatal("fixture did not select the direct instantiation path")
	}
	compiled := &cacheTestModule{}
	var compiles, instances, closes int
	r := countingCompiler{
		compile: func(context.Context) (api.CompiledModule, error) {
			compiles++
			return compiled, nil
		},
		makeInstance: func(mod api.CompiledModule) (api.Module, error) {
			if mod != compiled {
				t.Fatal("instantiation did not use the cached module")
			}
			instances++
			return &testModule{
				funcs: map[string]api.Function{"run": &testFunction{
					def: testFuncDef{results: []api.ValueType{api.ValueTypeI32}},
					call: func(_ context.Context, stack []uint64) error {
						stack[0] = 7
						return nil
					},
				}},
				close: func() { closes++ },
			}, nil
		},
	}
	type stateKey struct{}
	type sharedKey struct{}
	const resourceTag = 15
	var resources, previousResources *HandleTable
	var previousState *int
	var drops []uint32
	opts := []Option{
		WithPreparedCompileCache(cache),
		WithHostState(sharedKey{}, "shared"),
		WithHostStateFactory(stateKey{}, func() any { return new(int) }),
		WithResourcesHook(func(table *HandleTable) { resources = table }),
		WithHostResourceDtor(resourceTag, func(_ context.Context, rep uint32) error {
			drops = append(drops, rep)
			return nil
		}),
	}
	for i := range 2 {
		in, err := Instantiate(ctx, r, owned, opts...)
		if err != nil {
			t.Fatal(err)
		}
		state, ok := in.HostState(stateKey{}).(*int)
		if !ok || state == previousState || in.HostState(sharedKey{}) != "shared" {
			t.Fatal("direct instance did not attach shared and per-instance host state")
		}
		previousState = state
		if resources != in.Resources() || resources == previousResources {
			t.Fatal("resource hook did not receive the direct instance's fresh handle table")
		}
		previousResources = resources
		handle, err := resources.TryNewOwn(resourceTag, uint32(i+1))
		if err != nil {
			t.Fatal(err)
		}
		if err := in.DropResource(ctx, "host", "item", handle); err != nil {
			t.Fatal(err)
		}
		values, err := in.Call(ctx, "run")
		if err != nil || len(values) != 1 || values[0] != uint32(7) {
			t.Fatalf("run returned %v, %v", values, err)
		}
		if err := in.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if compiles != 1 || instances != 2 || closes != 2 {
		t.Fatalf("compile=%d instantiate=%d close=%d, want 1/2/2", compiles, instances, closes)
	}
	if !slices.Equal(drops, []uint32{1, 2}) {
		t.Fatalf("host destructor received %v, want [1 2]", drops)
	}
	func() {
		defer func() {
			if got := recover(); got != "resource hook" {
				t.Fatalf("resource hook panicked with %v, want resource hook", got)
			}
		}()
		_, err := Instantiate(ctx, r, owned, append(opts, WithResourcesHook(func(table *HandleTable) {
			if _, err := table.TryNewOwn(resourceTag, 3); err != nil {
				t.Fatal(err)
			}
			panic("resource hook")
		}))...)
		t.Fatalf("resource hook returned instead of panicking: %v", err)
	}()
	if !slices.Equal(drops, []uint32{1, 2, 3}) || compiles != 1 || instances != 3 || closes != 3 {
		t.Fatalf("hook panic left resources open: drops=%v compile=%d instantiate=%d close=%d", drops, compiles, instances, closes)
	}
}

type cacheWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *cacheWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestCompileCacheSharesCompilationAndRetriesAfterOwnerCancellation(t *testing.T) {
	for _, ownerCancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner-cancelled-%v", ownerCancelled), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			owner, cancelOwner := context.WithCancel(ctx)
			defer cancelOwner()
			cache := NewCompileCache()
			defer cache.Close(ctx)
			mod := new(cacheTestModule)
			var calls atomic.Int32
			started, release := make(chan struct{}), make(chan struct{})
			compiler := countingCompiler{compile: func(call context.Context) (api.CompiledModule, error) {
				if calls.Add(1) == 1 {
					close(started)
					select {
					case <-call.Done():
						return nil, call.Err()
					case <-release:
					}
				}
				return mod, nil
			}}
			ownerResult := make(chan error, 1)
			key := []byte("the same module")
			go func() {
				_, err := cache.getOrCompile(owner, compiler, key)
				ownerResult <- err
			}()
			<-started
			waitCtx := &cacheWaitContext{Context: ctx, waiting: make(chan struct{})}
			waitResult := make(chan error, 1)
			go func() {
				result, err := cache.getOrCompile(waitCtx, compiler, key)
				if err == nil && result.mod != mod {
					err = fmt.Errorf("waiter received %v instead of the compiled module", result.mod)
				}
				waitResult <- err
			}()
			select {
			case <-waitCtx.waiting:
			case <-ctx.Done():
				cancelOwner()
				t.Fatal("second request did not wait for the in-flight compile")
			}
			wantCalls := int32(1)
			var wantOwnerError error
			if ownerCancelled {
				cancelOwner()
				wantOwnerError = context.Canceled
				wantCalls++
			} else {
				close(release)
			}
			if err := <-ownerResult; !errors.Is(err, wantOwnerError) {
				t.Fatalf("owner returned %v, want %v", err, wantOwnerError)
			}
			if err := <-waitResult; err != nil {
				t.Fatal(err)
			}
			if got := calls.Load(); got != wantCalls {
				t.Fatalf("compiled %d times, want %d", got, wantCalls)
			}
		})
	}
}

func TestCompileCacheSharesExactBytesAmongSameSizeModules(t *testing.T) {
	ctx := context.Background()
	cache := NewCompileCache()
	defer cache.Close(ctx)

	var calls int
	var compiledSource []byte
	compiler := countingCompiler{compile: func(context.Context) (api.CompiledModule, error) {
		calls++
		if calls == 2 {
			return nil, context.Canceled
		}
		return &cacheTestModule{}, nil
	}, observeSource: func(source []byte, owned bool) {
		if !owned {
			t.Error("compiler did not receive an owned source")
		}
		compiledSource = source
	}}
	sourceA := []byte("first")
	sourceB := []byte("other")
	entryA, err := cache.getOrCompile(ctx, compiler, sourceA)
	if err != nil {
		t.Fatal(err)
	}
	copy(sourceA, sourceB)
	if string(compiledSource) != "first" || &compiledSource[0] != &entryA.source[0] {
		t.Fatalf("compiler and cache did not share an independent snapshot: %q", compiledSource)
	}
	if _, err := cache.getOrCompile(ctx, compiler, sourceB); !errors.Is(err, context.Canceled) {
		t.Fatalf("second compile error = %v, want context.Canceled", err)
	}
	entryB, err := cache.getOrCompile(ctx, compiler, sourceB)
	if err != nil || entryB == entryA {
		t.Fatalf("second module reused first = %v, error = %v", entryB == entryA, err)
	}
	for _, fixture := range []struct {
		source string
		entry  *compileEntry
	}{
		{"first", entryA},
		{"other", entryB},
	} {
		hit, err := cache.getOrCompile(ctx, compiler, []byte(fixture.source))
		if err != nil || hit != fixture.entry {
			t.Fatalf("cache lookup for %q reused its entry = %v, error = %v", fixture.source, hit == fixture.entry, err)
		}
	}
	if calls != 3 {
		t.Fatalf("compiled %d times, want 3", calls)
	}
}

func TestHostStateFactoryIsPerConfig(t *testing.T) {
	type state struct{ n int }
	key := struct{}{}
	opt := WithHostStateFactory(key, func() any { return &state{} })
	a := newConfig([]Option{opt}).hostState[key].(*state)
	b := newConfig([]Option{opt}).hostState[key].(*state)
	if a == b {
		t.Fatal("factory returned shared state")
	}
}

func TestOptionsFactoryBuildsCoherentPerInstanceBundle(t *testing.T) {
	type state struct{ resources *handleTable }
	key := struct{}{}
	opt := WithOptionsFactory(func() []Option {
		s := &state{}
		return []Option{
			WithHostState(key, s),
			withResourcesHook(func(resources *handleTable) { s.resources = resources }),
		}
	})
	a := NewHarness([]Option{opt})
	b := NewHarness([]Option{opt})
	sa := a.cfg.hostState[key].(*state)
	sb := b.cfg.hostState[key].(*state)
	if sa == sb || sa.resources == sb.resources || sa.resources != a.resources || sb.resources != b.resources {
		t.Fatal("option factory did not keep fresh state and resource hooks coherent")
	}
}

func TestAsyncLowerAliasUsesNestedExportType(t *testing.T) {
	makeParent := func(async bool) *binary.Component {
		nested := &binary.Component{
			Types:              []binary.Type{{Descriptor: binary.FuncDesc{Async: async}}},
			TypeSpace:          []binary.TypeSpaceEntry{{Kind: binary.TypeSpaceDef, Def: 0}},
			Canons:             []binary.Canon{{Kind: binary.CanonKindLift, TypeIdx: 0}},
			ComponentFuncSpace: []binary.ComponentFuncSpaceEntry{{Kind: binary.ComponentFuncFromCanonLift, Canon: 0}},
			Exports:            []binary.Export{{Name: "f", ExternType: 0x01, ExternIndex: 0}},
		}
		return &binary.Component{
			NestedComponents:       []*binary.Component{nested},
			Instances:              []binary.Instance{{Kind: 0x00, ComponentIdx: 0}},
			ComponentInstanceSpace: []binary.ComponentInstanceSpaceEntry{{Kind: binary.ComponentInstanceFromDefinition, Instance: 0}},
			Aliases:                []binary.AliasDef{{Sort: 0x01, TargetKind: 0x00, InstanceIdx: 0, Name: "f"}},
			ComponentFuncSpace:     []binary.ComponentFuncSpaceEntry{{Kind: binary.ComponentFuncFromAlias, Alias: 0}},
			Canons:                 []binary.Canon{{Kind: binary.CanonKindLower, FuncIdx: 0, Opts: []binary.CanonOpt{{Kind: 0x06}}}},
		}
	}
	if err := validateAsyncCanonOptsAgreeWithTypes(makeParent(false)); err == nil {
		t.Fatal("sync alias accepted by async lower")
	}
	if err := validateAsyncCanonOptsAgreeWithTypes(makeParent(true)); err != nil {
		t.Fatalf("async alias rejected: %v", err)
	}
}

func TestUnavailableDeclaredResourceDestructorFails(t *testing.T) {
	err := resourceDtor(func() api.Function { return nil })(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("error = %v", err)
	}
}

func TestImportedResourceCannotCreateOrExposeRepresentations(t *testing.T) {
	comp := &binary.Component{
		Imports:   []binary.Import{{Name: "host-resource", ExternType: 0x03}},
		TypeSpace: []binary.TypeSpaceEntry{{Kind: binary.TypeSpaceImport, Import: 0}},
	}
	for _, kind := range []byte{0x02, 0x04} {
		_, err := resourceCanonHostFuncGraph(comp, newConfig(nil), &Instance{}, newHandleTable(), "imported", binary.Canon{Kind: kind})
		if err == nil || !strings.Contains(err.Error(), "defined by this component") {
			t.Errorf("foreign resource canon kind %#x: %v", kind, err)
		}
	}
	if _, err := resourceCanonHostFuncGraph(comp, newConfig(nil), &Instance{}, newHandleTable(), "imported", binary.Canon{Kind: 0x03}); err != nil {
		t.Fatalf("imported resources can be dropped: %v", err)
	}
}

type hostResultMemoryProbe struct {
	api.Module
	memoryCalls int
}

func (p *hostResultMemoryProbe) Memory() api.Memory {
	p.memoryCalls++
	return nil
}

func TestFlatHostResultSkipsMemory(t *testing.T) {
	ctx := context.Background()
	probe := &hostResultMemoryProbe{}
	unit := binary.ResultDesc{}
	for _, tc := range []struct {
		typ   binary.TypeDesc
		value abi.Value
		want  uint64
	}{
		{unit, abi.ResultValue{}, 0},
		{unit, abi.ResultValue{IsErr: true}, 1},
		{binary.PrimitiveDesc{Prim: "u32"}, uint32(7), 7},
	} {
		stack := []uint64{999}
		values := []abi.Value{tc.value}
		err := lowerHostResultsPlanned(ctx, 1, tc.typ, false, false, nil, values, stack, probe, nil, -1, abi.Realloc{})
		if err != nil || stack[0] != tc.want {
			t.Fatalf("lower %v = %v, %v, want %v", tc.value, stack[0], err, tc.want)
		}
	}
	if probe.memoryCalls != 0 {
		t.Fatalf("flat results read guest memory %d times", probe.memoryCalls)
	}
	for _, tc := range []struct {
		value abi.Value
		stack []uint64
		want  string
	}{
		{uint32(0), []uint64{0}, "expected ResultValue"},
		{abi.ResultValue{}, nil, "core stack overflow"},
	} {
		err := lowerHostResultsPlanned(ctx, 1, unit, false, false, nil, []abi.Value{tc.value}, tc.stack, probe, nil, -1, abi.Realloc{})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("lower result error = %v, want %q", err, tc.want)
		}
	}
}
