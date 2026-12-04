package component

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/wago-org/component-model/internal/binary"
	"github.com/wago-org/component-model/internal/instance"
)

var errPreparedClosed = errors.New("component: prepared component is closed")

// Prepared owns the binary and compiled code for one component on a Runtime.
// Each invocation instantiates a fresh guest. Close it before closing the
// Runtime.
type Prepared struct {
	runtime   *Runtime
	mu        sync.Mutex
	active    sync.WaitGroup
	closeOnce sync.Once
	wasm      []byte
	decoded   *binary.Component
	cache     *CompileCache
	options   []Option
	closeErr  error
}

// Prepare copies and decodes wasm. The first instantiation compiles the core
// modules, which later instantiations reuse. Options apply to every instance.
// Their callbacks must support concurrent use if needed.
func (r *Runtime) Prepare(ctx context.Context, wasm []byte, opts ...Option) (*Prepared, error) {
	if ctx == nil {
		return nil, fmt.Errorf("component: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var prepared *Prepared
	err := r.service.With(func(Service) error {
		cache, owned, decoded, err := instance.PrepareCompileCache(wasm)
		if err != nil {
			return fmt.Errorf("component: decode: %w", err)
		}
		options := make([]Option, 1, len(opts)+1)
		options[0] = instance.WithPreparedCompileCache(cache)
		prepared = &Prepared{runtime: r, wasm: owned, decoded: decoded, cache: cache, options: append(options, opts...)}
		return nil
	})
	return prepared, err
}

// Imports returns the prepared component's top-level imports in declaration order.
func (p *Prepared) Imports() []Import {
	if decoded := p.decodedComponent(); decoded != nil {
		return componentImports(decoded.Imports)
	}
	return nil
}

// ImportMembers lists an imported instance's members in name order. Use a
// path such as "host#nested" to inspect a nested instance. It returns nil if
// the path does not name an imported instance.
func (p *Prepared) ImportMembers(path string) []ImportMember {
	if decoded := p.decodedComponent(); decoded != nil {
		return componentImportMembers(decoded, path)
	}
	return nil
}

// ExportNames returns the prepared component's top-level export names in
// declaration order. It returns nil after Close.
func (p *Prepared) ExportNames() []string {
	if decoded := p.decodedComponent(); decoded != nil {
		return exportNames(decoded.Exports)
	}
	return nil
}

// InterfaceExports returns a copy of the prepared component's top-level
// interface exports in declaration order.
func (p *Prepared) InterfaceExports() []InterfaceExport {
	if decoded := p.decodedComponent(); decoded != nil {
		return interfaceExports(decoded.Exports)
	}
	return nil
}

func (p *Prepared) decodedComponent() *binary.Component {
	p.mu.Lock()
	decoded := p.decoded
	p.mu.Unlock()
	return decoded
}

// WithInstance runs fn with a fresh instance and closes it before returning.
// Additional options apply after the options supplied to Prepare.
func (p *Prepared) WithInstance(ctx context.Context, fn func(*Instance) error, opts ...Option) error {
	p.mu.Lock()
	if p.cache == nil {
		p.mu.Unlock()
		return errPreparedClosed
	}
	p.active.Add(1)
	p.mu.Unlock()
	defer p.active.Done()
	options := p.options
	if len(opts) > 0 {
		options = append(options[:len(options):len(options)], opts...)
	}
	return p.runtime.WithInstance(ctx, p.wasm, fn, options...)
}

// Call invokes an export in a fresh instance. Use WithInstance when returned
// handles need to remain live while the caller uses them.
func (p *Prepared) Call(ctx context.Context, export string, args ...Value) ([]Value, error) {
	return p.CallWithOptions(ctx, export, args)
}

// CallWithOptions invokes an export in a fresh instance. Additional options
// apply after those supplied to Prepare and affect only this call. Use
// WithInstance when returned handles need to remain live.
func (p *Prepared) CallWithOptions(ctx context.Context, export string, args []Value, opts ...Option) (values []Value, err error) {
	err = p.WithInstance(ctx, func(in *Instance) error {
		values, err = in.Invoke(ctx, export, args...)
		return err
	}, opts...)
	return values, err
}

// Close waits for active calls and releases the compiled code. Call it outside
// a WithInstance callback.
func (p *Prepared) Close() error {
	p.closeOnce.Do(func() {
		p.mu.Lock()
		cache := p.cache
		p.cache = nil
		p.decoded = nil
		p.mu.Unlock()
		if cache != nil {
			p.active.Wait()
			p.closeErr = cache.Close(context.Background())
			p.wasm, p.options, p.runtime = nil, nil, nil
		}
	})
	return p.closeErr
}
