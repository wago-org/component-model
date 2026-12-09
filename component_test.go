package component_test

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	component "github.com/wago-org/component-model"
	"github.com/wago-org/component-model/internal/testfixtures"
	componentregister "github.com/wago-org/component-model/register"
	"github.com/wago-org/wago"
	wagoplugin "github.com/wago-org/wago/plugin"
)

// This fixture is a genuine Component Model binary, not a core Wasm module.
// It exercises nested instance exports and Canonical ABI lift/lower on Wago.
//
//go:embed testdata/adder.wasm
var adderWasm []byte

//go:embed testdata/map.wasm
var mapWasm []byte

//go:embed testdata/fixed_length_list.wasm
var fixedLengthListWasm []byte

//go:embed testdata/deep-component.wasm
var deepComponentWasm []byte

//go:embed testdata/inline-child-exports.wasm
var inlineChildExportsWasm []byte

//go:embed testdata/nested-component-start.wasm
var nestedComponentStartWasm []byte

func TestPreparedImportsMatchBinaryMetadata(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	prepared, err := rt.Compile(ctx, declaredHostEnclosingResource)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	want := []component.Import{{Name: "host", Kind: component.ImportInstance, Implements: "example:host/outer@1.0.0"}}
	standalone, err := component.InspectImports(declaredHostEnclosingResource)
	if err != nil || !reflect.DeepEqual(standalone, want) {
		t.Fatalf("binary imports = (%v, %v), want %v", standalone, err, want)
	}
	got := prepared.Imports()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("prepared imports = %v, want %v", got, want)
	}
	got[0].Name = "changed"
	if again := prepared.Imports(); !reflect.DeepEqual(again, want) {
		t.Fatalf("mutating metadata changed the prepared imports: %v", again)
	}
}

func TestPreparedImportMembers(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	prepared, err := rt.Compile(ctx, declaredHostNestedResource)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	for _, tc := range []struct {
		path string
		want []component.ImportMember
	}{
		{"store", []component.ImportMember{{Name: "item", Kind: component.ImportType}, {Name: "make", Kind: component.ImportFunction}}},
		{"ops", []component.ImportMember{{Name: "nested", Kind: component.ImportInstance}}},
		{"ops#nested", []component.ImportMember{{Name: "check", Kind: component.ImportFunction}, {Name: "item", Kind: component.ImportType}}},
		{"ops#nested#check", nil},
		{"unknown", nil},
	} {
		if got := prepared.ImportMembers(tc.path); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("members of %q = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestPreparedExportsMatchBinaryMetadata(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	prepared, err := rt.Compile(ctx, inlineChildExportsWasm)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	wantNames, err := component.ExportNames(inlineChildExportsWasm)
	if err != nil || len(wantNames) == 0 {
		t.Fatalf("reading fixture export names = %v, %v", wantNames, err)
	}
	names := prepared.Exports()
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("prepared export names = %v, want %v", names, wantNames)
	}
	names[0] = "changed"
	if again := prepared.Exports(); !reflect.DeepEqual(again, wantNames) {
		t.Fatalf("mutating the returned slice changed the prepared names: %v", again)
	}
	want, err := component.InterfaceExports(inlineChildExportsWasm)
	if err != nil || len(want) == 0 {
		t.Fatalf("reading fixture interface exports = %v, %v", want, err)
	}
	got := prepared.InterfaceExports()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("prepared interface exports = %v, want %v", got, want)
	}
	got[0].Name = "changed"
	if again := prepared.InterfaceExports(); !reflect.DeepEqual(again, want) {
		t.Fatalf("mutating the returned slice changed the prepared exports: %v", again)
	}
}

//go:embed testdata/component-start.wasm
var componentStartWasm []byte

