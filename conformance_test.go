package component_test

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	component "github.com/wago-org/component-model"
	"github.com/wago-org/component-model/internal/binary"
)

//go:embed testdata/conformance/manifest.json testdata/conformance/xfail.json testdata/conformance/xfail_windows.json testdata/conformance/generated/*.wasm testdata/conformance/wasmtime/manifest.json testdata/conformance/wasmtime/xfail.json testdata/conformance/wasmtime/xfail_windows.json testdata/conformance/wasmtime/generated/*.wasm
var conformanceFixtures embed.FS

type conformanceManifest struct {
	Revision string            `json:"revision"`
	Files    []conformanceFile `json:"files"`
}

type conformanceFile struct {
	Source string            `json:"source"`
	Cases  []conformanceCase `json:"cases"`
}

type conformanceCase struct {
	ID              string              `json:"id"`
	Line            int                 `json:"line"`
	Kind            string              `json:"kind"`
	Wasm            string              `json:"wasm"`
	Message         string              `json:"message"`
	GenerationError string              `json:"generation_error"`
	Registrations   map[string]string   `json:"registrations"`
	Actions         []conformanceAction `json:"actions"`
}

type conformanceAction struct {
	Line            int                `json:"line"`
	Kind            string             `json:"kind"`
	Export          string             `json:"export"`
	Args            []conformanceValue `json:"args"`
	Results         []conformanceValue `json:"results"`
	Message         string             `json:"message"`
	GenerationError string             `json:"generation_error"`
}

type conformanceValue struct {
	Kind  string          `json:"kind"`
	Value json.RawMessage `json:"value"`
}

type conformanceRecordField struct {
	Name  string           `json:"name"`
	Value conformanceValue `json:"value"`
}

type conformanceVariant struct {
	Case    string            `json:"case"`
	Payload *conformanceValue `json:"payload"`
}

type conformanceResult struct {
	IsErr   bool              `json:"is_err"`
	Payload *conformanceValue `json:"payload"`
}

func TestOfficialComponentModelSynchronousConformance(t *testing.T) {
	runComponentModelConformance(t, "testdata/conformance", func(source string) bool {
		return !strings.HasPrefix(source, "async/")
	})
}

func TestComponentModelConformanceCorpusIsComplete(t *testing.T) {
	official := readConformanceManifest(t, "testdata/conformance/manifest.json")
	wasmtime := readConformanceManifest(t, "testdata/conformance/wasmtime/manifest.json")
	assertConformanceCorpusCount(t, "official", official, 62, 892, 524)
	assertConformanceCorpusCount(t, "wasmtime", wasmtime, 79, 447, 346)
}

func assertConformanceCorpusCount(t *testing.T, name string, manifest conformanceManifest, wantFiles, wantCases, wantActions int) {
	t.Helper()
	var cases, actions int
	for _, file := range manifest.Files {
		cases += len(file.Cases)
		for _, testCase := range file.Cases {
			actions += len(testCase.Actions)
		}
	}
	if len(manifest.Files) != wantFiles || cases != wantCases || actions != wantActions {
		t.Fatalf("%s corpus = %d files, %d cases, %d actions; want %d, %d, %d", name, len(manifest.Files), cases, actions, wantFiles, wantCases, wantActions)
	}
}

func TestOfficialComponentModelAsyncConformance(t *testing.T) {
	runComponentModelConformance(t, "testdata/conformance", func(source string) bool {
		return strings.HasPrefix(source, "async/")
	})
}

