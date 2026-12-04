package instance

import (
	"fmt"
	"slices"

	"github.com/wago-org/component-model/internal/abi"
	"github.com/wago-org/component-model/internal/binary"
)

type typedHostSignature struct {
	params []string
	result string // empty for procedures
}

func WithTypedDeclaredImport(iface, name string, params []string, result string, fn HostFunc) Option {
	signature := &typedHostSignature{params: params, result: result}
	var option Option = func(c *config) {
		if fn == nil {
			if c.registrationErr == nil {
				c.registrationErr = fmt.Errorf("component/instance: typed host import %q %q has a nil callback", iface, name)
			}
			return
		}
		c.registerImport(iface, name, &hostImport{fn: fn, declared: true, typed: signature})
	}
	if slices.Contains(params, "list<u8>") {
		return WithByteListArguments(option)
	}
	return option
}

// bindTypedSignature acts on the linker-owned copy, since an import may be
// lowered both ways and a registration can be shared by concurrent instances.
func (hi *hostImport) bindTypedSignature(fd binary.FuncDesc, resolve abi.Resolver, async bool) error {
	sig := hi.typed
	if sig == nil {
		return nil
	}
	if len(fd.Params) != len(sig.params) {
		if len(sig.params) == 1 {
			return fmt.Errorf("typed host callback takes 1 parameter, component declares %d", len(fd.Params))
		}
		return fmt.Errorf("typed host callback takes %d parameters, component declares %d", len(sig.params), len(fd.Params))
	}
	for index, param := range sig.params {
		if err := matchTypedHostValue(&fd.Params[index].Type, resolve, param); err != nil {
			return fmt.Errorf("parameter %q: %w", fd.Params[index].Name, err)
		}
	}
	results := funcResultTypeRefs(fd)
	if sig.result == "" {
		if len(results) != 0 {
			return fmt.Errorf("typed host callback returns no results, component declares %d", len(results))
		}
	} else if len(results) != 1 {
		return fmt.Errorf("typed host callback returns 1 result, component declares %d", len(results))
	} else if err := matchTypedHostValue(&results[0], resolve, sig.result); err != nil {
		return fmt.Errorf("result: %w", err)
	}
	if async {
		hi.asyncFn = hi.fn.Async()
	}
	return nil
}

func matchTypedHostValue(ref *binary.TypeRef, resolve abi.Resolver, expected string) error {
	typ, err := resolveTypeRef(ref, resolve)
	if err != nil {
		return err
	}
	if primitive, ok := typ.(binary.PrimitiveDesc); ok && primitive.Prim == expected {
		return nil
	}
	if expected == "list<u8>" && abi.IsByteList(typ, resolve) {
		return nil
	}
	return fmt.Errorf("typed host callback uses %s, component declares %s", expected, typ.Kind())
}
