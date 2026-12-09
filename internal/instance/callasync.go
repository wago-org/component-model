package instance

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/wago-org/component-model/internal/abi"
)

// This file implements CallAsync -- a host-side non-blocking counterpart to
// Instance.Call (docs/component-model-callasync-proposal.md). Where Call drives
// the async scheduler to completion on the caller's goroutine, CallAsync returns
// a PendingCall as soon as the export first parks awaiting an *external* import
// completion, and PendingCall.Await resumes driving as those completions arrive.
//
// The only new concurrency is "hop A": an AsyncHostFunc that starts real I/O and
// calls AsyncCall.Resolve later, from another goroutine, after the call returned.
// That off-driver Resolve never touches scheduler state -- it appends an
// asyncCompletion to Instance.mailbox under amu (a pure queue op that races
// nothing) and the single driver (CallAsync's initial pump, or Await) drains and
// applies it on its own goroutine. The instance is single-runnable throughout:
// exactly one goroutine ever drives, external Resolve only enqueues.
//
// The scheduler holds a single outstanding CallAsync for the component graph.

// asyncCompletion is one queued external import completion. cancelled selects
// ResolveCancelled semantics over Resolve.
type asyncCompletion struct {
	ac        *AsyncCall
	results   []abi.Value
	cancelled bool
	work      func() error
}

// queueExternalCompletion is the mailbox post AsyncCall.Resolve routes to while
// a CallAsync is outstanding. Pure append under amu: it never reads or writes
// subtask/sched state, so it is safe from any goroutine and races nothing the
// driver does (the driver reads the mailbox under the same lock). One-shot is
// enforced here, under the lock.
func (p *PendingCall) queueExternalCompletion(c asyncCompletion) error {
	in := p.in
	in.amu.Lock()
	defer in.amu.Unlock()
	if in.pending != p || p.closed {
		return errAsyncCallClosed
	}
	if !c.ac.state.CompareAndSwap(asyncCallOpen, asyncCallResolved) {
		return c.ac.stateError()
	}
	in.mailbox = append(in.mailbox, c)
	if in.acond != nil {
		in.acond.Signal()
	}
	return nil
}

// applyQueued applies one drained completion on the driver goroutine -- the
// exact parked-completion path buildAsyncHostWrapper's guest<->guest onResolve
// uses: applyResolve (or the cancelled resolve), then install the SUBTASK
// pending event so the next drive delivers it. Never reads ac.inCall (the
// driver may differ from the goroutine that ran the host call).
func (in *Instance) applyQueued(ctx context.Context, c asyncCompletion) error {
	st := c.ac.st
	if c.cancelled {
		if !st.cancellationRequested {
			return fmt.Errorf("component/instance: async import: ResolveCancelled without a prior subtask.cancel request")
		}
		st.resolve(subtaskCancelledBeforeReturned, nil)
	} else {
		if st.resolveCfg != nil {
			// Canonical realloc uses the current driver context. Its original
			// native caller may have returned before this completion ran.
			st.resolveCtx = ctx
		}
		if err := st.applyResolve(c.results); err != nil {
			return err
		}
	}
	if si := st.subtaski(); si != 0 {
		installSubtaskEvent(st, si)
	}
	return nil
}

// drainMailbox applies every queued completion, on the caller's (driver)
// goroutine. Returns whether any were applied.
func (in *Instance) drainMailbox(ctx context.Context) (applied bool, err error) {
	in.amu.Lock()
	q := in.mailbox
	in.mailbox = nil
	in.amu.Unlock()
	for _, c := range q {
		if c.work != nil {
			in.sched.enqueue(c.work)
			applied = true
			continue
		}
		if e := in.applyQueued(ctx, c); e != nil {
			return applied, e
		}
		applied = true
	}
	return applied, nil
}

