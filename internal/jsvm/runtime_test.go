package jsvm_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dop251/goja"
	"github.com/yakisoba0728/PgBase/internal/jsvm"
)

func TestRuntimeTranspilesTypeScriptAndInitializesEveryVM(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v1","routes":[{"method":"GET","pattern":"/typed","access":"public","handler":{"module":"typed.ts","export":"run"}}]}`)
	writeFile(t, directory, "typed.ts", `type Input={name:string}; export function run(input:Input){return {value:customPrefix+input.name}}`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	var initialized atomic.Int32
	runtime, err := jsvm.NewRuntimeWithInitializer(bundle, jsvm.Limits{}, func(vm *goja.Runtime) error { initialized.Add(1); return vm.Set("customPrefix", "hello ") })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	output, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler, Input: json.RawMessage(`{"name":"Ada"}`)})
	if err != nil || string(output) != `{"value":"hello Ada"}` {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if initialized.Load() < 2 {
		t.Fatalf("initializer calls=%d", initialized.Load())
	}
}

func TestRuntimeResolvesExtensionlessImportsLikeTheBundle(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v2","routes":[{"method":"GET","pattern":"/imports","access":"public","handler":{"module":"routes/main","export":"run"}}]}`)
	writeFile(t, directory, "routes/main.json", `{"kind":"data"}`)
	writeFile(t, directory, "routes/main.ts", `
import { label } from "../lib/typed";
export function run() {
  return [label(), require("../lib/typed") === require("../lib/typed.ts"),
          require("../lib/preferred").kind, require("../lib/preferred.ts").kind,
          require("../lib/old.ts").kind];
}`)
	writeFile(t, directory, "lib/typed.ts", `export function label(): string { return require("./data").value; }`)
	writeFile(t, directory, "lib/data.json", `{"value":"nested"}`)
	writeFile(t, directory, "lib/preferred.js", `exports.kind = "js";`)
	writeFile(t, directory, "lib/preferred.json", `{"kind":"json"}`)
	writeFile(t, directory, "lib/preferred.ts", `export const kind = "ts";`)
	writeFile(t, directory, "lib/preferred.ts.js", `exports.kind = "wrong";`)
	writeFile(t, directory, "lib/old.ts.js", `exports.kind = "double";`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	output, err := runtime.Invoke(t.Context(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler})
	if err != nil || string(output) != `["nested",true,"js","ts","double"]` {
		t.Fatalf("output=%s err=%v", output, err)
	}
}

func TestMigrationPreservesJSONResolutionBeforeTypeScript(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "migration.js", `exports.up = () => require("./config").kind; exports.down = () => ({});`)
	writeFile(t, directory, "config.ts", `export const kind = "ts";`)
	writeFile(t, directory, "config.json", `{"kind":"json"}`)
	manifest := func(dependencies string) {
		writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v1","migrations":[{"id":"202609100033_config","module":"migration.js","up":"up","down":"down","dependencies":`+dependencies+`}]}`)
	}
	manifest(`["config","config.json"]`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	frozen, envelope, err := bundle.MigrationBundle("202609100033_config")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config.ts", "config.json", "migration.js"} {
		if !strings.Contains(string(envelope), `"path":"`+name+`"`) {
			t.Fatalf("historical migration checksum input is missing %q: %s", name, envelope)
		}
	}
	runtime, err := jsvm.NewRuntime(frozen, jsvm.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	output, err := runtime.Invoke(t.Context(), jsvm.Invocation{Handler: jsvm.HandlerRef{Module: "migration.js", Export: "up"}})
	if err != nil || string(output) != `"json"` {
		t.Fatalf("frozen migration output=%s err=%v", output, err)
	}
	manifest(`["config.ts"]`)
	if _, err := jsvm.LoadBundle(directory); err == nil || !strings.Contains(err.Error(), `undeclared dependency "config.json"`) {
		t.Fatalf("migration must declare the module selected by require: %v", err)
	}
}

type recordingHost struct {
	calls []string
}

type nestedHost struct {
	runtime *jsvm.Runtime
	handler jsvm.HandlerRef
}

type closingHost struct {
	closed atomic.Int32
}

type blockingHost struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *blockingHost) Call(ctx context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
	h.once.Do(func() { close(h.entered) })
	select {
	case <-h.release:
		return json.RawMessage(`{"logged":true}`), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (h *closingHost) Call(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	return json.RawMessage(`{"ok":true}`), nil
}

func (h *closingHost) Close() error {
	h.closed.Add(1)
	return nil
}

func (h nestedHost) Call(ctx context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
	return h.runtime.Invoke(ctx, jsvm.Invocation{Handler: h.handler})
}

func (h *recordingHost) Call(_ context.Context, method string, input json.RawMessage) (json.RawMessage, error) {
	h.calls = append(h.calls, method+":"+string(input))
	return json.RawMessage(`{"id":"018f3b2e-4200-7000-8000-000000000001","amount":9007199254740993}`), nil
}

func TestRuntimeExecutesFreshCommonJSWithExactHostValues(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{
  "format":"pgbase.scripts/v1",
  "routes":[{"method":"POST","pattern":"/tasks","access":"user","handler":{"module":"routes/tasks.js","export":"create"},"capabilities":["records"]}]
}`)
	writeFile(t, directory, "routes/tasks.js", `
const pgbase = require("pgbase");
const helper = require("../lib/helper");
let calls = 0;
exports.create = function(input) {
  calls++;
  const record = pgbase.records.create({collection:"tasks", input:{amount:pgbase.exact(input.amount)}});
  return helper.response(record, calls);
};`)
	writeFile(t, directory, "lib/helper.js", `exports.response = require("./response").wrap;`)
	writeFile(t, directory, "lib/response.js", `exports.wrap = (record, calls) => ({record, calls});`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	host := &recordingHost{}
	invocation := jsvm.Invocation{
		Handler:      bundle.Manifest().Routes[0].Handler,
		Capabilities: []string{"records"},
		Input:        json.RawMessage(`{"amount":"9007199254740993"}`),
		Host:         host,
	}
	for range 2 {
		output, err := runtime.Invoke(context.Background(), invocation)
		if err != nil {
			t.Fatalf("invoke: %v", err)
		}
		if string(output) != `{"calls":1,"record":{"amount":9007199254740993,"id":"018f3b2e-4200-7000-8000-000000000001"}}` {
			t.Fatalf("output = %s", output)
		}
	}
	if len(host.calls) != 2 || host.calls[0] != `records.create:{"collection":"tasks","input":{"amount":9007199254740993}}` {
		t.Fatalf("host calls = %#v", host.calls)
	}
}

func TestRuntimeCancelsInfiniteLoopAndRemainsAvailable(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v1","routes":[
 {"method":"GET","pattern":"/loop","access":"public","handler":{"module":"route.js","export":"loop"}},
 {"method":"GET","pattern":"/ok","access":"public","handler":{"module":"route.js","export":"ok"}}
]}`)
	writeFile(t, directory, "route.js", `exports.loop=()=>{for(;;){}}; exports.ok=()=>({ok:true});`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{DefaultTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	_, err = runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler, Timeout: 25 * time.Millisecond})
	var executionError *jsvm.Error
	if !errors.As(err, &executionError) || executionError.Code != jsvm.CodeTimeout {
		t.Fatalf("infinite loop error = %#v", err)
	}
	output, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[1].Handler})
	if err != nil || string(output) != `{"ok":true}` {
		t.Fatalf("subsequent invocation output=%s err=%v", output, err)
	}
}

