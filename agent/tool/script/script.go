// Package script executes small, synchronous JavaScript function bodies over
// a deliberately narrow host API.
package script

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/dop251/goja"
	"github.com/dop251/goja/parser"
)

const (
	ContractVersion         = 1
	defaultMaxSourceBytes   = 1024 * 1024
	defaultMaxOutputBytes   = 128 * 1024
	defaultMaxCallStackSize = 1024
	wrappedSourceLineOffset = 1
)

type Config struct {
	MaxSourceBytes   int
	MaxOutputBytes   int
	MaxCallStackSize int
}

type Source struct {
	Name string
	Code string
}

type Program struct {
	compiled *goja.Program
	name     string
}

type Call struct {
	Name      string
	Arguments json.RawMessage
}

type Outcome struct {
	Tool      string          `json:"tool"`
	OK        bool            `json:"ok"`
	Status    string          `json:"status"`
	Output    json.RawMessage `json:"output"`
	Truncated bool            `json:"truncated"`
	Artifacts []Artifact      `json:"artifacts"`
	Reason    string          `json:"reason"`
}

type Artifact struct {
	ID           string `json:"id"`
	ReadablePath string `json:"readable_path,omitempty"`
	ContentType  string `json:"content_type,omitempty"`
	Complete     bool   `json:"complete"`
}

type Host interface {
	CallTools(context.Context, []Call) ([]Outcome, error)
}

type Diagnostic struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
}

type Failure struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Column  int    `json:"column,omitempty"`
}

type RunResult struct {
	Value   json.RawMessage `json:"value,omitempty"`
	Logs    []string        `json:"logs,omitempty"`
	Failure *Failure        `json:"failure,omitempty"`
}

type Engine struct{ config Config }

func NewEngine(config Config) (*Engine, error) {
	if config.MaxSourceBytes == 0 {
		config.MaxSourceBytes = defaultMaxSourceBytes
	}
	if config.MaxOutputBytes == 0 {
		config.MaxOutputBytes = defaultMaxOutputBytes
	}
	if config.MaxCallStackSize == 0 {
		config.MaxCallStackSize = defaultMaxCallStackSize
	}
	if config.MaxSourceBytes < 0 || config.MaxOutputBytes < 0 || config.MaxCallStackSize < 0 {
		return nil, errors.New("script engine limits must be positive")
	}
	return &Engine{config: config}, nil
}

func (engine *Engine) Compile(ctx context.Context, source Source) (Program, []Diagnostic) {
	if engine == nil {
		return Program{}, []Diagnostic{{Kind: "script_engine_unavailable", Message: "Script engine is unavailable."}}
	}
	if ctx != nil && ctx.Err() != nil {
		return Program{}, []Diagnostic{{Kind: "script_cancelled", Message: "Script compilation was cancelled."}}
	}
	if !utf8.ValidString(source.Code) {
		return Program{}, []Diagnostic{{Kind: "script_source_invalid", Message: "Script source must be valid UTF-8.", Path: source.Name}}
	}
	if len(source.Code) > engine.config.MaxSourceBytes {
		return Program{}, []Diagnostic{{Kind: "script_source_limit", Message: fmt.Sprintf("Script source exceeds the configured %d byte limit.", engine.config.MaxSourceBytes), Path: source.Name}}
	}
	name := strings.TrimSpace(source.Name)
	if name == "" {
		name = "script.js"
	}
	maxLine := strings.Count(source.Code, "\n") + 1
	parsed, err := parser.ParseFile(nil, name, "(function(ctx, input) { \"use strict\";\n"+source.Code+"\n})", 0)
	if err != nil {
		return Program{}, []Diagnostic{compileDiagnostic(name, err, maxLine)}
	}
	compiled, err := goja.CompileAST(parsed, true)
	if err != nil {
		return Program{}, []Diagnostic{compileDiagnostic(name, err, maxLine)}
	}
	return Program{compiled: compiled, name: name}, nil
}