func (p *PendingCall) registerAsyncCall(ac *AsyncCall) context.Context {
	// Publish the owner before invoking the host callback. That owner checks
	// closure when posting, so the invocation need not retain all callbacks.
	ac.pending = p
	return p.ctx
}

// PendingCall is the handle CallAsync returns: one async export invocation in
// flight, suspended awaiting external import completions.
type PendingCall struct {
	// Only the invocation's driver accesses the result consumer state.
	consume             func(HostCall, []abi.Value, func(error))
	consuming, consumed bool
	consumeErr          error

	in              *Instance
	t               *task
	name            string
	done            chan struct{}
	ctx             context.Context
	cancel          context.CancelFunc
	result          []abi.Value
	err             error
	closed          bool         // guarded by in.amu
	lease           bool         // guarded by in.amu; owns Instance.syncCallMu while true
	hostLends       []lentHandle // directly re-exported host borrows, owned by the driver
	driver          bool         // guarded by in.amu; exactly one goroutine may pump this call
	cancelRequested bool         // guarded by in.amu
}

// Done is closed when the call resolves, fails, is cancelled, or the instance
// closes. After it closes, Await returns immediately.
func (p *PendingCall) Done() <-chan struct{} { return p.done }

// CallAsync starts an async export and returns when it first waits for an
// external completion or finishes. Await drives further work as host
// operations complete. An instance allows one outstanding call at a time.
func (in *Instance) CallAsync(ctx context.Context, export string, args ...abi.Value) (*PendingCall, error) {
	return in.callAsync(ctx, export, nil, args...)
}

// InvokeWithResult runs an asynchronous export and invokes consume as soon
// as the guest returns a result, even if guest tasks are still producing data.
// The scheduler continues to run until both the export and consume finish.
// Call complete once, from the scheduler or an I/O goroutine.
func (in *Instance) InvokeWithResult(ctx context.Context, export string, consume func(HostCall, []abi.Value, func(error)), args ...abi.Value) error {
	if consume == nil {
		return errors.New("component/instance: nil result consumer")
	}
	pending, err := in.callAsync(ctx, export, consume, args...)
	if err != nil {
		return err
	}
	_, err = pending.Await(ctx)
	if err != nil && ctx.Err() != nil {
		_ = pending.Cancel(context.WithoutCancel(ctx))
	}
	return err
}

func (in *Instance) callAsync(ctx context.Context, export string, consume func(HostCall, []abi.Value, func(error)), args ...abi.Value) (*PendingCall, error) {
	if in == nil {
		return nil, fmt.Errorf("component/instance: nil instance")
	}
	if ctx == nil {
		return nil, fmt.Errorf("component/instance: CallAsync requires a context")
	}
	if in.closed.Load() {
		return nil, fmt.Errorf("component/instance: instance is closed")
	}
	be, ok := in.exports[export]
	if !ok {
		return nil, fmt.Errorf("component/instance: export %q not found", export)
	}
	return in.callBoundAsync(ctx, be, export, consume, args)
}