func TestRuntimeNestedInvocationInheritsRootSlot(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v1","routes":[{"method":"GET","pattern":"/nested","access":"public","handler":{"module":"route.js","export":"parent"},"capabilities":["log"]}]}`)
	writeFile(t, directory, "route.js", `const pg=require("pgbase"); exports.parent=()=>({nested:pg.log.info({message:"nested"})}); exports.child=()=>({ok:true});`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{Concurrency: 1, Queue: 1, AdmissionTimeout: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	output, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler,
		Capabilities: []string{"log"}, Host: nestedHost{runtime: runtime, handler: jsvm.HandlerRef{Module: "route.js", Export: "child"}}})
	if err != nil || string(output) != `{"nested":{"ok":true}}` {
		t.Fatalf("nested output=%s error=%v", output, err)
	}
}

func TestRuntimeClosesInvocationHostAfterSuccessAndInterrupt(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v1","routes":[
 {"method":"GET","pattern":"/call","access":"public","handler":{"module":"route.js","export":"call"},"capabilities":["log"]},
 {"method":"GET","pattern":"/loop","access":"public","handler":{"module":"route.js","export":"loop"}}
]}`)
	writeFile(t, directory, "route.js", `const pg=require("pgbase");exports.call=()=>pg.log.info({message:"close"});exports.loop=()=>{for(;;){}};`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{DefaultTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	first := &closingHost{}
	if _, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler, Capabilities: []string{"log"}, Host: first}); err != nil || first.closed.Load() != 1 {
		t.Fatalf("successful host closed=%d error=%v", first.closed.Load(), err)
	}
	second := &closingHost{}
	if _, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[1].Handler, Host: second, Timeout: 25 * time.Millisecond}); err == nil || second.closed.Load() != 1 {
		t.Fatalf("interrupted host closed=%d error=%v", second.closed.Load(), err)
	}
}

func TestRuntimeBoundsQueueAndCloseCancelsActiveAndWaitingCalls(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v1","routes":[
 {"method":"GET","pattern":"/block","access":"public","handler":{"module":"route.js","export":"block"},"capabilities":["log"]},
 {"method":"GET","pattern":"/loop","access":"public","handler":{"module":"route.js","export":"loop"}}
]}`)
	writeFile(t, directory, "route.js", `const pg=require("pgbase");exports.block=()=>pg.log.info({message:"block"});exports.loop=()=>{for(;;){}};`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{Concurrency: 1, Queue: 1, AdmissionTimeout: 100 * time.Millisecond, DefaultTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	host := &blockingHost{entered: make(chan struct{}), release: make(chan struct{})}
	invoke := func() error {
		_, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler, Capabilities: []string{"log"}, Host: host})
		return err
	}
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- invoke() }()
	<-host.entered
	go func() { second <- invoke() }()
	time.Sleep(20 * time.Millisecond)
	if _, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler, Capabilities: []string{"log"}, Host: host}); err == nil {
		t.Fatal("runtime accepted a call beyond the bounded queue")
	} else {
		var executionError *jsvm.Error
		if !errors.As(err, &executionError) || executionError.Code != jsvm.CodeBusy {
			t.Fatalf("queue overflow error = %v", err)
		}
	}
	close(host.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}

	loopErrors := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[1].Handler})
			loopErrors <- err
		}()
	}
	time.Sleep(20 * time.Millisecond)
	closeContext, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := runtime.Close(closeContext); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-loopErrors; err == nil {
			t.Fatal("runtime Close did not cancel an active or waiting call")
		}
	}
	if _, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler}); err == nil {
		t.Fatal("closed runtime accepted a new invocation")
	}
}

