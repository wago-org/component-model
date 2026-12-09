package component

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/wago-org/component-model/internal/binary"
	"github.com/wago-org/component-model/internal/instance"
)

var errComponentClosed = errors.New("component: compiled component is closed")

// Component owns the decoded binary and compiled code for one WebAssembly
// component on a Runtime. Each Call or WithInstance creates a fresh guest
// instance and reuses the compiled code. Close it before closing the Runtime.
type Component struct {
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

// Compile copies and decodes wasm for repeated use on this Runtime. Embedded
// core modules compile on first instantiation and are reused across subsequent
// calls. Options supplied here apply to every instance; their callbacks must
// be safe for concurrent use if the Component is used concurrently.
func (r *Runtime) Compile(ctx context.Context, wasm []byte, opts ...Option) (*Component, error) {
	if r == nil || r.service == nil {
		return nil, fmt.Errorf("component: nil runtime")
	}
	if ctx == nil {
		return nil, fmt.Errorf("component: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var compiled *Component
	err := r.service.With(func(Service) error {
		cache, owned, decoded, err := instance.PrepareCompileCache(wasm)
		if err != nil {
			return fmt.Errorf("component: decode: %w", err)
		}
		options := make([]Option, 1, len(opts)+1)
		options[0] = instance.WithPreparedCompileCache(cache)
		compiled = &Component{
			runtime: r,
			wasm:    owned,
			decoded: decoded,
			cache:   cache,
			options: append(options, opts...),
		}
		return nil
	})
	return compiled, err
}

// Imports returns the component's top-level imports in declaration order.
func (c *Component) Imports() []Import {
	if decoded := c.decodedComponent(); decoded != nil {
		return componentImports(decoded.Imports)
	}
	return nil
}

// ImportMembers lists an imported instance's members in name order. Use a
// path such as "host#nested" to inspect a nested instance. It returns nil if
// the path does not name an imported instance.
func (c *Component) ImportMembers(path string) []ImportMember {
	if decoded := c.decodedComponent(); decoded != nil {
		return componentImportMembers(decoded, path)
	}
	return nil
}

// Exports returns the component's top-level export names in declaration order.
// It returns nil after Close.
func (c *Component) Exports() []string {
	if decoded := c.decodedComponent(); decoded != nil {
		return exportNames(decoded.Exports)
	}
	return nil
}

// InterfaceExports returns a copy of the component's top-level interface
// exports in declaration order.
func (c *Component) InterfaceExports() []InterfaceExport {
	if decoded := c.decodedComponent(); decoded != nil {
		return interfaceExports(decoded.Exports)
	}
	return nil
}

func (c *Component) decodedComponent() *binary.Component {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	decoded := c.decoded
	c.mu.Unlock()
	return decoded
}

// WithInstance runs fn with a fresh instance and closes it before returning.
// Additional options apply after the options supplied to Compile.
func (c *Component) WithInstance(ctx context.Context, fn func(*Instance) error, opts ...Option) error {
	if c == nil {
		return errComponentClosed
	}
	c.mu.Lock()
	if c.cache == nil {
		c.mu.Unlock()
		return errComponentClosed
	}
	c.active.Add(1)
	c.mu.Unlock()
	defer c.active.Done()
	options := c.options
	if len(opts) > 0 {
		options = append(options[:len(options):len(options)], opts...)
	}
	return c.runtime.WithInstance(ctx, c.wasm, fn, options...)
}

// Call invokes a synchronous or asynchronous export in a fresh instance.
// Use "interface#member" for an interface function. Use WithInstance for
// per-call host options, multiple calls on one instance, or returned handles.
func (c *Component) Call(ctx context.Context, export string, args ...Value) (values []Value, err error) {
	err = c.WithInstance(ctx, func(in *Instance) error {
		values, err = in.Call(ctx, export, args...)
		return err
	})
	return values, err
}

// Close waits for active calls and releases the compiled code. Call it outside
// a WithInstance callback.
func (c *Component) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		c.mu.Lock()
		cache := c.cache
		c.cache = nil
		c.decoded = nil
		c.mu.Unlock()
		if cache != nil {
			c.active.Wait()
			c.closeErr = cache.Close(context.Background())
			c.wasm, c.options, c.runtime = nil, nil, nil
		}
	})
	return c.closeErr
}
