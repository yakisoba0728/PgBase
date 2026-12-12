package jsvm_test

import (
	"context"
	"encoding/json"
	"errors"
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