func (engine *Engine) Run(ctx context.Context, program Program, host Host, input json.RawMessage) (result RunResult, err error) {
	defer func() {
		if value := recover(); value != nil {
			result, err = RunResult{}, fmt.Errorf("script engine panic: %v", value)
		}
	}()
	if engine == nil {
		return RunResult{}, errors.New("script engine is unavailable")
	}
	if program.compiled == nil {
		return RunResult{}, errors.New("script program is not compiled")
	}
	if host == nil {
		return RunResult{}, errors.New("script host is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if len(input) == 0 {
		input = json.RawMessage(`{}`)
	}
	if !json.Valid(input) {
		return RunResult{}, errors.New("script input is not valid JSON")
	}
	if ctx.Err() != nil {
		return RunResult{Failure: &Failure{Kind: "script_cancelled", Message: "Script execution was cancelled.", Path: program.name}}, nil
	}

	rt := goja.New()
	rt.SetMaxCallStackSize(engine.config.MaxCallStackSize)
	jsonParse, jsonStringify, freeze, err := runtimeBuiltins(rt)
	if err != nil {
		return RunResult{}, err
	}
	inputVal, err := jsonParse(goja.Undefined(), rt.ToValue(string(input)))
	if err != nil {
		return RunResult{}, fmt.Errorf("prepare script input: %w", err)
	}

	logs := &boundedLogs{limit: engine.config.MaxOutputBytes}
	var hostErr error
	ctxVal, err := buildContext(rt, jsonParse, jsonStringify, freeze, host, ctx, logs, &hostErr)
	if err != nil {
		return RunResult{}, err
	}
	watchDone, watchExited := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watchExited)
		defer func() { _ = recover() }()
		select {
		case <-ctx.Done():
			rt.Interrupt(context.Cause(ctx))
		case <-watchDone:
		}
	}()
	defer func() { close(watchDone); <-watchExited }()

	fnVal, runErr := rt.RunProgram(program.compiled)
	if runErr != nil {
		return scriptRunFailure(ctx, program.name, runErr, logs.values()), nil
	}
	fn, ok := goja.AssertFunction(fnVal)
	if !ok {
		return RunResult{}, errors.New("compiled script did not produce a function")
	}
	value, callErr := fn(goja.Undefined(), ctxVal, inputVal)
	if hostErr != nil {
		return RunResult{}, hostErr
	}
	if callErr != nil {
		return scriptRunFailure(ctx, program.name, callErr, logs.values()), nil
	}
	encoded := json.RawMessage(`null`)
	if !goja.IsUndefined(value) {
		if encoded, err = stringifyJSON(jsonStringify, value); err != nil {
			return RunResult{Logs: logs.values(), Failure: &Failure{Kind: "script_result_invalid", Message: err.Error(), Path: program.name}}, nil
		}
	}
	if len(encoded) > engine.config.MaxOutputBytes {
		return RunResult{Logs: logs.values(), Failure: &Failure{
			Kind: "script_output_limit", Message: fmt.Sprintf("Script result exceeds the configured %d byte limit.", engine.config.MaxOutputBytes), Path: program.name,
		}}, nil
	}
	return RunResult{Value: append(json.RawMessage(nil), encoded...), Logs: logs.values()}, nil
}

func compileDiagnostic(name string, err error, maxLine int) Diagnostic {
	d := Diagnostic{Kind: "script_compile_failed", Message: err.Error(), Path: name}
	var parseErrs parser.ErrorList
	if errors.As(err, &parseErrs) && len(parseErrs) != 0 && parseErrs[0] != nil {
		d.Message = parseErrs[0].Message
		d.Line, d.Column = min(maxLine, max(1, parseErrs[0].Position.Line-wrappedSourceLineOffset)), parseErrs[0].Position.Column
		return d
	}
	var syntax *goja.CompilerSyntaxError
	if errors.As(err, &syntax) && syntax != nil {
		d.Message = syntax.Message
		if syntax.File != nil {
			pos := syntax.File.Position(syntax.Offset)
			d.Line, d.Column = min(maxLine, max(1, pos.Line-wrappedSourceLineOffset)), pos.Column
		}
	}
	return d
}