func (in *Instance) callBoundAsync(ctx context.Context, be *boundExport, export string, consume func(HostCall, []abi.Value, func(error)), args []abi.Value) (*PendingCall, error) {
	if ctx == nil {
		return nil, fmt.Errorf("component/instance: CallAsync requires a context")
	}
	hostAsync := be.host != nil && be.host.async
	if !be.asyncCallback && !be.stackful && !hostAsync {
		return nil, fmt.Errorf("component/instance: CallAsync %q: export is synchronous", export)
	}
	if be.home != nil {
		in = be.home
	}
	if in.closed.Load() {
		return nil, fmt.Errorf("component/instance: instance is closed")
	}
	if !hostAsync && (be.coreFn == nil || be.asyncCallback && be.callbackFn == nil) {
		return nil, fmt.Errorf("component/instance: CallAsync %q: missing core function", export)
	}
	if be.flattenErr != nil {
		return nil, fmt.Errorf("component/instance: CallAsync %q: %w", export, be.flattenErr)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(args) != len(be.fd.Params) {
		return nil, fmt.Errorf("component/instance: export %q takes %d parameter(s), got %d", export, len(be.fd.Params), len(args))
	}
	if !in.claimAsyncExecution() {
		return nil, fmt.Errorf("component/instance: CallAsync: another call is already executing on this instance")
	}
	if in.poisoned.Load() || !in.mayEnter || hostAsync && !in.mayLeave {
		in.releaseAsyncExecution()
		return nil, fmt.Errorf("component/instance: export %q: cannot enter component instance", export)
	}
	ctx = context.WithValue(ctx, syncCallContextKey{}, &syncCallContext{instance: in, parent: syncCallFrom(ctx)})
	ctx, cancel := context.WithCancel(ctx)
	var t *task
	var start func() error
	if hostAsync {
		t = &task{inst: in, be: be, ctx: ctx, state: taskStarted}
	} else if be.asyncCallback {
		fr := &callbackFrame{}
		t = &fr.t
		tGuest := &fr.gt
		t.inst, t.be, t.gt = in, be, tGuest
		tGuest.t, tGuest.in, tGuest.be = t, in, be
		tGuest.exportName, tGuest.args = export, args
		tGuest.promoted = in.mayBlockSync
		tGuest.ctx = ctx
		start = tGuest.start
	} else {
		t = &task{inst: in, be: be}
		t.st = &stackfulTask{
			t: t, in: in, be: be, ctx: ctx, exportName: export,
			asyncOpts: be.stackfulAsyncOpts, args: args,
		}
		start = t.st.startTask
	}
	p, err := in.startPendingCall(ctx, cancel, t, export)
	if err != nil {
		cancel()
		in.releaseAsyncExecution()
		return nil, err
	}
	p.consume = consume
	if hostAsync {
		start = func() error { return be.host.startAsync(p, args) }
	}
	return in.startAndPump(p, start)
}

func (in *Instance) startPendingCall(ctx context.Context, cancel context.CancelFunc, t *task, export string) (*PendingCall, error) {
	p := &PendingCall{
		in: in, t: t, name: export, done: make(chan struct{}),
		ctx: ctx, cancel: cancel, lease: true, driver: true,
	}
	in.sched.callMu.Lock()
	defer in.sched.callMu.Unlock()
	if in.sched.closing {
		return nil, fmt.Errorf("component/instance: CallAsync: component graph is closing")
	}
	if !in.sched.pending.CompareAndSwap(nil, p) {
		return nil, fmt.Errorf("component/instance: CallAsync: another call is already executing on this component graph")
	}
	in.amu.Lock()
	defer in.amu.Unlock()
	if in.acond == nil {
		in.acond = sync.NewCond(&in.amu)
	}
	in.pending = p
	in.mailbox = nil
	return p, nil
}

func (p *PendingCall) cleanupDriverPanic() {
	if failure := recover(); failure != nil {
		in := p.in
		in.poisoned.Store(true)
		in.finishAsync(p, nil, fmt.Errorf("component/instance: async export %q: %v", p.name, failure))
		in.reapParkedGoroutines()
		in.releasePendingLease(p)
		p.releaseDriver()
		panic(failure)
	}
}

func (in *Instance) startAndPump(p *PendingCall, start func() error) (*PendingCall, error) {
	defer p.cleanupDriverPanic()
	if err := start(); err != nil {
		in.finishAsync(p, nil, err)
		in.reapParkedGoroutines()
		in.releasePendingLease(p)
		return nil, err
	}
	if err := in.pumpPending(p); err != nil {
		p.releaseDriver()
		return nil, err
	}
	in.amu.Lock()
	cancelled := p.cancelRequested && !p.closed
	if !cancelled {
		p.driver = false
	}
	in.amu.Unlock()
	if cancelled {
		in.finishAsync(p, nil, errCallAsyncCancelled)
		in.reapParkedGoroutines()
		in.releasePendingLease(p)
		p.releaseDriver()
		return nil, errCallAsyncCancelled
	}
	return p, nil
}

func (p *PendingCall) claimDriver() error {
	p.in.amu.Lock()
	defer p.in.amu.Unlock()
	if p.closed {
		return nil
	}
	if p.driver {
		return errAsyncDriverActive
	}
	p.driver = true
	return nil
}

func (p *PendingCall) releaseDriver() {
	p.in.amu.Lock()
	p.driver = false
	if p.in.acond != nil {
		p.in.acond.Broadcast()
	}
	p.in.amu.Unlock()
}

func (p *PendingCall) pollExternal() error {
	if err := p.ctx.Err(); err != nil {
		p.in.amu.Lock()
		cancelled := p.cancelRequested
		p.in.amu.Unlock()
		if cancelled {
			return errCallAsyncCancelled
		}
		return err
	}
	_, err := p.in.drainMailbox(p.ctx)
	return err
}

// pumpPending drives the call as far as it will go right now: drive to
// park-or-done, then drain any completions queued during that drive and drive
// again, until the task is done or genuinely parked with an empty mailbox. On
// done/error it closes the handle.
func (in *Instance) pumpPending(p *PendingCall) error {
	ready := p.taskDone
	if p.consume != nil || p.consuming {
		ready = p.consumerReady
	}
	for {
		done, err := in.sched.driveToQuiescence(ready, p.pollExternal)
		if err != nil {
			in.finishAsync(p, nil, err)
			in.reapParkedGoroutines()
			in.releasePendingLease(p)
			return err
		}
		if done {
			if p.consume != nil && p.taskError() == nil && !p.t.cancelled {
				p.startConsumer()
				continue
			}
			if err := p.taskError(); err != nil {
				in.finishAsync(p, nil, err)
				in.reapParkedGoroutines()
				in.releasePendingLease(p)
				return err
			}
			in.finishAsync(p, p.t.result, p.consumeErr)
			if p.consumeErr != nil {
				in.reapParkedGoroutines()
			}
			in.releasePendingLease(p)
			return p.consumeErr
		}
		applied, err := in.drainMailbox(p.ctx)
		if err != nil {
			in.finishAsync(p, nil, err)
			in.reapParkedGoroutines()
			in.releasePendingLease(p)
			return err
		}
		if !applied {
			return nil // parked, waiting for an external completion
		}
	}
}

func (p *PendingCall) consumerReady() bool {
	if p.consume != nil && p.t.state == taskResolved && !p.t.cancelled {
		return true
	}
	return p.taskDone() && (!p.consuming || p.consumed || p.taskError() != nil) || p.consumed && p.consumeErr != nil
}

func (p *PendingCall) startConsumer() {
	consume := p.consume
	p.consume = nil
	p.consuming = true
	call := HostCall{Context: p.ctx, Instance: p.in, pending: p}
	var once sync.Once
	consume(call, p.t.result, func(err error) {
		once.Do(func() {
			_ = call.Post(func() error {
				p.consumed, p.consumeErr = true, err
				return nil
			})
		})
	})
}

func (p *PendingCall) taskDone() bool {
	if p.t.gt != nil {
		return p.t.gt.done && (p.t.state == taskResolved || p.t.gt.err != nil)
	}
	if p.t.st != nil {
		return p.t.st.done && (p.t.state == taskResolved || p.t.st.err != nil)
	}
	return p.t.state == taskResolved
}

func (p *PendingCall) taskError() error {
	if p.t.gt != nil {
		return p.t.gt.err
	}
	if p.t.st != nil {
		return p.t.st.err
	}
	return nil
}

func (p *PendingCall) releaseHostLends() {
	releaseHostExportLends(p.in, p.hostLends)
	p.hostLends = nil
}

// finishAsync records the terminal state once and wakes Await.
func (in *Instance) finishAsync(p *PendingCall, result []abi.Value, err error) {
	in.amu.Lock()
	if !p.closed {
		p.releaseHostLends()
		p.result, p.err, p.closed = result, err, true
		if p.cancel != nil {
			p.cancel()
		}
		close(p.done)
	}
	if in.pending == p {
		in.pending = nil
		in.mailbox = nil
	}
	if in.acond != nil {
		in.acond.Broadcast()
	}
	in.amu.Unlock()
}

func (in *Instance) releasePendingLease(p *PendingCall) {
	in.amu.Lock()
	release := p.lease
	p.lease = false
	in.amu.Unlock()
	if release {
		if in.sched != nil {
			in.sched.pending.CompareAndSwap(p, nil)
		}
		in.releaseAsyncExecution()
	}
}

// Await drives the scheduler as external completions arrive. Cancel the
// CallAsync context to abort the invocation. Cancel a separate Await context
// to stop waiting while leaving the invocation available to a later Await.
// Only one goroutine may drive the call at a time.
func (p *PendingCall) Await(ctx context.Context) ([]abi.Value, error) {
	in := p.in
	select {
	case <-p.done:
		return p.result, p.err
	default:
	}
	if err := p.claimDriver(); err != nil {
		return nil, err
	}
	defer p.releaseDriver()
	defer p.cleanupDriverPanic()

	wake := func() {
		in.amu.Lock()
		in.acond.Broadcast()
		in.amu.Unlock()
	}
	stopInvocationWake := context.AfterFunc(p.ctx, wake)
	defer stopInvocationWake()
	if done := ctx.Done(); done != nil && done != p.ctx.Done() {
		stopWaitWake := context.AfterFunc(ctx, wake)
		defer stopWaitWake()
	}

	for {
		in.amu.Lock()
		for len(in.mailbox) == 0 && !p.closed && !p.cancelRequested && p.ctx.Err() == nil && ctx.Err() == nil {
			in.acond.Wait()
		}
		if p.closed {
			in.amu.Unlock()
			return p.result, p.err
		}
		invocationErr := p.ctx.Err()
		if p.cancelRequested {
			invocationErr = errCallAsyncCancelled
		}
		if invocationErr != nil {
			in.amu.Unlock()
			in.finishAsync(p, nil, invocationErr)
			in.reapParkedGoroutines()
			in.releasePendingLease(p)
			return nil, invocationErr
		}
		if err := ctx.Err(); err != nil {
			in.amu.Unlock()
			return nil, err
		}
		in.amu.Unlock()

		if err := in.pumpPending(p); err != nil {
			return nil, err
		}
		select {
		case <-p.done:
			return p.result, p.err
		default:
		}
	}
}

// Cancel aborts the pending call: it stops driving, reaps any parked guest
// state, and resolves the handle with a cancellation error. This milestone does
// not deliver a graceful Component Model task.cancel to the guest.
func (p *PendingCall) Cancel(ctx context.Context) error {
	in := p.in
	in.amu.Lock()
	if p.closed {
		in.amu.Unlock()
		return nil
	}
	p.cancelRequested = true
	if p.cancel != nil {
		p.cancel()
	}
	becomeDriver := !p.driver
	if becomeDriver {
		p.driver = true
	}
	if in.acond != nil {
		in.acond.Broadcast()
	}
	in.amu.Unlock()
	if becomeDriver {
		in.finishAsync(p, nil, errCallAsyncCancelled)
		in.reapParkedGoroutines()
		in.releasePendingLease(p)
		p.releaseDriver()
		return nil
	}
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var errCallAsyncCancelled = errors.New("component/instance: CallAsync cancelled")
var errAsyncCallClosed = errors.New("component/instance: async call is closed")
var errAsyncDriverActive = errors.New("component/instance: pending async call already has a driver")
