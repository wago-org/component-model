package instance

import (
	"context"
	"errors"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
)

// HostCall carries the context and component instance of a host import.
type HostCall struct {
	context.Context
	Instance *Instance
	pending  *PendingCall
}

type InstanceHostFunc func(HostCall, []abi.Value) ([]abi.Value, error)

func newHostCall(ctx context.Context, in *Instance) HostCall {
	if p := in.sched.pending.Load(); p != nil {
		return HostCall{Context: p.ctx, Instance: in, pending: p}
	}
	return HostCall{Context: ctx, Instance: in}
}

var errNoHostScheduler = errors.New("component: external host work requires an active async export")

// Post schedules work on the invocation's scheduler. It can be called from a
// goroutine. Work runs with exclusive access to the guest, or is discarded if
// the invocation ends before it runs.
func (h HostCall) Post(work func() error) error {
	if h.pending == nil {
		return errNoHostScheduler
	}
	if work == nil {
		return errors.New("component: nil scheduler work")
	}
	p := h.pending
	in := p.in
	in.amu.Lock()
	defer in.amu.Unlock()
	if in.pending != p || p.closed {
		return errAsyncCallClosed
	}
	in.mailbox = append(in.mailbox, asyncCompletion{work: work})
	in.acond.Signal()
	return nil
}

// CanPost reports whether the current export permits external completions.
func (h HostCall) CanPost() bool { return h.pending != nil }

// WithDeclaredInstanceImport uses the component's signature for an
// instance-aware host function.
func WithDeclaredInstanceImport(iface, name string, fn InstanceHostFunc) Option {
	return func(c *config) {
		c.registerImport(iface, name, &hostImport{instanceFn: fn, declared: true})
	}
}

func WithInstanceImport(iface, name string, fn InstanceHostFunc, fd binary.FuncDesc, resolve abi.Resolver) Option {
	return func(c *config) {
		c.registerImport(iface, name, &hostImport{instanceFn: fn, customFD: &fd, customResolve: resolve})
	}
}
