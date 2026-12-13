package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"

	"github.com/grafana/sobek"

	"nebula/internal/engine"
)

// By the time the resolver declares a task, promise assimilation may have
// lost the author's stack. Capture at creation, then attach the site when
// the resolver first starts the task, before it awaits any dependencies.
// The resolver still owns sharing, declaration order and all promise jobs.
const devRuntime = `
	export const hooks = globalThis
	export function bindTasks(_, create) {
		const lazy = create()
		return (kind, name, inputs, run, handler) => {
			const record = hooks.__nebulaDevSite()
			return lazy(kind, name, inputs, (id, values) => {
				record?.(id)
				return run(id, values)
			}, handler)
		}
	}
` + embeddedPipelines

// CompileDev uses the local loader with a private SDK binding. Neither the
// instrumentation nor its hook is present in production bundles or VMs.
func CompileDev(filename, root string) (*Program, error) {
	sdk := maps.Clone(sdkModules)
	sdk[runtimeModule] = devRuntime
	p, err := compileLocal(filename, root, sdk)
	if err != nil {
		return nil, err
	}
	if err := p.snapshot().checkSources(); err != nil {
		return nil, err
	}
	return p, nil
}

// DevSources returns a copy of the exact source closure, relative to the
// module root. The portable loader's synthetic export mappings aren't files.
func (p *Program) DevSources() map[string]string {
	sources := p.snapshot().Sources
	maps.DeleteFunc(sources, func(name, _ string) bool {
		return strings.HasPrefix(name, "node_modules/.exports/")
	})
	return sources
}

// DevVM is a single-owner, effect-free promise pump. The caller supplies
// every result, including waits and child runs, and must call Close.
type DevVM struct {
	ctx     context.Context
	stop    func() bool
	next    engine.Advance
	input   json.RawMessage
	program *Program
	sites   map[engine.ID]*DiagnosticError
	lines   map[string][]string
}

// DevVM starts a fresh VM without a registry, journal or execution engine.
// Compile with CompileDev to enable call sites. For a child, pass the
// parent's command input and the incremented depth.
func (p *Program) DevVM(ctx context.Context, id string, input json.RawMessage, depth int) (*DevVM, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(input) != 0 && !json.Valid(input) {
		return nil, errors.New("expected a JSON pipeline input")
	}
	if depth < 0 || depth > engine.MaxChildDepth {
		return nil, errors.New("invalid child depth")
	}
	vm, unhandled, stop := newVM(ctx)
	d := &DevVM{
		ctx: ctx, stop: stop, program: p,
		sites: make(map[engine.ID]*DiagnosticError), lines: make(map[string][]string),
	}
	// Module-level handles can be created during initialization. Keep only
	// a mapped site on each handle, never the stack or a list of unused tasks.
	capture := func(sobek.FunctionCall) sobek.Value {
		var stack [12]sobek.StackFrame
		site := p.locations.lookup(vm.CaptureCallStack(len(stack), stack[:0]), nil)
		if site == nil {
			return sobek.Undefined()
		}
		return vm.ToValue(func(call sobek.FunctionCall) sobek.Value {
			// Bound the index to the debugger's invocation budget even
			// if a single turn creates more tasks than it can process.
			id := engine.ID(call.Argument(0).ToInteger())
			if id > 0 && id <= 100000 {
				d.sites[id] = site
			}
			return sobek.Undefined()
		})
	}
	if err := vm.GlobalObject().DefineDataProperty("__nebulaDevSite", vm.ToValue(capture), sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE); err != nil {
		stop()
		return nil, err
	}
	run := engine.Run{ID: id, Input: bytes.Clone(input), ChildDepth: depth}
	next, err := p.bindVM(ctx, vm, unhandled, &run)
	if err != nil {
		stop()
		return nil, d.diagnose(err)
	}
	d.next, d.input = next, run.Input
	return d, nil
}

// Input returns the JSON passed into the entry, including bindVM's default
// for omitted input ({} with a schema, null otherwise).
func (d *DevVM) Input() json.RawMessage { return bytes.Clone(d.input) }

// Advance starts with nil, then accepts completed mock results in delivery order.
func (d *DevVM) Advance(results []engine.Result) (engine.Turn, error) {
	if d.next == nil {
		return engine.Turn{}, errors.New("dev VM is closed")
	}
	if err := d.ctx.Err(); err != nil {
		return engine.Turn{}, err
	}
	turn, err := d.next(results)
	if d.ctx.Err() != nil {
		return engine.Turn{}, d.ctx.Err()
	}
	return turn, d.diagnose(err)
}

func (d *DevVM) diagnose(err error) error {
	err = d.program.diagnose(err)
	if diag, ok := err.(*DiagnosticError); ok {
		d.excerpt(diag)
	}
	return err
}

// Location returns the original task creation site, or nil if unavailable.
func (d *DevVM) Location(id engine.ID) *DiagnosticError {
	site := d.sites[id]
	if site == nil {
		return nil
	}
	loc := *site
	d.excerpt(&loc)
	return &loc
}

// Index files on first use, from the captured closure even if the user
// edited the file while stopped at a breakpoint.
func (d *DevVM) excerpt(loc *DiagnosticError) {
	lines := d.lines[loc.File]
	if lines == nil {
		m := d.program.modules
		source := m.source
		if loc.File != m.entry {
			raw, ok := m.imports.Load(loc.File)
			if !ok {
				return
			}
			source = raw.(string)
		}
		lines = strings.Split(source, "\n")
		d.lines[loc.File] = lines
	}
	if loc.Line > 0 && loc.Line <= len(lines) {
		loc.LineText = strings.TrimSuffix(lines[loc.Line-1], "\r")
	}
}

// Close stops cancellation tracking and releases the VM and its locations.
func (d *DevVM) Close() {
	if d.stop != nil {
		d.stop()
		*d = DevVM{}
	}
}
