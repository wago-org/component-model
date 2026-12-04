package instance

import (
	"context"
	"errors"
	"fmt"

	"github.com/wago-org/component-model/internal/abi"
)

var errGuestCancelledHostFunc = errors.New("component: guest cancelled host function")

// Async adapts an ordinary Go host function to an asynchronous lower. It runs
// inline when the invocation cannot park, or in a goroutine when driven by
// CallAsync. The function must honor context cancellation and may be invoked
// concurrently. Guest cancellation completes after the function returns.
func (fn HostFunc) Async() AsyncHostFunc {
	if fn == nil {
		return nil
	}
	return func(ctx context.Context, args []abi.Value, call *AsyncCall) error {
		if !call.CanDefer() {
			results, err := fn(ctx, args)
			if err != nil {
				return err
			}
			return call.Resolve(results)
		}
		workCtx, cancel := context.WithCancelCause(ctx)
		call.OnCancel(func() { cancel(errGuestCancelledHostFunc) })
		go func() {
			defer cancel(nil)
			results, err := runAsyncHostFunc(workCtx, fn, args)
			switch {
			case context.Cause(workCtx) == errGuestCancelledHostFunc:
				_ = call.ResolveCancelled()
			case workCtx.Err() != nil:
				// The caller ended the whole invocation. Only subtask.cancel
				// can produce a Component Model cancellation completion.
			case err != nil:
				_ = call.HostCall(ctx).Post(func() error { return err })
			default:
				_ = call.Resolve(results)
			}
		}()
		return nil
	}
}

func runAsyncHostFunc(ctx context.Context, fn HostFunc, args []abi.Value) (results []abi.Value, err error) {
	defer func() {
		if value := recover(); value != nil {
			if cause, ok := value.(error); ok {
				err = fmt.Errorf("component: async host function panicked: %w", cause)
			} else {
				err = fmt.Errorf("component: async host function panicked: %v", value)
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return fn(ctx, args)
}
