package jsvm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/dop251/goja"
	"github.com/dop251/goja/parser"
	"github.com/dop251/goja_nodejs/require"
)

// Every bootstrap, validation and invocation owns a fresh VM. Its interruption
// callback must finish before the state used by native modules is discarded.
type scriptVM struct {
	runtime       *Runtime
	vm            *goja.Runtime
	modules       *require.RequireModule
	state         *callState
	stopInterrupt func() bool
	interrupted   chan struct{}
}

func (r *Runtime) openValidationVM(ctx context.Context, format string) (*scriptVM, error) {
	state := &callState{ctx: ctx, capabilities: map[string]bool{}, hostCalls: &atomic.Int64{}, limits: r.limits}
	return r.openVM(state, format)
}

func (r *Runtime) openVM(state *callState, format string) (*scriptVM, error) {
	vm := goja.New()
	if r.initializer != nil {
		if err := r.initializer(vm); err != nil {
			return nil, fmt.Errorf("initialize JavaScript VM: %w", err)
		}
	}
	vm.SetMaxCallStackSize(r.limits.MaximumCallStack)
	vm.SetParserOptions(parser.WithDisableSourceMaps)
	r.states.Store(vm, state)
	session := &scriptVM{runtime: r, vm: vm, state: state}
	defer func() {
		if session.stopInterrupt == nil {
			r.states.Delete(vm)
		}
	}()
	session.modules = r.registry.Enable(vm)
	switch format {
	case ManifestFormat:
	case LegacyManifestFormat:
		if err := r.installPocketBaseGlobals(vm, state); err != nil {
			return nil, fmt.Errorf("initialize legacy JavaScript bindings: %w", err)
		}
	default:
		return nil, errors.New("unsupported JavaScript runtime format")
	}

	session.interrupted = make(chan struct{})
	session.stopInterrupt = context.AfterFunc(state.ctx, func() {
		defer close(session.interrupted)
		vm.Interrupt(state.ctx.Err())
	})
	return session, nil
}

func (session *scriptVM) close() {
	if !session.stopInterrupt() {
		<-session.interrupted
	}
	session.runtime.states.Delete(session.vm)
}

// Reading a JavaScript property can execute a getter. Try returns script
// exceptions but deliberately rethrows the VM's interruption and stack
// limits. Convert those two signals at the Go boundary as well.
func (session *scriptVM) readProperties(read func()) (err error) {
	defer func() {
		switch cause := recover().(type) {
		case nil:
		case *goja.InterruptedError:
			err = cause
		case *goja.StackOverflowError:
			err = cause
		default:
			panic(cause)
		}
	}()
	if exception := session.vm.Try(read); exception != nil {
		return exception
	}
	return nil
}

// Keep the final middleware-wrapped function and its metadata together.
type scriptHandler struct {
	call  goja.Callable
	value goja.Value
}

func (session *scriptVM) resolveHandler(module, export string) (scriptHandler, error) {
	if strings.HasPrefix(export, registeredExportPrefix) {
		set, err := session.runBootstrap(false)
		if err != nil {
			return scriptHandler{}, err
		}
		return set.handlers[export], nil
	}
	exports, err := session.modules.Require(virtualRoot + "/" + module)
	if err != nil {
		return scriptHandler{}, err
	}
	var value goja.Value
	if exception := session.readProperties(func() { value = exports.ToObject(session.vm).Get(export) }); exception != nil {
		return scriptHandler{}, exception
	}
	call, _ := goja.AssertFunction(value)
	return scriptHandler{call: call, value: value}, nil
}

func (r *Runtime) invoke(state *callState, invocation Invocation) (json.RawMessage, error) {
	ref := invocation.Handler
	module, err := r.bundle.canonicalModule(ref.Module)
	if err != nil {
		return nil, &Error{Code: CodeExecutionFailed, cause: err}
	}
	session, err := r.openVM(state, r.bundle.manifest.Format)
	if err != nil {
		return nil, &Error{Code: CodeExecutionFailed, cause: err}
	}
	defer session.close()
	handler, err := session.resolveHandler(module, ref.Export)
	if err != nil {
		return nil, session.executionError(err)
	}
	if handler.call == nil {
		return nil, &Error{Code: CodeExecutionFailed, cause: fmt.Errorf("export %q is not a function", ref.Export)}
	}
	input, err := session.prepareInput(invocation, handler.value)
	if err != nil {
		return nil, err
	}
	result, err := handler.call(goja.Undefined(), input)
	if err != nil {
		return nil, session.executionError(err)
	}
	return session.encodeResult(result)
}

func (session *scriptVM) executionError(err error) error {
	state := session.state
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) || state.ctx.Err() != nil {
		return invocationContextError(state.ctx)
	}
	return &Error{Code: CodeExecutionFailed, PublicError: publicAPIError(session.vm, state, err, state.limits.MaximumJSONDepth), cause: err}
}