func scriptRunFailure(ctx context.Context, name string, err error, logs []string) RunResult {
	f := &Failure{Kind: "script_runtime_failed", Message: err.Error(), Path: name}
	var interrupted *goja.InterruptedError
	if errors.As(err, &interrupted) || (ctx != nil && ctx.Err() != nil) {
		f.Kind, f.Message = "script_cancelled", "Script execution was cancelled."
		return RunResult{Logs: logs, Failure: f}
	}
	var exc *goja.Exception
	if errors.As(err, &exc) && exc != nil {
		for _, frame := range exc.Stack() {
			if pos := frame.Position(); pos.Filename == name && pos.Line > wrappedSourceLineOffset {
				f.Line, f.Column = pos.Line-wrappedSourceLineOffset, pos.Column
				break
			}
		}
	}
	return RunResult{Logs: logs, Failure: f}
}

type boundedLogs struct {
	limit, used int
	truncated   bool
	items       []string
}

func (logs *boundedLogs) add(msg string) {
	if logs == nil || logs.truncated || logs.limit <= logs.used {
		return
	}
	msg = strings.ToValidUTF8(msg, "\uFFFD")
	if rem := logs.limit - logs.used; len(msg) > rem {
		msg = msg[:rem]
		for len(msg) > 0 && !utf8.ValidString(msg) {
			msg = msg[:len(msg)-1]
		}
		logs.truncated = true
	}
	logs.items = append(logs.items, msg)
	logs.used += len(msg)
}

func (logs *boundedLogs) values() []string { return append([]string(nil), logs.items...) }

func runtimeBuiltins(rt *goja.Runtime) (parse, stringify, freeze goja.Callable, err error) {
	jsonObj := rt.Get("JSON").ToObject(rt)
	parse, ok1 := goja.AssertFunction(jsonObj.Get("parse"))
	stringify, ok2 := goja.AssertFunction(jsonObj.Get("stringify"))
	freeze, ok3 := goja.AssertFunction(rt.Get("Object").ToObject(rt).Get("freeze"))
	if !ok1 || !ok2 || !ok3 {
		return nil, nil, nil, errors.New("JavaScript JSON/Object builtins are unavailable")
	}
	return parse, stringify, freeze, nil
}

func buildContext(rt *goja.Runtime, jsonParse, jsonStringify, freeze goja.Callable, host Host, hostCtx context.Context, logs *boundedLogs, hostErr *error) (goja.Value, error) {
	toJS := func(v any) goja.Value {
		raw, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		val, err := jsonParse(goja.Undefined(), rt.ToValue(string(raw)))
		if err != nil {
			panic(rt.NewGoError(err))
		}
		return val
	}
	invokeHost := func(reqs []Call) []Outcome {
		outcomes, err := host.CallTools(hostCtx, reqs)
		if err != nil {
			*hostErr = err
			panic(rt.NewGoError(err))
		}
		if len(outcomes) != len(reqs) {
			err := fmt.Errorf("script host returned %d outcomes for %d calls", len(outcomes), len(reqs))
			*hostErr = err
			panic(rt.NewGoError(err))
		}
		return outcomes
	}
	callFn := func(c goja.FunctionCall) goja.Value {
		req, invalid := decodeCall(rt, jsonStringify, c.Argument(0), c.Argument(1))
		if invalid != nil {
			return toJS(invalidOutcome(req.Name, invalid.Error()))
		}
		return toJS(invokeHost([]Call{req})[0])
	}
	parallelFn := func(c goja.FunctionCall) goja.Value {
		reqs, slots, err := decodeParallel(rt, jsonStringify, c.Argument(0))
		if err != nil {
			return toJS([]Outcome{invalidOutcome("", err.Error())})
		}
		outcomes := invokeHost(reqs)
		ordered := make([]Outcome, len(slots))
		for i, s := range slots {
			if s.invalid == nil {
				ordered[i] = outcomes[s.requestIndex]
			} else {
				ordered[i] = s.outcome
			}
		}
		return toJS(ordered)
	}
	logFn := func(c goja.FunctionCall) goja.Value {
		v := c.Argument(0)
		if goja.IsUndefined(v) || goja.IsNull(v) {
			logs.add("")
		} else if _, callable := goja.AssertFunction(v); callable {
			panic(rt.NewTypeError("ctx.log(message) requires a string"))
		} else {
			logs.add(v.String())
		}
		return goja.Undefined()
	}
	frozenObj := func(props map[string]goja.Value) (*goja.Object, error) {
		obj := rt.NewObject()
		if err := obj.SetPrototype(nil); err != nil {
			return nil, err
		}
		for k, v := range props {
			if err := obj.DefineDataProperty(k, v, goja.FLAG_FALSE, goja.FLAG_FALSE, goja.FLAG_TRUE); err != nil {
				return nil, err
			}
		}
		if _, err := freeze(goja.Undefined(), obj); err != nil {
			return nil, err
		}
		return obj, nil
	}
	tools, err := frozenObj(map[string]goja.Value{"call": rt.ToValue(callFn), "parallel": rt.ToValue(parallelFn)})
	if err != nil {
		return nil, fmt.Errorf("create ctx.tools: %w", err)
	}
	ctxObj, err := frozenObj(map[string]goja.Value{"tools": tools, "log": rt.ToValue(logFn)})
	if err != nil {
		return nil, fmt.Errorf("create script context: %w", err)
	}
	return ctxObj, nil
}

