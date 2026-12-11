package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/grafana/sobek"
	"nebula/internal/environment"
)

// Environments evaluates only the entry's module declarations. Do not start
// the pipeline, resolve images, install execution hooks or retain the VM.
// Environments created inside a pipeline are visible in run history instead.
func Environments(ctx context.Context, entry, root string) ([]environment.Spec, error) {
	dir, rel, err := openEntry(entry, root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	// A definitions module need not export a default pipeline. Use the
	// ordinary confined import path from an unaddressable virtual entry.
	path, _ := json.Marshal("./" + rel)
	p, err := moduleLoader{
		fsys: dir.FS(), entry: ":environments.ts",
		source: `import ` + string(path) + `; export default () => {}`,
	}.bundle()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	vm, unhandled, stop := newVM(ctx)
	defer stop()
	text, _ := sobek.AssertFunction(vm.Get("String"))
	specs := []environment.Spec{}
	seen := make(map[string]int)
	if err := vm.Set("__nebulaEnvironment", func(call sobek.FunctionCall) sobek.Value {
		data, ok := call.Argument(0).(sobek.String)
		if !ok || data.Length() > 1024 {
			panic(vm.NewTypeError("invalid environment declaration"))
		}
		var spec environment.Spec
		if json.Unmarshal([]byte(data.String()), &spec) != nil || spec.Pin != nil {
			panic(vm.NewTypeError("invalid environment declaration"))
		}
		if err := spec.Validate(); err != nil {
			panic(vm.NewTypeError(err.Error()))
		}
		if i, ok := seen[spec.Name]; ok {
			if !specs[i].Equal(spec) {
				panic(vm.NewTypeError(fmt.Sprintf("conflicting definitions for environment %q", spec.Name)))
			}
		} else {
			if len(specs) == 1024 {
				panic(vm.NewTypeError("too many environment declarations"))
			}
			seen[spec.Name] = len(specs)
			specs = append(specs, spec)
		}
		return sobek.Undefined()
	}); err != nil {
		return nil, err
	}
	_, err = vm.RunProgram(p.code)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, definitionError(text, err)
	}
	if len(unhandled) != 0 {
		return nil, errors.New("unhandled promise rejection during environment discovery")
	}
	slices.SortFunc(specs, func(a, b environment.Spec) int { return strings.Compare(a.Name, b.Name) })
	return specs, nil
}