func TestComponentStartRunsForEveryPreparedInstance(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	prepared, err := rt.Compile(ctx, componentStartWasm)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	for i := 0; i < 2; i++ {
		err = prepared.WithInstance(ctx, func(in *component.Instance) error {
			results, err := in.Call(ctx, "phase")
			if err != nil {
				return err
			}
			if len(results) != 1 || results[0] != uint32(1) {
				return fmt.Errorf("phase = %v, want [1]", results)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

//go:embed testdata/ordered-component-start.wasm
var orderedComponentStartWasm []byte

//go:embed testdata/nested-start-order.wasm
var nestedStartOrderWasm []byte

func TestComponentStartKeepsInstantiationOrder(t *testing.T) {
	for _, fixture := range []struct {
		name string
		wasm []byte
		want []uint32
	}{
		{"root-start", orderedComponentStartWasm, []uint32{1, 2, 3, 1}},
		{"nested-start", nestedStartOrderWasm, []uint32{1, 3}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			ctx := context.Background()
			rt, err := newComponentRuntime(t, ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rt.Close()
			var phases []uint32
			mark := component.WithHostFunc("mark", "", func(_ context.Context, phase uint32) error {
				phases = append(phases, phase)
				return nil
			})
			err = rt.WithInstance(ctx, fixture.wasm, func(*component.Instance) error {
				if !reflect.DeepEqual(phases, fixture.want) {
					return fmt.Errorf("observed start order %v, want %v", phases, fixture.want)
				}
				return nil
			}, mark)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestComponentStartTrapSkipsLaterInstantiations(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	var phases []uint32
	trap := errors.New("startup failed")
	mark := component.WithHostFunc("mark", "", func(_ context.Context, phase uint32) error {
		phases = append(phases, phase)
		if phase == 2 {
			return trap
		}
		return nil
	})
	called := false
	err = rt.WithInstance(ctx, orderedComponentStartWasm, func(*component.Instance) error {
		called = true
		return nil
	}, mark)
	if called || !errors.Is(err, trap) || !reflect.DeepEqual(phases, []uint32{1, 2}) {
		t.Fatalf("start failure = %v, callback called = %v, phases = %v", err, called, phases)
	}
}

//go:embed testdata/component-start-value.wasm
var componentStartValueWasm []byte

//go:embed testdata/nested-start-value.wasm
var nestedStartValueWasm []byte

func TestComponentStartExportsValue(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	step := component.WithHostFunc("step", "", func(_ context.Context, value uint32) (uint32, error) {
		return value + 1, nil
	})
	err = rt.WithInstance(ctx, componentStartValueWasm, func(in *component.Instance) error {
		value, ok := in.ExportedValue("output")
		if !ok || value != uint32(42) {
			return fmt.Errorf("output = %v, %v, want 42", value, ok)
		}
		return nil
	}, component.WithValue("input", uint32(41)), step)
	if err != nil {
		t.Fatal(err)
	}
}

func TestComponentStartPassesValueToNestedInstance(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	transform := component.WithHostFunc("transform", "", func(_ context.Context, value string) (string, error) {
		return value + " world", nil
	})
	var observed string
	observe := component.WithHostFunc("observe", "", func(_ context.Context, value string) error {
		observed = value
		return nil
	})
	err = rt.WithInstance(ctx, nestedStartValueWasm, func(*component.Instance) error {
		if observed != "hello world" {
			return fmt.Errorf("observed %q, want hello world", observed)
		}
		return nil
	}, component.WithValue("input", "hello"), transform, observe)
	if err != nil {
		t.Fatal(err)
	}
}

//go:embed testdata/component-start-value-alias.wasm
var componentStartValueAliasWasm []byte

//go:embed testdata/component-start-inline-alias.wasm
var componentStartInlineAliasWasm []byte

func TestComponentStartConsumesAliasedValue(t *testing.T) {
	for _, fixture := range []struct {
		name string
		wasm []byte
		want uint32
	}{
		{"child-result", componentStartValueAliasWasm, 42},
		{"nested-inline", componentStartInlineAliasWasm, 41},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			ctx := context.Background()
			rt, err := newComponentRuntime(t, ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rt.Close()
			var observed uint32
			observe := component.WithHostFunc("observe", "", func(_ context.Context, value uint32) error {
				observed = value
				return nil
			})
			increment := component.WithHostFunc("increment", "", func(_ context.Context, value uint32) (uint32, error) {
				return value + 1, nil
			})
			err = rt.WithInstance(ctx, fixture.wasm, func(*component.Instance) error {
				if observed != fixture.want {
					return fmt.Errorf("observed %d, want %d", observed, fixture.want)
				}
				return nil
			}, component.WithValue("input", uint32(41)), increment, observe)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNestedComponentStartCannotBeSkipped(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	called := false
	err = rt.WithInstance(ctx, nestedComponentStartWasm, func(*component.Instance) error {
		called = true
		return nil
	})
	if called || err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("WithInstance called = %v, error = %v, want nested start trap", called, err)
	}
}

func TestInlineInstanceReexportsChildFunction(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, inlineChildExportsWasm, func(in *component.Instance) error {
		paths := []string{
			"api#value",
			"api#child#value",
			"api#child#inner#value",
			"api#group#value",
			"api#proxy#value",
			"api#proxy#again",
			"forwarded",
		}
		sort.Strings(paths)
		names := in.FunctionExports()
		if !reflect.DeepEqual(names, paths) {
			return fmt.Errorf("function exports = %v, want %v", names, paths)
		}
		for _, path := range names {
			got, err := in.Call(ctx, path)
			if err != nil {
				return err
			}
			if !reflect.DeepEqual(got, []component.Value{uint32(42)}) {
				t.Errorf("%s = %v, want [42]", path, got)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedRuntimePassesMapEntriesInOrder(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	entries := []component.Value{
		[]component.Value{"alpha", uint32(1)},
		[]component.Value{"beta", uint32(2)},
		[]component.Value{"alpha", uint32(3)},
	}
	results, err := rt.Call(ctx, mapWasm, "echo", entries)
	if err != nil {
		t.Fatal(err)
	}
	if want := []component.Value{entries}; !reflect.DeepEqual(results, want) {
		t.Fatalf("echo = %#v, want %#v", results, want)
	}
	entries[0].([]component.Value)[0] = strings.Repeat("α", 40000)
	entries[1].([]component.Value)[0] = strings.Repeat("b", 80000)
	results, err = rt.Call(ctx, mapWasm, "echo", entries)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(results, []component.Value{entries}) {
		t.Fatal("echo changed map entries while growing guest memory")
	}
}

func TestEmbeddedRuntimePassesFixedLengthListInline(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	values := []component.Value{uint32(11), uint32(22), uint32(33)}
	results, err := rt.Call(ctx, fixedLengthListWasm, "sum", values)
	if err != nil {
		t.Fatal(err)
	}
	if want := []component.Value{uint32(66)}; !reflect.DeepEqual(results, want) {
		t.Fatalf("sum = %#v, want %#v", results, want)
	}
	if _, err := rt.Call(ctx, fixedLengthListWasm, "sum", values[:2]); err == nil || !strings.Contains(err.Error(), "expected 3 elements") {
		t.Fatalf("short fixed-length list error = %v", err)
	}
}

type registerFunc func(*wago.Registrar) error

func (f registerFunc) Register(reg *wago.Registrar) error { return f(reg) }

func testDefinition(id string) wago.PluginDefinition {
	return wago.PluginDefinition{
		ID:      id,
		Version: "1.0.0",
		Provenance: wago.PluginProvenance{
			Repository: "https://" + id,
			License:    "MIT",
		},
	}
}

func consumerProvider(ref **wagoplugin.Ref[component.Service]) wago.PluginProvider {
	definition := testDefinition("example.com/component-consumer")
	definition.Requires = []wago.PluginRequirement{{ID: component.PluginID, Version: "^0.2.0"}}
	definition.Consumes = []wago.ContractRequirement{{
		ID: component.Contract.ID(), Major: component.Contract.Major(), Mode: wago.ContractRequired,
	}}
	return wago.PluginProvider{
		Definition: definition,
		New: func() wago.Plugin {
			return registerFunc(func(reg *wago.Registrar) error {
				var err error
				*ref, err = wagoplugin.Require(reg, component.Contract)
				return err
			})
		},
	}
}

func pluginSet(t testing.TB, providers []wago.PluginProvider, config json.RawMessage) wago.PluginSet {
	t.Helper()
	set := wago.PluginSet{Providers: providers}
	for _, provider := range providers {
		digest, err := wago.DefinitionDigest(provider.Definition)
		if err != nil {
			t.Fatal(err)
		}
		selection := wago.PluginSelection{
			ID: provider.Definition.ID, DefinitionDigest: digest, Direct: true,
			Dependencies: map[string]string{},
		}
		for _, requirement := range provider.Definition.Requires {
			selection.Dependencies[requirement.ID] = requirement.Version
		}
		if provider.Definition.ID == component.PluginID {
			selection.Config = append(json.RawMessage(nil), config...)
			for _, request := range provider.Definition.Authorities {
				selection.Grants = append(selection.Grants, wago.AuthorityGrant{Name: request.Name, Scope: request.Scope})
			}
		}
		for _, requirement := range provider.Definition.Consumes {
			var owners []string
			for _, candidate := range providers {
				for _, provided := range candidate.Definition.Provides {
					if provided.ID == requirement.ID && provided.Major == requirement.Major {
						owners = append(owners, candidate.Definition.ID)
					}
				}
			}
			sort.Strings(owners)
			selection.Contracts = append(selection.Contracts, wago.ContractBinding{
				ID: requirement.ID, Major: requirement.Major, Providers: owners,
			})
		}
		set.Selections = append(set.Selections, selection)
	}
	return set
}

type testCoreLimits struct {
	Instances   uint32
	MemoryBytes uint64
}

func loadService(t testing.TB, config json.RawMessage) (*wago.Runtime, *wagoplugin.Ref[component.Service]) {
	return loadServiceWithLimits(t, config, testCoreLimits{})
}

func loadServiceWithLimits(t testing.TB, config json.RawMessage, limits testCoreLimits) (*wago.Runtime, *wagoplugin.Ref[component.Service]) {
	t.Helper()
	var ref *wagoplugin.Ref[component.Service]
	provider := component.Provider()
	for i := range provider.Definition.Authorities {
		request := &provider.Definition.Authorities[i]
		if request.Name != wago.AuthorityCoreInstanceInstantiate {
			continue
		}
		if limits.Instances != 0 {
			request.Scope.MaxInstances = limits.Instances
		}
		if limits.MemoryBytes != 0 {
			request.Scope.MaxMemoryBytes = limits.MemoryBytes
		}
	}
	providers := []wago.PluginProvider{provider, consumerProvider(&ref)}
	rt := wago.NewRuntime()
	if err := rt.LoadPlugins(context.Background(), pluginSet(t, providers, config)); err != nil {
		_ = rt.Close()
		t.Fatal(err)
	}
	return rt, ref
}

func TestPluginExecutesComponentInsideContractLease(t *testing.T) {
	rt, ref := loadService(t, nil)
	defer rt.Close()

	var escaped *component.Instance
	err := ref.With(func(service component.Service) error {
		return service.WithInstance(context.Background(), adderWasm, func(in *component.Instance) error {
			escaped = in
			got, err := in.CallExport(context.Background(), "component:adder/calc", "add", uint32(2), uint32(3))
			if err != nil {
				return err
			}
			if len(got) != 1 || got[0] != uint32(5) {
				t.Fatalf("add(2, 3) = %#v, want [5]", got)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := escaped.CallExport(context.Background(), "component:adder/calc", "add", uint32(1), uint32(1)); err == nil {
		t.Fatal("component instance escaped its WithInstance callback")
	}
}

func TestPluginClosesRealRustAdapterGraph(t *testing.T) {
	rt, ref := loadService(t, nil)
	defer rt.Close()

	if err := ref.With(func(service component.Service) error {
		return service.WithInstance(context.Background(), testfixtures.RealHello, func(*component.Instance) error { return nil }, component.WithAllowUnboundImports())
	}); err != nil {
		t.Fatalf("close real Rust wasm32-wasip2 adapter graph: %v", err)
	}
}

func TestPluginOperatesWithinNarrowedInstantiationGrant(t *testing.T) {
	var ref *wagoplugin.Ref[component.Service]
	providers := []wago.PluginProvider{component.Provider(), consumerProvider(&ref)}
	set := pluginSet(t, providers, nil)
	for i := range set.Selections {
		if set.Selections[i].ID != component.PluginID {
			continue
		}
		for j := range set.Selections[i].Grants {
			if set.Selections[i].Grants[j].Name == wago.AuthorityCoreInstanceInstantiate {
				set.Selections[i].Grants[j].Scope = wago.AuthorityScope{MaxInstances: 1, MaxMemoryBytes: 4 << 30}
			}
		}
	}
	rt := wago.NewRuntime()
	defer rt.Close()
	if err := rt.LoadPlugins(context.Background(), set); err != nil {
		t.Fatal(err)
	}
	if err := ref.With(func(service component.Service) error {
		return service.WithInstance(context.Background(), adderWasm, func(in *component.Instance) error {
			_, err := in.CallExport(context.Background(), "component:adder/calc", "add", uint32(1), uint32(2))
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPluginCompileCache(t *testing.T) {
	rt, ref := loadService(t, nil)
	cache := component.NewCompileCache()
	defer rt.Close()
	defer cache.Close(context.Background())

	for i := 0; i < 2; i++ {
		err := ref.With(func(service component.Service) error {
			return service.WithInstance(context.Background(), adderWasm, func(in *component.Instance) error {
				got, err := in.CallExport(context.Background(), "component:adder/calc", "add", uint32(10), uint32(20))
				if err != nil {
					return err
				}
				if len(got) != 1 || got[0] != uint32(30) {
					t.Fatalf("call #%d = %#v, want [30]", i, got)
				}
				return nil
			}, component.WithCompileCache(cache))
		})
		if err != nil {
			t.Fatalf("call #%d: %v", i, err)
		}
	}
}

func TestPluginShutdownWaitsForComponentCallbackAndRevokesContract(t *testing.T) {
	rt, ref := loadService(t, nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	callDone := make(chan error, 1)
	go func() {
		callDone <- ref.With(func(service component.Service) error {
			return service.WithInstance(context.Background(), adderWasm, func(*component.Instance) error {
				close(entered)
				<-release
				return nil
			})
		})
	}()
	<-entered
	closeDone := make(chan error, 1)
	go func() { closeDone <- rt.CloseContext(context.Background()) }()
	select {
	case err := <-closeDone:
		t.Fatalf("runtime closed before callback returned: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-callDone; err != nil {
		t.Fatal(err)
	}
	if err := <-closeDone; err != nil {
		t.Fatal(err)
	}
	if err := ref.With(func(component.Service) error { return nil }); !errors.Is(err, wago.ErrPermissionDenied) {
		t.Fatalf("contract after close = %v, want permission denied", err)
	}
}

func TestPluginRejectsMissingAuthorityAndStrictConfig(t *testing.T) {
	providers := []wago.PluginProvider{component.Provider()}
	set := pluginSet(t, providers, nil)
	set.Selections[0].Grants = set.Selections[0].Grants[:2]
	rt := wago.NewRuntime()
	defer rt.Close()
	if err := rt.LoadPlugins(context.Background(), set); !errors.Is(err, wago.ErrPermissionDenied) {
		t.Fatalf("missing authority = %v, want permission denied", err)
	}

	for _, config := range []json.RawMessage{
		json.RawMessage(`{"unknown":true}`),
		json.RawMessage(`null`),
		json.RawMessage(`{} {}`),
	} {
		set := pluginSet(t, providers, config)
		if err := wago.ValidatePluginSet(set); err == nil {
			t.Fatalf("accepted invalid config %s", config)
		}
	}
}

func TestConsumerGraphRequiresPackageAndExactContractBinding(t *testing.T) {
	var ref *wagoplugin.Ref[component.Service]
	consumer := consumerProvider(&ref)
	if err := wago.ValidatePluginSet(pluginSet(t, []wago.PluginProvider{consumer}, nil)); err == nil {
		t.Fatal("accepted component consumer without its package and contract provider")
	}

	providers := []wago.PluginProvider{component.Provider(), consumer}
	set := pluginSet(t, providers, nil)
	for i := range set.Selections {
		if set.Selections[i].ID == consumer.Definition.ID {
			set.Selections[i].Contracts = nil
		}
	}
	if err := wago.ValidatePluginSet(set); err == nil {
		t.Fatal("accepted component consumer without its reviewed contract binding")
	}

	incompatible := consumerProvider(&ref)
	incompatible.Definition.Requires[0].Version = ">=1.0.0"
	if err := wago.ValidatePluginSet(pluginSet(t, []wago.PluginProvider{component.Provider(), incompatible}, nil)); err == nil {
		t.Fatal("accepted component provider outside the consumer's version range")
	}
}

func TestDefinitionUsesExactAuthoritiesAndVersionedContract(t *testing.T) {
	definition := component.Definition()
	if definition.ID != "github.com/wago-org/component-model" {
		t.Fatalf("plugin ID = %q", definition.ID)
	}
	if got, want := definition.Provides, []wago.ContractSpec{component.Contract.Spec()}; len(got) != len(want) || got[0] != want[0] {
		t.Fatalf("provided contracts = %#v, want %#v", got, want)
	}
	wantAuthorities := []wago.Authority{
		wago.AuthorityCoreModuleCompile,
		wago.AuthorityCoreInstanceInstantiate,
		wago.AuthorityCoreFuncRefCreate,
		wago.AuthorityHostCallerIdentify,
	}
	if len(definition.Authorities) != len(wantAuthorities) {
		t.Fatalf("authorities = %#v", definition.Authorities)
	}
	for i, want := range wantAuthorities {
		if got := definition.Authorities[i]; got.Name != want || got.Mode != wago.AuthorityRequired {
			t.Fatalf("authority[%d] = %#v, want required %q", i, got, want)
		}
	}
	scope := definition.Authorities[1].Scope
	if scope.MaxInstances != 64 || scope.MaxMemoryBytes != 20<<30 {
		t.Fatalf("core instantiation scope = %#v, want 64 instances and 20 GiB", scope)
	}
}

func TestManifestMetadataMatchesProviderDefinition(t *testing.T) {
	raw, err := os.ReadFile("wago.json")
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Schema  string `json:"$schema"`
		Package struct {
			Module      string            `json:"module"`
			Version     string            `json:"version"`
			Name        string            `json:"name"`
			Description string            `json:"description"`
			Stability   wago.Stability    `json:"stability"`
			License     string            `json:"license"`
			Repository  string            `json:"repository"`
			Homepage    string            `json:"homepage"`
			Engines     map[string]string `json:"engines"`
			Authors     []struct {
				Name string `json:"name"`
			} `json:"authors"`
		} `json:"package"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Schema != "https://wago.sh/v1/schema.json" {
		t.Fatalf("manifest schema = %q", manifest.Schema)
	}
	definition := component.Definition()
	pkg := manifest.Package
	if pkg.Module != definition.ID || pkg.Version != definition.Version || pkg.Name != definition.Name ||
		pkg.Description != definition.Description || pkg.Stability != definition.Stability ||
		pkg.License != definition.Provenance.License || pkg.Repository != definition.Provenance.Repository ||
		pkg.Homepage != definition.Provenance.Homepage || len(pkg.Authors) != len(definition.Provenance.Authors) ||
		len(pkg.Authors) != 1 || pkg.Authors[0].Name != definition.Provenance.Authors[0] ||
		pkg.Engines["wago"] != definition.Compatibility.Engines["wago"] {
		t.Fatalf("manifest package metadata does not match provider definition: package=%#v definition=%#v", pkg, definition)
	}
	providers := componentregister.Providers()
	want, err := wago.EncodeProviderCatalog("github.com/wago-org/component-model/register", providers)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(wago.ProviderCatalogFile)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s is stale; run wago plugin catalog", wago.ProviderCatalogFile)
	}
	if _, err := wago.DecodeProviderCatalog(got); err != nil {
		t.Fatalf("%s: %v", wago.ProviderCatalogFile, err)
	}
}

func TestEmbeddedRuntimeCallsComponent(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	got, err := rt.Call(ctx, adderWasm, "component:adder/calc#add", uint32(2), uint32(3))
	if err != nil || !reflect.DeepEqual(got, []component.Value{uint32(5)}) {
		t.Fatalf("Call = %v, %v", got, err)
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Call(ctx, adderWasm, "component:adder/calc#add", uint32(2), uint32(3)); err == nil {
		t.Fatal("call succeeded after Close")
	}
}

func TestPreparedComponentCallsCopiedBinary(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	wasm := append([]byte(nil), adderWasm...)
	prepared, err := rt.Compile(ctx, wasm)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()
	clear(wasm)
	for _, x := range []uint32{2, 9} {
		got, err := prepared.Call(ctx, "component:adder/calc#add", x, uint32(3))
		if err != nil || !reflect.DeepEqual(got, []component.Value{x + 3}) {
			t.Fatalf("Call = %v, %v", got, err)
		}
	}
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}
	if err := prepared.WithInstance(ctx, func(*component.Instance) error {
		t.Error("called back after Close")
		return nil
	}); err == nil {
		t.Fatal("WithInstance succeeded after Close")
	}
	if _, err := rt.Compile(ctx, wasm); err == nil {
		t.Fatal("Prepare accepted an invalid component header")
	}
	invalidTypeSection := append(append([]byte(nil), adderWasm[:8]...), 7, 1, 1)
	if _, err := rt.Compile(ctx, invalidTypeSection); err == nil {
		t.Fatal("Prepare accepted a component with a truncated type declaration")
	}
}

func TestEmbeddedRuntimeRejectsForeignCompiledCacheEntries(t *testing.T) {
	ctx := context.Background()
	first, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	cache := component.NewCompileCache()
	defer cache.Close(ctx)
	instantiate := func(*component.Instance) error { return nil }
	options := component.WithCompileCache(cache)
	if err := first.WithInstance(ctx, adderWasm, instantiate, options); err != nil {
		t.Fatal(err)
	}
	if err := second.WithInstance(ctx, adderWasm, instantiate, options); err == nil || !strings.Contains(err.Error(), "compiled module belongs to another runtime") {
		t.Fatalf("foreign compiled cache entry = %v", err)
	}
}

func TestEmbeddedRuntimeInstantiatesDeepComponent(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	got, err := rt.Call(ctx, deepComponentWasm, "get")
	if err != nil || !reflect.DeepEqual(got, []component.Value{uint32(42)}) {
		t.Fatalf("deep component returned %v, %v, want [42]", got, err)
	}
}

func TestGraphCompilesAndClosesEachCoreModuleOnce(t *testing.T) {
	ctx := context.Background()
	definition := testDefinition("example.com/module-lifetime")
	definition.Authorities = []wago.AuthorityRequest{
		{Name: wago.AuthorityModuleCompileObserve, Mode: wago.AuthorityRequired, Reason: "record compiled component modules"},
		{Name: wago.AuthorityModuleCloseObserve, Mode: wago.AuthorityRequired, Reason: "record closed component modules"},
	}
	var compiled, closed []wago.ModuleIdentity
	observer := wago.PluginProvider{Definition: definition, New: func() wago.Plugin {
		return registerFunc(func(reg *wago.Registrar) error {
			compiles, err := reg.ModuleCompileObserver()
			if err != nil {
				return err
			}
			if err := compiles.Observe(func(event wago.ModuleCompiledEvent) {
				compiled = append(compiled, event.Module.Identity())
			}); err != nil {
				return err
			}
			closes, err := reg.ModuleCloseObserver()
			if err != nil {
				return err
			}
			return closes.Observe(func(event wago.ModuleCloseEvent) {
				closed = append(closed, event.Module.Identity())
			})
		})
	}}

	var ref *wagoplugin.Ref[component.Service]
	set := pluginSet(t, []wago.PluginProvider{component.Provider(), observer, consumerProvider(&ref)}, nil)
	for i := range set.Selections {
		if set.Selections[i].ID == definition.ID {
			for _, request := range definition.Authorities {
				set.Selections[i].Grants = append(set.Selections[i].Grants, wago.AuthorityGrant{Name: request.Name})
			}
		}
	}
	rt := wago.NewRuntime()
	defer rt.Close()
	if err := rt.LoadPlugins(ctx, set); err != nil {
		t.Fatal(err)
	}
	err := ref.With(func(service component.Service) error {
		return service.WithInstance(ctx, deepComponentWasm, func(in *component.Instance) error {
			got, err := in.Call(ctx, "get")
			if err != nil || !reflect.DeepEqual(got, []component.Value{uint32(42)}) {
				return fmt.Errorf("deep component returned %v, %v, want [42]", got, err)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(compiled) != 1 || !reflect.DeepEqual(compiled, closed) || compiled[0].IsZero() {
		t.Fatalf("compiled %d modules and closed %d, want one matching lifecycle", len(compiled), len(closed))
	}
}

func TestEmbeddedRuntimeAppliesCoreMemoryLimit(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx, component.WithMaxMemory(1))
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, mapWasm, func(*component.Instance) error {
		t.Fatal("instantiated a component beyond the core memory limit")
		return nil
	})
	if !errors.Is(err, wago.ErrPermissionDenied) {
		t.Fatalf("memory limit error = %v, want permission denied", err)
	}
}

//go:embed testdata/forward-import-group.wasm
var forwardImportGroupWasm []byte

func TestForwardImportGroupDoesNotUseCoreInstanceSlot(t *testing.T) {
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx, component.WithMaxInstances(2))
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, forwardImportGroupWasm, func(in *component.Instance) error {
		out, err := in.Call(ctx, "run")
		if err != nil {
			return err
		}
		if len(out) != 1 || out[0] != uint32(42) {
			return fmt.Errorf("forwarded result = %v, want 42", out)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

//go:embed testdata/forward-mixed-import-group.wasm
var forwardMixedImportGroupWasm []byte

//go:embed testdata/forward-mixed-import-group-portable.wasm
var forwardMixedImportGroupPortableWasm []byte

func TestForwardMixedImportGroupSharesCoreObjects(t *testing.T) {
	checkForwardMixedImportGroup(t, forwardMixedImportGroupPortableWasm)
}

func TestForwardMixedImportGroupSharesExceptionTag(t *testing.T) {
	if !wago.SupportedFeatures().IsEnabled(wago.CoreFeatureExceptionHandling) {
		t.Skip("the core runtime does not support exception tags on this target")
	}
	checkForwardMixedImportGroup(t, forwardMixedImportGroupWasm)
}

func checkForwardMixedImportGroup(t *testing.T, wasm []byte) {
	t.Helper()
	ctx := context.Background()
	rt, err := newComponentRuntime(t, ctx, component.WithMaxInstances(2))
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, wasm, func(in *component.Instance) error {
		for _, check := range []struct {
			name string
			want uint32
		}{{"run", 11}, {"read", 16}} {
			out, err := in.Call(ctx, check.name)
			if err != nil {
				return err
			}
			if len(out) != 1 || out[0] != check.want {
				return fmt.Errorf("%s = %v, want %d", check.name, out, check.want)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