type outcomeSlot struct {
	requestIndex int
	invalid      error
	outcome      Outcome
}

func decodeParallel(rt *goja.Runtime, stringify goja.Callable, value goja.Value) ([]Call, []outcomeSlot, error) {
	obj, ok := value.(*goja.Object)
	if !ok || obj.ClassName() != "Array" {
		return nil, nil, errors.New("ctx.tools.parallel(calls) requires an array")
	}
	length := obj.Get("length").ToInteger()
	if length < 0 || length > math.MaxInt32 {
		return nil, nil, errors.New("ctx.tools.parallel(calls) has an invalid length")
	}
	reqs, slots := make([]Call, 0, length), make([]outcomeSlot, int(length))
	for i := range slots {
		item, ok := obj.Get(fmt.Sprintf("%d", i)).(*goja.Object)
		if !ok || item.ClassName() != "Object" {
			slots[i] = outcomeSlot{invalid: errors.New("parallel item must be {tool, input}"), outcome: invalidOutcome("", "parallel item must be {tool, input}")}
			continue
		}
		req, invalid := decodeCall(rt, stringify, item.Get("tool"), item.Get("input"))
		if invalid != nil {
			slots[i] = outcomeSlot{invalid: invalid, outcome: invalidOutcome(req.Name, invalid.Error())}
			continue
		}
		slots[i].requestIndex = len(reqs)
		reqs = append(reqs, req)
	}
	return reqs, slots, nil
}

func decodeCall(rt *goja.Runtime, stringify goja.Callable, nameVal, inputVal goja.Value) (Call, error) {
	name, ok := nameVal.Export().(string)
	name = strings.TrimSpace(name)
	req := Call{Name: name}
	if !ok || name == "" {
		return req, errors.New("tool name must be a non-empty string")
	}
	if goja.IsUndefined(inputVal) {
		inputVal = rt.NewObject()
	}
	encoded, err := stringifyJSON(stringify, inputVal)
	if err != nil {
		return req, fmt.Errorf("tool input is not JSON-compatible: %w", err)
	}
	req.Arguments = encoded
	return req, nil
}

func stringifyJSON(stringify goja.Callable, value goja.Value) (json.RawMessage, error) {
	if _, callable := goja.AssertFunction(value); callable {
		return nil, errors.New("functions are not JSON-compatible")
	}
	if obj, ok := value.(*goja.Object); ok && obj.ExportType() == reflect.TypeOf((*goja.Promise)(nil)) {
		return nil, errors.New("Promise values are not supported")
	}
	encoded, err := stringify(goja.Undefined(), value)
	if err != nil {
		return nil, err
	}
	if goja.IsUndefined(encoded) {
		return nil, errors.New("value is not JSON-compatible")
	}
	text, ok := encoded.Export().(string)
	if !ok || !json.Valid([]byte(text)) {
		return nil, errors.New("JSON.stringify returned an invalid value")
	}
	return json.RawMessage(text), nil
}

func invalidOutcome(name, message string) Outcome {
	raw, _ := json.Marshal(message)
	return Outcome{Tool: name, Status: "error", Output: raw, Reason: "invalid_arguments"}
}