func (session *scriptVM) prepareInput(invocation Invocation, handler goja.Value) (goja.Value, error) {
	vm, state := session.vm, session.state
	input := invocation.Input
	if preparer, ok := state.host.(InputPreparer); ok {
		limit, err := session.bodyLimit(invocation.Handler, handler)
		if err != nil {
			return nil, session.invalidResult(err)
		}
		input, err = preparer.PrepareInput(state.ctx, input, limit)
		if err != nil {
			var tooLarge inputTooLarge
			if errors.As(err, &tooLarge) && tooLarge.InputTooLarge() {
				return nil, &Error{Code: CodeLimitExceeded, cause: err}
			}
			return nil, &Error{Code: CodeInvalidResult, cause: err}
		}
		if len(input) > state.limits.MaximumInputBytes {
			return nil, &Error{Code: CodeLimitExceeded}
		}
	}
	if skip := invocation.OnSkipSuccessActivityLog; skip != nil {
		var marked bool
		if exception := session.readProperties(func() { marked = javaScriptHandlerSkipsSuccessActivityLog(vm, handler) }); exception != nil {
			return nil, session.invalidResult(exception)
		}
		if marked {
			skip()
		}
	}
	value, err := decodeValue(vm, input, state.limits.MaximumJSONDepth)
	if err != nil {
		return nil, &Error{Code: CodeInvalidResult, cause: err}
	}
	if object, ok := value.(*goja.Object); ok && session.runtime.bundle.manifest.Format == LegacyManifestFormat {
		state.requestHandle = vm.NewObject()
		state.responseHandle = vm.NewObject()
		if err := object.Set("request", state.requestHandle); err != nil {
			return nil, &Error{Code: CodeInvalidResult, cause: err}
		}
		if err := object.Set("response", state.responseHandle); err != nil {
			return nil, &Error{Code: CodeInvalidResult, cause: err}
		}
	}
	return value, nil
}

func (session *scriptVM) bodyLimit(ref HandlerRef, handler goja.Value) (int64, error) {
	var limit int64
	var err error
	if exception := session.readProperties(func() { limit, err = javaScriptHandlerBodyLimit(session.vm, handler) }); exception != nil {
		return 0, exception
	}
	if err != nil {
		return 0, err
	}
	key := ref.Module + "\x00" + ref.Export
	cache := &session.runtime.bodyLimits
	if limit > 0 {
		cache.Store(key, limit)
	} else if cached, ok := cache.Load(key); ok {
		limit = cached.(int64)
	}
	return limit, nil
}

func (session *scriptVM) invalidResult(err error) error {
	if _, interrupted := err.(*goja.InterruptedError); interrupted {
		return invocationContextError(session.state.ctx)
	}
	return &Error{Code: CodeInvalidResult, cause: err}
}

func (session *scriptVM) encodeResult(result goja.Value) (json.RawMessage, error) {
	var encoded json.RawMessage
	var err error
	if exception := session.readProperties(func() {
		if isThenable(result) {
			err = errors.New("Promise and thenable results are not supported")
			return
		}
		encoded, err = encodeValue(result, session.state.limits.MaximumJSONDepth)
	}); exception != nil {
		return nil, session.invalidResult(exception)
	}
	if err != nil {
		return nil, session.invalidResult(err)
	}
	if len(encoded) > session.state.limits.MaximumOutputBytes {
		return nil, &Error{Code: CodeLimitExceeded}
	}
	return encoded, nil
}

func isThenable(value goja.Value) bool {
	object, ok := value.(*goja.Object)
	if !ok {
		return false
	}
	_, async := goja.AssertFunction(object.Get("then"))
	return async
}

func javaScriptHandlerBodyLimit(vm *goja.Runtime, handler goja.Value) (int64, error) {
	if handler == nil || goja.IsUndefined(handler) || goja.IsNull(handler) {
		return 0, nil
	}
	value := handler.ToObject(vm).Get("pgbaseBodyLimit")
	if value == nil || goja.IsUndefined(value) || goja.IsNull(value) {
		return 0, nil
	}
	limit := value.ToInteger()
	if limit < 1 || limit > 1<<31-1 || value.ToFloat() != float64(limit) {
		return 0, errors.New("invalid JavaScript body limit")
	}
	return limit, nil
}

func javaScriptHandlerSkipsSuccessActivityLog(vm *goja.Runtime, handler goja.Value) bool {
	if handler == nil || goja.IsUndefined(handler) || goja.IsNull(handler) {
		return false
	}
	value := handler.ToObject(vm).Get("pgbaseSkipSuccessActivityLog")
	return value != nil && value.ToBoolean()
}