func TestAsyncRuntimeConformanceRegressions(t *testing.T) {
	caseIDs := map[string]bool{
		"async__drop-cross-task-borrow__0001__L304":                            true,
		"async__drop-cross-task-borrow__0003__L306":                            true,
		"async__drop-cross-task-borrow__0005__L308":                            true,
		"async__partial-stream-copies__0000__L7":                               true,
		"async__sync-barges-in__0001__L322":                                    true,
		"async__sync-streams__0000__L7":                                        true,
		"async__trap-if-block-and-sync__0025__L310":                            true,
		"async__during-sync-call-may-block-if-other-ready-threads__0001__L110": true,
		"async__during-sync-call-may-block-if-other-ready-threads__0004__L114": true,
		"async__during-sync-call-no-exclusive-resume__0000__L8":                true,
		"async__during-sync-call-no-exclusive-resume__0006__L124":              true,
		"async__during-sync-call-no-sibling-resume__0000__L16":                 true,
	}
	manifest := readConformanceManifest(t, "testdata/conformance/manifest.json")
	limits := component.CoreLimits{Instances: 1024, MemoryBytes: 1 << 40}
	rt, components := loadServiceWithLimits(t, nil, limits)
	defer rt.Close()
	found := 0
	for _, file := range manifest.Files {
		for _, testCase := range file.Cases {
			if !caseIDs[testCase.ID] {
				continue
			}
			found++
			t.Run(testCase.ID, func(t *testing.T) {
				if err := components.With(func(service component.Service) error {
					runConformanceCase(t, service, "testdata/conformance", testCase, map[string]string{})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
	if found != len(caseIDs) {
		t.Fatalf("found %d of %d thread conformance cases", found, len(caseIDs))
	}
}

func TestWasmtimeWastSynchronousConformance(t *testing.T) {
	runComponentModelConformance(t, "testdata/conformance/wasmtime", func(source string) bool {
		return !strings.HasPrefix(source, "async/")
	})
}

func TestWasmtimeWastAsyncConformance(t *testing.T) {
	runComponentModelConformance(t, "testdata/conformance/wasmtime", func(source string) bool {
		return strings.HasPrefix(source, "async/")
	})
}

func runComponentModelConformance(t *testing.T, fixtureRoot string, include func(string) bool) {
	t.Helper()
	manifest := readConformanceManifest(t, fixtureRoot+"/manifest.json")
	xfails := readConformanceXfails(t, fixtureRoot+"/xfail.json")
	// The corpus deliberately composes many modules that each declare the full
	// memory32 maximum. Give this test-only runtime enough reservation authority
	// to test semantics rather than the production policy limit; declarations do
	// not allocate physical memory. NewRuntime's shipped default remains 20 GiB.
	limits := component.CoreLimits{Instances: 1024, MemoryBytes: 1 << 40}
	runtime, components := loadServiceWithLimits(t, nil, limits)
	defer runtime.Close()

	err := components.With(func(service component.Service) error {
		for _, file := range manifest.Files {
			if !include(file.Source) {
				continue
			}
			file := file
			t.Run(file.Source, func(t *testing.T) {
				for _, testCase := range file.Cases {
					testCase := testCase
					t.Run(fmt.Sprintf("L%d/%s", testCase.Line, testCase.Kind), func(t *testing.T) {
						runConformanceCase(t, service, fixtureRoot, testCase, xfails)
					})
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("component service lease: %v", err)
	}
}

func readConformanceManifest(t *testing.T, path string) conformanceManifest {
	t.Helper()
	data, err := conformanceFixtures.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var manifest conformanceManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func readConformanceXfails(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := conformanceFixtures.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	xfails := map[string]string{}
	if err := json.Unmarshal(data, &xfails); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		platformPath := strings.TrimSuffix(path, ".json") + "_windows.json"
		data, err := conformanceFixtures.ReadFile(platformPath)
		if err != nil {
			t.Fatal(err)
		}
		var platform map[string]string
		if err := json.Unmarshal(data, &platform); err != nil {
			t.Fatal(err)
		}
		for id, reason := range platform {
			xfails[id] = reason
		}
	}
	return xfails
}

func runConformanceCase(t *testing.T, service component.Service, fixtureRoot string, testCase conformanceCase, xfails map[string]string) {
	t.Helper()
	if testCase.GenerationError != "" {
		finishConformanceCheck(t, testCase.ID, xfails, fmt.Errorf("fixture generation: %s", testCase.GenerationError))
		return
	}
	wasm, err := conformanceFixtures.ReadFile(fixtureRoot + "/" + testCase.Wasm)
	if err != nil {
		t.Fatal(err)
	}

	switch testCase.Kind {
	case "definition":
		_, err := binary.Decode(bytes.NewReader(wasm))
		finishConformanceCheck(t, testCase.ID, xfails, errorWithContext(err, "decode valid component definition"))
	case "assert-invalid", "assert-malformed":
		_, decodeErr := binary.Decode(bytes.NewReader(wasm))
		var checkErr error
		if decodeErr == nil {
			checkErr = fmt.Errorf("accepted component, want rejection containing %q", testCase.Message)
		} else if testCase.ID == "types__0020__L144" && !strings.Contains(decodeErr.Error(), testCase.Message) {
			checkErr = fmt.Errorf("decode rejected component with %v, want %q", decodeErr, testCase.Message)
		}
		finishConformanceCheck(t, testCase.ID, xfails, checkErr)
	case "assert-instantiation-trap", "assert-unlinkable":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		opts, optionsErr := conformanceCoreModuleOptions(fixtureRoot, wasm, testCase.Registrations)
		resourceOpts := conformanceResourceEqualityOptions(testCase.ID)
		strictOpts := conformanceStrictHostOptions(testCase.ID)
		opts = append(append(opts, resourceOpts...), strictOpts...)
		instantiateErr := optionsErr
		if instantiateErr == nil {
			instantiateErr = service.WithInstance(ctx, wasm, func(*component.Instance) error { return nil }, opts...)
		}
		var checkErr error
		if instantiateErr == nil {
			checkErr = fmt.Errorf("instantiation succeeded, want trap containing %q", testCase.Message)
		} else if (len(resourceOpts) != 0 || len(strictOpts) != 0) && !strings.Contains(instantiateErr.Error(), testCase.Message) {
			checkErr = fmt.Errorf("instantiation failed with %v, want %q", instantiateErr, testCase.Message)
		}
		finishConformanceCheck(t, testCase.ID, xfails, checkErr)
	case "instantiate":
		if _, known := xfails[testCase.ID]; known {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			opts, instantiateErr := conformanceCoreModuleOptions(fixtureRoot, wasm, testCase.Registrations)
			if instantiateErr == nil {
				opts = append(opts, conformanceResourceHostOptions(testCase.ID)...)
				instantiateErr = service.WithInstance(ctx, wasm, func(*component.Instance) error { return nil }, opts...)
			}
			finishConformanceCheck(t, testCase.ID, xfails, errorWithContext(instantiateErr, "instantiate component"))
			return
		}
		runConformanceInstance(t, service, fixtureRoot, wasm, testCase, xfails)
	default:
		t.Fatalf("unsupported manifest case kind %q", testCase.Kind)
	}
}

func conformanceResourceEqualityOptions(id string) []component.Option {
	switch id {
	case "instance__0022__L286", "instance__0023__L293", "instance__0024__L300",
		"instance__0025__L307", "instance__0026__L314", "instance__0027__L321":
		// Each WAST instance declaration creates a fresh resource type,
		// including repeated instantiations of the same component.
		return []component.Option{
			component.WithResourceTag("I1", "r", 1001),
			component.WithResourceTag("I2", "r", 1002),
			component.WithResourceTag("I3", "r", 1003),
			component.WithResourceTag("I4", "r", 1004),
		}
	case "resources__0010__L200":
		return []component.Option{
			component.WithResourceTag("host", "resource1", 1001),
			component.WithResourceTag("host", "resource2", 1002),
			component.WithResourceTag("host", "resource1-again", 1001),
		}
	default:
		return nil
	}
}

func TestHostResourceEqualityAcceptsSharedIdentity(t *testing.T) {
	wasm, err := conformanceFixtures.ReadFile("testdata/conformance/wasmtime/generated/instance__0022__L286.wasm")
	if err != nil {
		t.Fatal(err)
	}
	runtime, components := loadServiceWithLimits(t, nil, component.CoreLimits{})
	defer runtime.Close()
	if err := components.With(func(service component.Service) error {
		base := component.WithResourceTag("I1", "r", 1001)
		for _, opts := range [][]component.Option{{base}, {base, component.WithResourceTag("I2", "r", 1001)}} {
			opts = append(opts, component.WithStrictHostImports())
			if err := service.WithInstance(context.Background(), wasm, func(*component.Instance) error { return nil }, opts...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func runConformanceInstance(t *testing.T, service component.Service, fixtureRoot string, wasm []byte, testCase conformanceCase, xfails map[string]string) {
	t.Helper()
	decoded, decodeErr := binary.Decode(bytes.NewReader(wasm))
	if decodeErr != nil {
		t.Fatalf("decode component: %v", decodeErr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	opts, err := conformanceCoreModuleOptions(fixtureRoot, wasm, testCase.Registrations)
	if err != nil {
		t.Fatalf("configure registered core modules: %v", err)
	}
	if testCase.ID == "async__task-builtins__0017__L396" {
		opts = append(opts, component.WithImport("host", "return-hi",
			func(context.Context, []component.Value) ([]component.Value, error) {
				return []component.Value{"hi"}, nil
			}, nil, []component.TypeDesc{component.Primitive("string")}))
	}
	opts = append(opts, conformanceCancelHostOptions(t, testCase.ID)...)
	opts = append(opts, conformanceResourceHostOptions(testCase.ID)...)
	opts = append(opts, conformanceStrictHostOptions(testCase.ID)...)
	opts = append(opts, conformanceInstanceHostOptions(testCase.ID)...)
	err = service.WithInstance(ctx, wasm, func(instance *component.Instance) error {
		if testCase.ID == "adapter__0003__L77" {
			results, err := instance.Invoke(ctx, "f")
			if err != nil {
				return err
			}
			if len(results) != 1 || results[0] != int32(2) {
				return fmt.Errorf("lifted host result = %v, want [2]", results)
			}
		}
		for _, action := range testCase.Actions {
			action := action
			actionID := fmt.Sprintf("%s/action/L%d", testCase.ID, action.Line)
			t.Run(fmt.Sprintf("L%d/%s/%s", action.Line, action.Kind, action.Export), func(t *testing.T) {
				checkErr := checkConformanceAction(ctx, decoded, instance, action)
				finishConformanceCheck(t, actionID, xfails, checkErr)
			})
		}
		return nil
	}, opts...)
	if err != nil {
		t.Fatalf("instantiate component: %v", err)
	}
}

// The upstream script first exercises the whole nested call graph. Exercise
// the explicit-thread exits separately while that scenario still traps.
func TestExplicitThreadCanResolveAfterImplicitExit(t *testing.T) {
	wasm, err := conformanceFixtures.ReadFile("testdata/conformance/wasmtime/generated/async__task-deletion__0000__L11.wasm")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntimeWithLimits(ctx, component.CoreLimits{MemoryBytes: 1 << 40})
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	err = rt.WithInstance(ctx, wasm, func(in *component.Instance) error {
		for _, name := range []string{"explicit-thread-calls-return-stackful", "explicit-thread-calls-return-stackless", "explicit-thread-suspends-sync"} {
			results, err := in.Invoke(ctx, name)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if len(results) != 1 || results[0] != uint32(42) {
				return fmt.Errorf("%s returned %v, want [42]", name, results)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWasmtimeSubtaskUsesCallerHandleLimit(t *testing.T) {
	wasm, err := conformanceFixtures.ReadFile("testdata/conformance/wasmtime/generated/async__cancel-starting-subtask-does-not-leak__0000__L9.wasm")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rt, err := component.NewRuntime(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	limit := conformanceHandleLimitImport(func(table *component.HandleTable, _ uint32) error {
		return table.SetLimit(0)
	})
	err = rt.WithInstance(ctx, wasm, func(in *component.Instance) error {
		_, err := in.Invoke(ctx, "run")
		return err
	}, component.WithStrictHostImports(), limit)
	if err == nil || !strings.Contains(err.Error(), "handle table capacity exceeded") {
		t.Fatalf("run with no free handles = %v, want capacity trap", err)
	}
}

func conformanceHandleLimitImport(setLimit func(*component.HandleTable, uint32) error) component.Option {
	fd := binary.FuncDesc{Params: []binary.FuncParam{{Name: "max", Type: binary.TypeRef{Primitive: "u32"}}}}
	return component.WithInstanceImport("wasmtime", "set-max-table-capacity", func(call component.HostCall, args []component.Value) ([]component.Value, error) {
		return nil, setLimit(call.Instance.Resources(), args[0].(uint32))
	}, fd, nil)
}

func conformanceInstanceHostOptions(id string) []component.Option {
	var iface, member string
	var value uint32
	switch id {
	case "adapter__0003__L77", "nested__0018__L410":
		iface, value = "host-return-two", 2
	case "async__cancel-starting-subtask-does-not-leak__0000__L9":
		return []component.Option{
			component.WithStrictHostImports(),
			conformanceHandleLimitImport((*component.HandleTable).SetLimit),
		}
	case "async__lower__0000__L4":
		return []component.Option{
			component.WithStrictHostImports(),
			component.WithDeclaredAsyncImport("host-echo-u32", "", func(_ context.Context, args []component.Value, call *component.AsyncCall) error {
				return call.Resolve(args)
			}),
		}
	case "instance__0008__L161":
		iface, member, value = "host", "return-three", 3
	case "instance__0010__L191":
		iface, member, value = "host#nested", "return-four", 4
	case "instance__0011__L216", "instance__0012__L224":
		return []component.Option{component.WithStrictHostImports(), component.WithCoreModule("host", "simple-module", conformanceSimpleCoreModule)}
	default:
		return nil
	}
	return []component.Option{
		component.WithStrictHostImports(),
		component.WithDeclaredImport(iface, member, func(context.Context, []component.Value) ([]component.Value, error) {
			return []component.Value{value}, nil
		}),
	}
}

// (module (func (export "f") (result i32) i32.const 101)
//
//	(global (export "g") i32 (i32.const 100)))
var conformanceSimpleCoreModule = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
	0x01, 0x05, 0x01, 0x60, 0x00, 0x01, 0x7f,
	0x03, 0x02, 0x01, 0x00,
	0x06, 0x07, 0x01, 0x7f, 0x00, 0x41, 0xe4, 0x00, 0x0b,
	0x07, 0x09, 0x02, 0x01, 'f', 0x00, 0x00, 0x01, 'g', 0x03, 0x00,
	0x0a, 0x07, 0x01, 0x05, 0x00, 0x41, 0xe5, 0x00, 0x0b,
}

func conformanceStrictHostOptions(id string) []component.Option {
	switch id {
	case "import__0001__L7", "resources__0007__L173":
		iface, name, result := "host-return-two", "", uint32(2)
		if id == "resources__0007__L173" {
			iface, name, result = "host", "return-three", 3
		}
		return []component.Option{
			component.WithStrictHostImports(),
			component.WithImport(iface, name, func(context.Context, []component.Value) ([]component.Value, error) {
				return []component.Value{result}, nil
			}, nil, []component.TypeDesc{component.Primitive("u32")}),
		}
	case "linking__0005__L16", "resources__0006__L166", "import__0002__L15", "resources__0012__L220":
		return []component.Option{component.WithStrictHostImports()}
	default:
		return nil
	}
}

func conformanceResourceHostOptions(id string) []component.Option {
	switch id {
	case "resources__0012__L220", "resources__0013__L271", "resources__0015__L299", "resources__0018__L341",
		"resources__0032__L537", "resources__0043__L748", "resources__0044__L812":
	default:
		return nil
	}
	const tag uint32 = 1001
	u32 := component.Primitive("u32")
	own := component.OwnDesc{ResourceType: tag}
	borrow := component.BorrowDesc{ResourceType: tag}
	assertRep := func(_ context.Context, args []component.Value) ([]component.Value, error) {
		if args[0] != args[1] {
			return nil, fmt.Errorf("resource representation = %v, want %v", args[0], args[1])
		}
		return nil, nil
	}
	accept := func(context.Context, []component.Value) ([]component.Value, error) { return nil, nil }
	var drops, lastDrop uint32
	return []component.Option{
		component.WithResourceTag("host", "resource1", tag),
		component.WithHostResourceDtor(tag, func(_ context.Context, rep uint32) error {
			drops++
			lastDrop = rep
			return nil
		}),
		component.WithImport("host", "[constructor]resource1",
			func(_ context.Context, args []component.Value) ([]component.Value, error) {
				return args, nil
			}, []component.TypeDesc{u32}, []component.TypeDesc{own}),
		component.WithImport("host", "[static]resource1.assert", assertRep, []component.TypeDesc{own, u32}, nil),
		component.WithImport("host", "[static]resource1.last-drop",
			func(context.Context, []component.Value) ([]component.Value, error) {
				return []component.Value{lastDrop}, nil
			}, nil, []component.TypeDesc{u32}),
		component.WithImport("host", "[static]resource1.drops",
			func(context.Context, []component.Value) ([]component.Value, error) {
				return []component.Value{drops}, nil
			}, nil, []component.TypeDesc{u32}),
		component.WithImport("host", "[method]resource1.simple", assertRep, []component.TypeDesc{borrow, u32}, nil),
		component.WithImport("host", "[method]resource1.take-borrow", accept, []component.TypeDesc{borrow, borrow}, nil),
		component.WithImport("host", "[method]resource1.take-own", accept, []component.TypeDesc{borrow, own}, nil),
	}
}

func conformanceCancelHostOptions(t *testing.T, id string) []component.Option {
	cancel := func(call *component.AsyncCall) {
		call.OnCancel(func() {
			if err := call.ResolveCancelled(); err != nil {
				t.Errorf("resolve host cancellation: %v", err)
			}
		})
	}
	deferred := func(call *component.AsyncCall, result component.Value) {
		cancelled := false
		call.OnCancel(func() {
			cancelled = true
			if err := call.ResolveCancelled(); err != nil {
				t.Errorf("resolve host cancellation: %v", err)
			}
		})
		call.Defer(func() {
			if !cancelled {
				if err := call.Resolve([]component.Value{result}); err != nil {
					t.Errorf("resolve deferred host result: %v", err)
				}
			}
		})
	}

	u32 := component.Primitive("u32")
	switch id {
	case "async__cancel-host__0000__L7":
		const tag uint32 = 1000
		return []component.Option{
			component.WithResourceTag("host", "resource1", tag),
			component.WithImport("host", "[constructor]resource1",
				func(_ context.Context, args []component.Value) ([]component.Value, error) { return args, nil },
				[]component.TypeDesc{u32}, []component.TypeDesc{component.OwnDesc{ResourceType: tag}}),
			component.WithAsyncImport("host", "[method]resource1.never-return",
				func(_ context.Context, args []component.Value, call *component.AsyncCall) error {
					if args[0] != uint32(100) {
						return fmt.Errorf("borrowed host resource = %v, want 100", args[0])
					}
					cancel(call)
					return nil
				}, []component.TypeDesc{component.BorrowDesc{ResourceType: tag}}, nil),
		}
	case "async__cancel-host__0002__L85", "async__cancel-host__0004__L172", "async__cancel-host__0008__L389":
		return []component.Option{component.WithDeclaredImportModes("host", "return-two-slowly",
			func(context.Context, []component.Value) ([]component.Value, error) {
				return []component.Value{int32(2)}, nil
			}, func(_ context.Context, _ []component.Value, call *component.AsyncCall) error {
				deferred(call, int32(2))
				return nil
			})}
	case "async__cancel-host__0006__L264":
		return []component.Option{component.WithAsyncImport("host", "echo-slowly",
			func(_ context.Context, args []component.Value, call *component.AsyncCall) error {
				deferred(call, args[0])
				return nil
			}, []component.TypeDesc{u32}, []component.TypeDesc{u32})}
	default:
		return nil
	}
}

func conformanceCoreModuleOptions(fixtureRoot string, wasm []byte, registrations map[string]string) ([]component.Option, error) {
	if len(registrations) == 0 {
		return nil, nil
	}
	target, err := binary.DecodeBytes(wasm)
	if err != nil {
		return nil, nil
	}
	providers := make(map[string]*binary.Component, len(registrations))
	for name, path := range registrations {
		providerBytes, err := conformanceFixtures.ReadFile(fixtureRoot + "/" + path)
		if err != nil {
			return nil, fmt.Errorf("read registered component %q: %w", name, err)
		}
		provider, err := binary.DecodeBytes(providerBytes)
		if err != nil {
			return nil, fmt.Errorf("decode registered component %q: %w", name, err)
		}
		providers[name] = provider
	}

	var opts []component.Option
	for _, imported := range target.Imports {
		if imported.ExternType != 0x05 {
			continue
		}
		typ, err := target.ResolveType(imported.ExternIndex)
		if err != nil {
			return nil, err
		}
		instanceType, ok := typ.(binary.InstanceDesc)
		if !ok {
			continue
		}
		for moduleName := range instanceType.CoreModules {
			moduleBytes, ok, err := resolveRegisteredCoreModule(providers, imported.Name, moduleName, nil)
			if err != nil {
				return nil, err
			}
			if ok {
				opts = append(opts, component.WithCoreModule(imported.Name, moduleName, moduleBytes))
			}
		}
	}
	return opts, nil
}

func resolveRegisteredCoreModule(providers map[string]*binary.Component, providerName, exportName string, seen map[string]bool) ([]byte, bool, error) {
	provider := providers[providerName]
	if provider == nil {
		return nil, false, nil
	}
	key := providerName + "\x00" + exportName
	if seen == nil {
		seen = make(map[string]bool)
	}
	if seen[key] {
		return nil, false, fmt.Errorf("registered core module cycle at %q %q", providerName, exportName)
	}
	seen[key] = true
	defer delete(seen, key)
	for _, exported := range provider.Exports {
		if exported.Name == exportName && exported.ExternType == 0x00 && exported.CoreSort == 0x11 {
			return resolveRegisteredCoreModuleIndex(providers, providerName, provider, exported.ExternIndex, seen)
		}
	}
	return nil, false, nil
}

func resolveRegisteredCoreModuleIndex(providers map[string]*binary.Component, providerName string, provider *binary.Component, index uint32, seen map[string]bool) ([]byte, bool, error) {
	if int(index) >= len(provider.CoreModuleSpace) {
		return nil, false, fmt.Errorf("registered component %q core module index %d out of bounds", providerName, index)
	}
	entry := provider.CoreModuleSpace[index]
	switch entry.Kind {
	case binary.CoreModuleFromDefinition:
		if int(entry.Index) >= len(provider.CoreModules) {
			return nil, false, fmt.Errorf("registered component %q core module definition %d out of bounds", providerName, entry.Index)
		}
		module := provider.CoreModules[entry.Index]
		end := module.Offset + module.Size
		if module.Offset < 0 || module.Size < 0 || end < module.Offset || end > len(provider.Bytes) {
			return nil, false, fmt.Errorf("registered component %q core module byte range is invalid", providerName)
		}
		return provider.Bytes[module.Offset:end], true, nil
	case binary.CoreModuleFromExport:
		if int(entry.Index) >= len(provider.Exports) {
			return nil, false, fmt.Errorf("registered component %q core module export %d out of bounds", providerName, entry.Index)
		}
		return resolveRegisteredCoreModuleIndex(providers, providerName, provider, provider.Exports[entry.Index].ExternIndex, seen)
	case binary.CoreModuleFromAlias:
		if int(entry.Index) >= len(provider.Aliases) {
			return nil, false, fmt.Errorf("registered component %q core module alias %d out of bounds", providerName, entry.Index)
		}
		alias := provider.Aliases[entry.Index]
		importName, ok := registeredInstanceImportName(provider, alias.InstanceIdx)
		if !ok {
			return nil, false, nil
		}
		return resolveRegisteredCoreModule(providers, importName, alias.Name, seen)
	default:
		return nil, false, nil
	}
}

func registeredInstanceImportName(provider *binary.Component, index uint32) (string, bool) {
	for depth := 0; depth < 64 && int(index) < len(provider.ComponentInstanceSpace); depth++ {
		entry := provider.ComponentInstanceSpace[index]
		switch entry.Kind {
		case binary.ComponentInstanceFromImport:
			if int(entry.Import) < len(provider.Imports) {
				return provider.Imports[entry.Import].Name, true
			}
		case binary.ComponentInstanceFromExport:
			if int(entry.Export) < len(provider.Exports) {
				index = provider.Exports[entry.Export].ExternIndex
				continue
			}
		}
		break
	}
	return "", false
}

func checkConformanceAction(ctx context.Context, decoded *binary.Component, instance *component.Instance, action conformanceAction) error {
	if action.GenerationError != "" {
		return fmt.Errorf("fixture generation: %s", action.GenerationError)
	}
	funcOwner, funcDesc, typeErr := conformanceExportFunc(decoded, action.Export)
	var args []component.Value
	var err error
	if typeErr == nil {
		args, err = conformanceArgs(funcOwner, funcDesc, action.Args)
	} else {
		args, err = conformanceGenericValues(action.Args)
	}
	if err != nil {
		return fmt.Errorf("arguments: %w", err)
	}
	got, callErr := instance.Call(ctx, action.Export, args...)
	switch action.Kind {
	case "invoke":
		return errorWithContext(callErr, "invoke")
	case "assert-trap":
		if callErr == nil {
			return fmt.Errorf("call succeeded, want trap containing %q", action.Message)
		}
		switch action.Message {
		case "wasm trap: cannot block a synchronous task before returning", "wasm trap: cannot enter component instance":
			if !strings.Contains(callErr.Error(), strings.TrimPrefix(action.Message, "wasm trap: ")) {
				return fmt.Errorf("call trapped with %v, want %q", callErr, action.Message)
			}
		case "`subtask.cancel` called after terminal status delivered":
			if !strings.Contains(callErr.Error(), "has already had its resolve delivered") {
				return fmt.Errorf("call trapped with %v, want %q", callErr, action.Message)
			}

		case "fuel allocated for hostcalls has been exhausted":
			if !strings.Contains(callErr.Error(), "canonical ABI copy budget exhausted") {
				return fmt.Errorf("call trapped with %v, want canonical ABI copy budget exhaustion", callErr)
			}
		case "unknown handle index":
			if !strings.Contains(callErr.Error(), action.Message) {
				return fmt.Errorf("call trapped with %v, want %q", callErr, action.Message)
			}
		}
		return nil
	case "assert-return":
		if callErr != nil {
			return fmt.Errorf("call: %w", callErr)
		}
		var want []component.Value
		if typeErr == nil {
			want, err = conformanceResults(funcOwner, funcDesc, action.Results)
		} else {
			want, err = conformanceGenericValues(action.Results)
		}
		if err != nil {
			return fmt.Errorf("expected results: %w", err)
		}
		if !conformanceValuesEqual(got, want) {
			return fmt.Errorf("results = %#v, want %#v", got, want)
		}
		return nil
	default:
		return fmt.Errorf("unsupported manifest action kind %q", action.Kind)
	}
}

func finishConformanceCheck(t *testing.T, id string, xfails map[string]string, checkErr error) {
	t.Helper()
	if reason, known := xfails[id]; known {
		if checkErr == nil {
			t.Fatalf("unexpected conformance pass; remove xfail %q", reason)
			return
		}
		if runtime.Compiler == "tinygo" {
			// TinyGo marks SkipNow as a failure because it lacks Goexit.
			t.Logf("expected failure: %s: %v", reason, checkErr)
			return
		}
		t.Skipf("upstream case not yet supported: %s: %v", reason, checkErr)
	}
	if checkErr != nil {
		t.Fatal(checkErr)
	}
}

func errorWithContext(err error, context string) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", context, err)
}

func conformanceExportFunc(comp *binary.Component, name string) (*binary.Component, binary.FuncDesc, error) {
	for _, export := range comp.Exports {
		if export.Name == name && export.ExternType == 0x01 {
			return conformanceFuncAt(comp, export.ExternIndex, 0)
		}
	}
	return nil, binary.FuncDesc{}, fmt.Errorf("component func export %q not found", name)
}

func conformanceFuncAt(comp *binary.Component, idx uint32, depth int) (*binary.Component, binary.FuncDesc, error) {
	if depth > 64 || int(idx) >= len(comp.ComponentFuncSpace) {
		return nil, binary.FuncDesc{}, fmt.Errorf("component func index %d is unresolved", idx)
	}
	entry := comp.ComponentFuncSpace[idx]
	var typeIdx uint32
	switch entry.Kind {
	case binary.ComponentFuncFromCanonLift:
		if int(entry.Canon) >= len(comp.Canons) {
			return nil, binary.FuncDesc{}, fmt.Errorf("canon index %d is out of range", entry.Canon)
		}
		typeIdx = comp.Canons[entry.Canon].TypeIdx
	case binary.ComponentFuncFromImport:
		if int(entry.Import) >= len(comp.Imports) {
			return nil, binary.FuncDesc{}, fmt.Errorf("import index %d is out of range", entry.Import)
		}
		typeIdx = comp.Imports[entry.Import].ExternIndex
	case binary.ComponentFuncFromExport:
		if int(entry.Export) >= len(comp.Exports) {
			return nil, binary.FuncDesc{}, fmt.Errorf("export index %d is out of range", entry.Export)
		}
		return conformanceFuncAt(comp, comp.Exports[entry.Export].ExternIndex, depth+1)
	case binary.ComponentFuncFromAlias:
		if int(entry.Alias) >= len(comp.Aliases) {
			return nil, binary.FuncDesc{}, fmt.Errorf("alias index %d is out of range", entry.Alias)
		}
		alias := comp.Aliases[entry.Alias]
		if alias.Sort != 0x01 || alias.TargetKind != 0x00 {
			return nil, binary.FuncDesc{}, fmt.Errorf("component func alias has unsupported target %#x/%#x", alias.Sort, alias.TargetKind)
		}
		instanceIdx, ok := comp.ResolveComponentInstance(alias.InstanceIdx)
		if !ok || instanceIdx >= len(comp.Instances) {
			return nil, binary.FuncDesc{}, fmt.Errorf("aliased instance %d cannot be resolved", alias.InstanceIdx)
		}
		instance := comp.Instances[instanceIdx]
		if instance.Kind != 0x00 || int(instance.ComponentIdx) >= len(comp.NestedComponents) {
			return nil, binary.FuncDesc{}, fmt.Errorf("aliased instance %d is not a nested component instantiation", alias.InstanceIdx)
		}
		return conformanceExportFunc(comp.NestedComponents[instance.ComponentIdx], alias.Name)
	default:
		return nil, binary.FuncDesc{}, fmt.Errorf("component func export resolves through unsupported source")
	}
	desc, err := comp.ResolveType(typeIdx)
	if err != nil {
		return nil, binary.FuncDesc{}, err
	}
	fn, ok := desc.(binary.FuncDesc)
	if !ok {
		return nil, binary.FuncDesc{}, fmt.Errorf("component func type %d is %T", typeIdx, desc)
	}
	return comp, fn, nil
}

func conformanceArgs(comp *binary.Component, fn binary.FuncDesc, values []conformanceValue) ([]component.Value, error) {
	if len(values) != len(fn.Params) {
		return nil, fmt.Errorf("got %d values for %d parameters", len(values), len(fn.Params))
	}
	out := make([]component.Value, len(values))
	for i := range values {
		value, err := conformanceValueForType(comp, fn.Params[i].Type, values[i])
		if err != nil {
			return nil, fmt.Errorf("parameter %d: %w", i, err)
		}
		out[i] = value
	}
	return out, nil
}

func conformanceResults(comp *binary.Component, fn binary.FuncDesc, values []conformanceValue) ([]component.Value, error) {
	refs := make([]binary.TypeRef, 0, len(fn.Results.Named)+1)
	if fn.Results.Unnamed != nil {
		refs = append(refs, *fn.Results.Unnamed)
	} else {
		for _, result := range fn.Results.Named {
			refs = append(refs, result.Type)
		}
	}
	if len(values) != len(refs) {
		return nil, fmt.Errorf("got %d values for %d results", len(values), len(refs))
	}
	out := make([]component.Value, len(values))
	for i := range values {
		value, err := conformanceValueForType(comp, refs[i], values[i])
		if err != nil {
			return nil, fmt.Errorf("result %d: %w", i, err)
		}
		out[i] = value
	}
	return out, nil
}

func conformanceGenericValues(values []conformanceValue) ([]component.Value, error) {
	out := make([]component.Value, len(values))
	for i := range values {
		value, err := conformanceGenericValue(values[i])
		if err != nil {
			return nil, fmt.Errorf("value %d: %w", i, err)
		}
		out[i] = value
	}
	return out, nil
}

func conformanceGenericValue(value conformanceValue) (component.Value, error) {
	switch value.Kind {
	case "bool", "u8", "s8", "u16", "s16", "u32", "s32", "u64", "s64", "f32", "f64", "char", "string":
		return conformancePrimitive(value, value.Kind)
	case "list", "tuple":
		var values []conformanceValue
		if err := json.Unmarshal(value.Value, &values); err != nil {
			return nil, err
		}
		return conformanceGenericValues(values)
	case "record":
		var fields []conformanceRecordField
		if err := json.Unmarshal(value.Value, &fields); err != nil {
			return nil, err
		}
		values := make([]conformanceValue, len(fields))
		for i := range fields {
			values[i] = fields[i].Value
		}
		return conformanceGenericValues(values)
	case "option":
		if string(value.Value) == "null" {
			return nil, nil
		}
		var inner conformanceValue
		if err := json.Unmarshal(value.Value, &inner); err != nil {
			return nil, err
		}
		return conformanceGenericValue(inner)
	case "result":
		var result conformanceResult
		if err := json.Unmarshal(value.Value, &result); err != nil {
			return nil, err
		}
		var payload component.Value
		var err error
		if result.Payload != nil {
			payload, err = conformanceGenericValue(*result.Payload)
			if err != nil {
				return nil, err
			}
		}
		return component.ResultValue{IsErr: result.IsErr, Payload: payload}, nil
	default:
		return nil, fmt.Errorf("type information is required for %q", value.Kind)
	}
}

func conformanceValueForType(comp *binary.Component, ref binary.TypeRef, value conformanceValue) (component.Value, error) {
	desc, err := conformanceResolveType(comp, ref)
	if err != nil {
		return nil, err
	}
	switch typed := desc.(type) {
	case binary.PrimitiveDesc:
		return conformancePrimitive(value, typed.Prim)
	case binary.ListDesc:
		var values []conformanceValue
		if err := json.Unmarshal(value.Value, &values); err != nil || value.Kind != "list" {
			return nil, fmt.Errorf("expected list, got %q", value.Kind)
		}
		out := make([]component.Value, len(values))
		for i := range values {
			out[i], err = conformanceValueForType(comp, typed.Element, values[i])
			if err != nil {
				return nil, fmt.Errorf("list element %d: %w", i, err)
			}
		}
		return out, nil
	case binary.TupleDesc:
		var values []conformanceValue
		if err := json.Unmarshal(value.Value, &values); err != nil || value.Kind != "tuple" {
			return nil, fmt.Errorf("expected tuple, got %q", value.Kind)
		}
		if len(values) != len(typed.Elements) {
			return nil, fmt.Errorf("tuple has %d values, want %d", len(values), len(typed.Elements))
		}
		out := make([]component.Value, len(values))
		for i := range values {
			out[i], err = conformanceValueForType(comp, typed.Elements[i], values[i])
			if err != nil {
				return nil, fmt.Errorf("tuple element %d: %w", i, err)
			}
		}
		return out, nil
	case binary.RecordDesc:
		var fields []conformanceRecordField
		if err := json.Unmarshal(value.Value, &fields); err != nil || value.Kind != "record" {
			return nil, fmt.Errorf("expected record, got %q", value.Kind)
		}
		byName := make(map[string]conformanceValue, len(fields))
		for _, field := range fields {
			byName[field.Name] = field.Value
		}
		out := make([]component.Value, len(typed.Fields))
		for i, field := range typed.Fields {
			input, ok := byName[field.Name]
			if !ok {
				return nil, fmt.Errorf("record field %q is missing", field.Name)
			}
			out[i], err = conformanceValueForType(comp, field.Type, input)
			if err != nil {
				return nil, fmt.Errorf("record field %q: %w", field.Name, err)
			}
		}
		return out, nil
	case binary.VariantDesc:
		var variant conformanceVariant
		if err := json.Unmarshal(value.Value, &variant); err != nil || value.Kind != "variant" {
			return nil, fmt.Errorf("expected variant, got %q", value.Kind)
		}
		for i, variantCase := range typed.Cases {
			if variantCase.Name != variant.Case {
				continue
			}
			var payload component.Value
			if variantCase.Type != nil {
				if variant.Payload == nil {
					return nil, fmt.Errorf("variant case %q requires a payload", variant.Case)
				}
				payload, err = conformanceValueForType(comp, *variantCase.Type, *variant.Payload)
				if err != nil {
					return nil, err
				}
			}
			return component.VariantValue{Disc: uint32(i), Payload: payload}, nil
		}
		return nil, fmt.Errorf("variant case %q not found", variant.Case)
	case binary.EnumDesc:
		var name string
		if err := json.Unmarshal(value.Value, &name); err != nil || value.Kind != "enum" {
			return nil, fmt.Errorf("expected enum, got %q", value.Kind)
		}
		for i, enumCase := range typed.Cases {
			if enumCase == name {
				return uint32(i), nil
			}
		}
		return nil, fmt.Errorf("enum case %q not found", name)
	case binary.FlagsDesc:
		var names []string
		if err := json.Unmarshal(value.Value, &names); err != nil || value.Kind != "flags" {
			return nil, fmt.Errorf("expected flags, got %q", value.Kind)
		}
		var bits uint32
		for _, name := range names {
			found := false
			for i, flag := range typed.Names {
				if flag == name {
					if i >= 32 {
						return nil, fmt.Errorf("flag %q exceeds the current uint32 representation", name)
					}
					bits |= 1 << i
					found = true
					break
				}
			}
			if !found {
				return nil, fmt.Errorf("flag %q not found", name)
			}
		}
		return bits, nil
	case binary.OptionDesc:
		if value.Kind != "option" {
			return nil, fmt.Errorf("expected option, got %q", value.Kind)
		}
		if string(value.Value) == "null" {
			return nil, nil
		}
		var inner conformanceValue
		if err := json.Unmarshal(value.Value, &inner); err != nil {
			return nil, err
		}
		return conformanceValueForType(comp, typed.Element, inner)
	case binary.ResultDesc:
		var result conformanceResult
		if err := json.Unmarshal(value.Value, &result); err != nil || value.Kind != "result" {
			return nil, fmt.Errorf("expected result, got %q", value.Kind)
		}
		var payload component.Value
		arm := typed.Ok
		if result.IsErr {
			arm = typed.Err
		}
		if arm != nil {
			if result.Payload == nil {
				return nil, fmt.Errorf("result arm requires a payload")
			}
			payload, err = conformanceValueForType(comp, *arm, *result.Payload)
			if err != nil {
				return nil, err
			}
		}
		return component.ResultValue{IsErr: result.IsErr, Payload: payload}, nil
	case binary.OwnDesc, binary.BorrowDesc, binary.StreamDesc, binary.FutureDesc:
		return conformancePrimitive(value, "u32")
	default:
		return nil, fmt.Errorf("unsupported conformance value type %T", desc)
	}
}

func conformanceResolveType(comp *binary.Component, ref binary.TypeRef) (binary.TypeDesc, error) {
	if ref.Primitive != "" {
		return binary.PrimitiveDesc{Prim: ref.Primitive}, nil
	}
	if ref.TypeIndex == nil {
		return nil, fmt.Errorf("empty type reference")
	}
	return comp.ResolveType(*ref.TypeIndex)
}

func conformancePrimitive(value conformanceValue, primitive string) (component.Value, error) {
	if value.Kind != primitive {
		return nil, fmt.Errorf("expected %s, got %s", primitive, value.Kind)
	}
	switch primitive {
	case "bool":
		var out bool
		if err := json.Unmarshal(value.Value, &out); err != nil {
			return nil, err
		}
		return out, nil
	case "u8", "u16", "u32", "error-context":
		var out uint32
		if err := json.Unmarshal(value.Value, &out); err != nil {
			return nil, err
		}
		return out, nil
	case "s8", "s16", "s32":
		var out int32
		if err := json.Unmarshal(value.Value, &out); err != nil {
			return nil, err
		}
		return out, nil
	case "u64":
		var text string
		if err := json.Unmarshal(value.Value, &text); err != nil {
			return nil, err
		}
		return strconv.ParseUint(text, 10, 64)
	case "s64":
		var text string
		if err := json.Unmarshal(value.Value, &text); err != nil {
			return nil, err
		}
		return strconv.ParseInt(text, 10, 64)
	case "f32":
		var text string
		if err := json.Unmarshal(value.Value, &text); err != nil {
			return nil, err
		}
		bits, err := strconv.ParseUint(text, 16, 32)
		return math.Float32frombits(uint32(bits)), err
	case "f64":
		var text string
		if err := json.Unmarshal(value.Value, &text); err != nil {
			return nil, err
		}
		bits, err := strconv.ParseUint(text, 16, 64)
		return math.Float64frombits(bits), err
	case "char":
		var text string
		if err := json.Unmarshal(value.Value, &text); err != nil {
			return nil, err
		}
		runes := []rune(text)
		if len(runes) != 1 {
			return nil, fmt.Errorf("char has %d runes", len(runes))
		}
		return runes[0], nil
	case "string":
		var out string
		if err := json.Unmarshal(value.Value, &out); err != nil {
			return nil, err
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported primitive %q", primitive)
	}
}

func conformanceValuesEqual(got, want []component.Value) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if !conformanceValueEqual(got[i], want[i]) {
			return false
		}
	}
	return true
}

func conformanceValueEqual(got, want component.Value) bool {
	switch want := want.(type) {
	case float32:
		got, ok := got.(float32)
		return ok && math.Float32bits(got) == math.Float32bits(want)
	case float64:
		got, ok := got.(float64)
		return ok && math.Float64bits(got) == math.Float64bits(want)
	case []component.Value:
		got, ok := got.([]component.Value)
		return ok && conformanceValuesEqual(got, want)
	case component.VariantValue:
		got, ok := got.(component.VariantValue)
		return ok && got.Disc == want.Disc && conformanceValueEqual(got.Payload, want.Payload)
	case component.ResultValue:
		got, ok := got.(component.ResultValue)
		return ok && got.IsErr == want.IsErr && conformanceValueEqual(got.Payload, want.Payload)
	default:
		return reflect.DeepEqual(got, want)
	}
}