type blockingCloseHost struct {
	closingHost
	entered chan struct{}
	release chan struct{}
}

func (h *blockingCloseHost) Close() error {
	close(h.entered)
	<-h.release
	return h.closingHost.Close()
}

func TestRuntimeCloseWaitsForInvocationHostCleanup(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v1","routes":[{"method":"GET","pattern":"/test","access":"public","handler":{"module":"route.js","export":"run"}}]}`)
	writeFile(t, directory, "route.js", `exports.run=()=>({ok:true});`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	host := &blockingCloseHost{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(host.release) })
	defer release()
	invoked := make(chan error, 1)
	go func() {
		_, err := runtime.Invoke(t.Context(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler, Host: host})
		invoked <- err
	}()
	select {
	case <-host.entered:
	case <-time.After(time.Second):
		t.Fatal("invocation did not begin cleanup")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if err := runtime.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("runtime closed before host cleanup finished: %v", err)
	}
	release()
	if err := <-invoked; err != nil {
		t.Fatal(err)
	}
	if err := runtime.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type preparedInputHost struct {
	recordingHost
	input json.RawMessage
}

func (h *preparedInputHost) PrepareInput(context.Context, json.RawMessage, int64) (json.RawMessage, error) {
	return h.input, nil
}

func TestRuntimeEnforcesInputLimitAfterPreparingRequest(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v2","routes":[{"method":"POST","pattern":"/prepared","access":"public","handler":{"module":"route.js","export":"run"}}]}`)
	writeFile(t, directory, "route.js", `exports.run=(input)=>input;`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	withinLimit := json.RawMessage(`{"body":"readable text"}`)
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{MaximumInputBytes: len(withinLimit)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	invocation := jsvm.Invocation{
		Handler: bundle.Manifest().Routes[0].Handler,
		Input:   json.RawMessage(`{}`),
		Host:    &preparedInputHost{input: withinLimit},
	}
	if got, err := runtime.Invoke(t.Context(), invocation); err != nil || string(got) != string(withinLimit) {
		t.Fatalf("at input bound: got %s, err=%v", got, err)
	}
	invocation.Host = &preparedInputHost{input: json.RawMessage(`{"body":"oversize input"}`)}
	var limitErr *jsvm.Error
	if _, err := runtime.Invoke(t.Context(), invocation); !errors.As(err, &limitErr) || limitErr.Code != jsvm.CodeLimitExceeded {
		t.Fatalf("over input bound: err=%#v", err)
	}
}

func TestRuntimeInvocationAdmissionTimeoutOverridesTheRouteWait(t *testing.T) {
	directory := t.TempDir()
	writeFile(t, directory, "pgbase.scripts.json", `{"format":"pgbase.scripts/v1","routes":[
 {"method":"GET","pattern":"/busy","access":"public","handler":{"module":"route.js","export":"busy"}},
 {"method":"GET","pattern":"/ok","access":"public","handler":{"module":"route.js","export":"ok"}}
]}`)
	writeFile(t, directory, "route.js", `exports.busy=()=>{const end=Date.now()+200; while(Date.now()<end){} return {};}; exports.ok=()=>({ok:true});`)
	bundle, err := jsvm.LoadBundle(directory)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := jsvm.NewRuntime(bundle, jsvm.Limits{Concurrency: 1, AdmissionTimeout: 10 * time.Millisecond, DefaultTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = runtime.Close(context.Background()) })
	for _, test := range []struct {
		admission time.Duration
		busy      bool
	}{{0, true}, {2 * time.Second, false}} {
		done := make(chan error, 1)
		go func() {
			_, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[0].Handler})
			done <- err
		}()
		time.Sleep(50 * time.Millisecond) // let the busy call take the only slot
		_, err := runtime.Invoke(context.Background(), jsvm.Invocation{Handler: bundle.Manifest().Routes[1].Handler, AdmissionTimeout: test.admission})
		var executionError *jsvm.Error
		if got := errors.As(err, &executionError) && executionError.Code == jsvm.CodeBusy; got != test.busy {
			t.Fatalf("admission %s: err=%v, want busy=%t", test.admission, err, test.busy)
		}
		if !test.busy && err != nil {
			t.Fatalf("admission %s: %v", test.admission, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestRuntimeCloseSharesCompletionAcrossWaiters(t *testing.T) {
	runtime, handler := nativeRuntime(t, `exports.run=()=>({ok:true})`)
	host := &blockingCloseHost{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(host.release) })
	defer release()
	invoked := make(chan error, 1)
	go func() {
		_, err := runtime.Invoke(t.Context(), jsvm.Invocation{Handler: handler, Host: host})
		invoked <- err
	}()
	select {
	case <-host.entered:
	case <-time.After(time.Second):
		t.Fatal("host cleanup did not start")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for range 3 {
		if err := runtime.Close(canceled); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled shutdown: %v", err)
		}
	}
	refused := &closingHost{}
	_, err := runtime.Invoke(t.Context(), jsvm.Invocation{Handler: handler, Host: refused})
	var runtimeErr *jsvm.Error
	if !errors.As(err, &runtimeErr) || runtimeErr.Code != jsvm.CodeRuntimeClosed || refused.closed.Load() != 1 {
		t.Fatalf("invocation while draining: err=%v closes=%d", err, refused.closed.Load())
	}
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	done := make(chan error, 8)
	for range cap(done) {
		go func() { done <- runtime.Close(ctx) }()
	}
	release()
	for range cap(done) {
		if err := <-done; err != nil {
			t.Fatalf("concurrent close: %v", err)
		}
	}
	if err := <-invoked; err != nil || host.closed.Load() != 1 {
		t.Fatalf("host cleanup: err=%v closes=%d", err, host.closed.Load())
	}
}

func TestRuntimeHandlesThrowingHandlerMetadata(t *testing.T) {
	runtime, handler := nativeRuntime(t, `
        exports.run=()=>({ok:true});
        Object.defineProperty(exports.run,"pgbaseBodyLimit",{get(){throw new Error("limit unavailable")}});
        Object.defineProperty(exports.run,"pgbaseSkipSuccessActivityLog",{get(){throw new Error("logging unavailable")}});
        Object.defineProperty(exports,"broken",{get(){throw new Error("export unavailable")}});
        Object.defineProperty(exports,"recursive",{get(){return exports.recursive}});
        exports.result=()=>({get value(){return this.value}});
    `)
	for _, tc := range []struct {
		name       string
		invocation jsvm.Invocation
		code       jsvm.ErrorCode
	}{
		{"body limit", jsvm.Invocation{Handler: handler, Host: &preparedInputHost{input: json.RawMessage("{}")}}, jsvm.CodeInvalidResult},
		{"activity", jsvm.Invocation{Handler: handler, OnSkipSuccessActivityLog: func() { t.Error("activity callback should not run") }}, jsvm.CodeInvalidResult},
		{"export", jsvm.Invocation{Handler: jsvm.HandlerRef{Module: handler.Module, Export: "broken"}}, jsvm.CodeExecutionFailed},
		{"recursive export", jsvm.Invocation{Handler: jsvm.HandlerRef{Module: handler.Module, Export: "recursive"}}, jsvm.CodeExecutionFailed},
		{"recursive result", jsvm.Invocation{Handler: jsvm.HandlerRef{Module: handler.Module, Export: "result"}}, jsvm.CodeInvalidResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := runtime.Invoke(t.Context(), tc.invocation)
			var runtimeErr *jsvm.Error
			if !errors.As(err, &runtimeErr) || runtimeErr.Code != tc.code {
				t.Fatalf("error=%v, want %v", err, tc.code)
			}
		})
	}
	if _, err := runtime.Invoke(t.Context(), jsvm.Invocation{Handler: handler}); err != nil {
		t.Fatalf("ordinary call read transport-only metadata: %v", err)
	}
}
