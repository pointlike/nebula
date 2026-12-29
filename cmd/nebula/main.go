package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"nebula/internal/engine"
	"nebula/internal/forecast"
	"nebula/internal/history"
	"nebula/internal/maintenance"
	"nebula/internal/orchestration"
	"nebula/internal/runs"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "nebula:", err)
		os.Exit(1)
	}
}

// One host profile per process. Neither a pipeline nor a saved wake-up
// can choose the service's filesystem paths or enable host commands.
type grants struct {
	file       string
	extensions extensionGrants
	buildOptions
}

func (g *grants) flags(flags *flag.FlagSet) {
	g.extensions.flag(flags)
	flags.StringVar(&g.file, "file", "", "grant readText access to one UTF-8 file (up to 1 MiB)")
	flags.StringVar(&g.artifacts, "artifacts", "", "directory for immutable build snapshots and workspaces")
	flags.StringVar(&g.source, "source", "", "grant snapshot() access to a directory tree")
	g.environmentFlags(flags)
}

func (g grants) requested() bool {
	return g.file != "" || g.allowExec || g.source != "" || g.artifacts != "" || g.noCache ||
		g.containerRuntime != "" || g.network || len(g.hostOverrides) != 0 || len(g.extensions.dirs) != 0 || g.extensions.path != ""
}

func (g grants) configureRun(execution *engine.Run, logs io.Writer, pipeline string) error {
	if g.file != "" {
		path, err := filepath.Abs(g.file)
		if err != nil {
			return err
		}
		g.file = path
	}
	execution.Definition = "cli-v1:" + g.file
	execution.Steps = registry(g.file, logs)
	g.bindings = g.extensions.store
	if err := g.configure(execution, logs, pipeline); err != nil {
		return err
	}
	if err := g.extensions.register(execution); err != nil {
		return err
	}
	if execution.Definition != "cli-v1:" {
		execution.ResumeKey = fmt.Sprintf("%x", sha256.Sum256([]byte(execution.Definition)))
	}
	return nil
}

func inputFlag(f *flag.FlagSet) *string {
	var input string
	f.Func("input", "JSON pipeline input (default: schema defaults or null)", func(raw string) error {
		if !json.Valid([]byte(raw)) {
			return errors.New("expected a JSON pipeline input")
		}
		input = raw
		return nil
	})
	return &input
}

// Allow positional arguments before or after options while preserving
// flag's -x=y syntax, dash-prefixed option values and -- terminator.
func parseArgs(f *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for len(args) > 0 {
		arg := args[0]
		if arg == "--" {
			return append(pos, args[1:]...), nil
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			pos, args = append(pos, arg), args[1:]
			continue
		}
		n := 1
		if opt := f.Lookup(strings.TrimLeft(arg, "-")); opt != nil && len(args) > 1 {
			if b, ok := opt.Value.(interface{ IsBoolFlag() bool }); !ok || !b.IsBoolFlag() {
				n++
			}
		}
		if err := f.Parse(args[:n]); err != nil {
			return nil, err
		}
		args = args[n:]
	}
	return pos, nil
}

func run(ctx context.Context, args []string, out, logs io.Writer) (err error) {
	if len(args) > 0 {
		switch args[0] {
		case "dev":
			return devCommand(ctx, args[1:], os.Stdin, out, logs)
		case "describe":
			return describeCommand(ctx, args[1:], out, logs)
		case "init":
			return initProject(args[1:], out, logs)
		case "check":
			return checkCommand(ctx, args[1:], out, logs)
		case "login", "logout", "whoami", "user", "team", "service-account", "token", "grant", "revoke", "access", "audit":
			return accessCommand(ctx, args, out, logs)
		case "doctor":
			return doctorCommand(ctx, args, out, logs)
		case "extension", "extensions":
			return extensionCommand(ctx, args, out, logs)
		case "provider", "providers", "resource", "resources", "secrets":
			return bindingCommand(ctx, args, out, logs)
		case "storage", "prune", "pin", "unpin", "verify", "compact", "backup", "restore":
			return maintenanceCommand(ctx, args, out, logs)
		case "env":
			return envCommand(ctx, args[1:], out, logs)
		case "signal":
			return signalCommand(ctx, args[1:], out, logs)
		case "rerun":
			return rerunCommand(ctx, args[1:], out, logs)
		case "insights", "compare":
			return insightCommand(ctx, args, out, logs)
		case "simulate":
			return simulateCommand(ctx, args[1:], out, logs)
		case "publish":
			return publish(ctx, args[1:], out, logs)
		case "admin":
			return adminCommand(ctx, args[1:], out, logs)
		case "queue", "pool":
			return resourceCommand(ctx, args, out, logs)
		case "config":
			return configCommand(ctx, args[1:], out, logs)
		case "pipelines", "launch":
			return launchCommand(ctx, args, out, logs)
		case "agent":
			if len(args) > 1 {
				switch args[1] {
				case "enroll":
					return enrollCommand(ctx, args[2:], out, logs)
				case "inspect":
					return fleetCommand(ctx, args, out, logs)
				case "invite", "move", "enable", "disable", "revoke":
					return registrationCommand(ctx, args[1:], out, logs)
				}
			}
			return agentCommand(ctx, args[1:], logs)
		case "version", "agents", "maintenance", "upgrade", "quarantine", "unquarantine", "drain", "undrain":
			return fleetCommand(ctx, args, out, logs)
		case "cluster", "priority", "pause", "unpause", "explain", "cancel", "preempt":
			return control(ctx, args, out, logs)
		}
	}
	if len(args) > 0 && args[0] == "serve" {
		return serve(ctx, args[1:], logs)
	}
	if len(args) > 0 && args[0] == "ui" {
		return ui(ctx, args[1:], logs)
	}
	if len(args) > 0 && args[0] == "export" {
		return exportArtifact(ctx, args[1:], logs)
	}
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(logs)
	flags.Usage = func() {
		fmt.Fprintln(logs, "usage: nebula run [flags] pipeline.ts")
		fmt.Fprintln(logs, "       nebula init [DIR] [--template minimal|build|automation]")
		fmt.Fprintln(logs, "       nebula dev pipeline.ts [--from RUN --db PATH] [--fixtures FILE] [--once]")
		fmt.Fprintln(logs, "       nebula describe [FILE|DIR] [--json]")
		fmt.Fprintln(logs, "       nebula check [--json | --format human|plain|github|json] [--input JSON] [DIR|pipeline.ts]")
		fmt.Fprintln(logs, "       nebula resume --db PATH --id ID [flags] pipeline.ts")
		fmt.Fprintln(logs, "       "+rerunUsage)
		fmt.Fprintln(logs, "       nebula signal [--db PATH | --server URL] --id MESSAGE --key KEY [--data JSON] RUN NAME")
		fmt.Fprintln(logs, "       nebula inspect --db PATH --id ID [--tree [--after INVOCATION]]")
		fmt.Fprintln(logs, "       nebula env list|check [flags] [file.ts] | env inspect NAME [file.ts]")
		fmt.Fprintln(logs, "       nebula insights [--db PATH] [--since 24h] [--project NAME] [--pipeline NAME] [RUN]")
		fmt.Fprintln(logs, "       nebula compare [--db PATH] BASELINE CANDIDATE")
		fmt.Fprintln(logs, "       nebula simulate [scenario.json|scenario.ts] [--workload FILE | --db PATH | --server URL] [--json]")
		fmt.Fprintln(logs, "       nebula simulate capture [--db PATH | --server URL] [--since 7d] --out FILE")
		fmt.Fprintln(logs, "       nebula serve [--project DIR] [--listen HOST:PORT] [--db PATH | --postgres --replica NAME --no-local-exec] [grants]")
		fmt.Fprintln(logs, "       nebula login [URL] [--user NAME] | logout [URL] | whoami")
		fmt.Fprintln(logs, "       nebula user | service-account | team | token <command> [flags]")
		fmt.Fprintln(logs, "       nebula grant | revoke SUBJECT ROLE SCOPE")
		fmt.Fprintln(logs, "       nebula access list | check ACCOUNT PROJECT/PIPELINE | set SCOPE [flags] | clear SCOPE")
		fmt.Fprintln(logs, "       nebula audit [--q TEXT] [--before ID]")
		fmt.Fprintln(logs, "       nebula publish [DIR] | publish --project NAME pipeline.ts")
		fmt.Fprintln(logs, "       nebula admin check|describe|plan|apply|export|history [FILE] [flags]")
		fmt.Fprintln(logs, "       nebula queue | pool <command> [flags]")
		fmt.Fprintln(logs, "       nebula config explain PROJECT/PIPELINE | --run ID")
		fmt.Fprintln(logs, "       nebula agent enroll --server URL --name NAME --token-env VAR")
		fmt.Fprintln(logs, "       nebula agent invite|move ID --pool POOL | agent disable|enable|revoke ID")
		fmt.Fprintln(logs, "       nebula pipelines | launch [flags] PROJECT/PIPELINE")
		fmt.Fprintln(logs, "       nebula agent --connect URL [--name NAME] [--allow-exec]")
		fmt.Fprintln(logs, "       nebula extension check|test DIR | extensions | extension inspect HANDLER [--agent ID] [--since 24h]")
		fmt.Fprintln(logs, "       nebula provider check|test DIR | providers | provider inspect ALIAS")
		fmt.Fprintln(logs, "       nebula resources | secrets list | resource inspect NAME | resource check NAME --bindings FILE")
		fmt.Fprintln(logs, "       nebula agents [--pool POOL] [--label LABEL] [--unhealthy] | agent inspect ID")
		fmt.Fprintln(logs, "       nebula maintenance enter|exit ID [--wait] | maintenance plan [--pool POOL] [--batch-size N]")
		fmt.Fprintln(logs, "       nebula quarantine|unquarantine|drain|undrain ID | --pool POOL")
		fmt.Fprintln(logs, "       nebula version [--json] | upgrade check|plan|start|status|advance|abort [flags]")
		fmt.Fprintln(logs, "       nebula cluster [RUN] [--server URL] | explain RUN [--json] | priority RUN LEVEL | drain AGENT | pause QUEUE")
		fmt.Fprintln(logs, "       nebula ui [--db PATH] [--port PORT] [--artifacts DIR] [--config FILE]")
		fmt.Fprintln(logs, "       nebula export --artifacts DIR DIGEST DEST")
		fmt.Fprintln(logs, "       nebula storage [--db PATH] [--config FILE] [--older-than 30d] [--artifacts DIR] [--json]")
		fmt.Fprintln(logs, "       nebula prune [storage flags] [--apply]")
		fmt.Fprintln(logs, "       nebula pin | unpin [--db PATH] RUN")
		fmt.Fprintln(logs, "       nebula doctor --server URL [--json] | doctor|verify [--db PATH] [--artifacts DIR]")
		fmt.Fprintln(logs, "       nebula compact [--db PATH]")
		fmt.Fprintln(logs, "       nebula backup | restore [--db PATH] [--artifacts DIR] BACKUP_FILE")
		flags.PrintDefaults()
	}
	output := runOutput{raw: out}
	db := flags.String("db", "", "SQLite history file for named runs")
	id := flags.String("id", "", "unique run ID within the history file")
	var tree bool
	var after int
	if len(args) > 0 && args[0] == "inspect" {
		flags.BoolVar(&tree, "tree", false, "show the owned run tree and related runs")
		flags.IntVar(&after, "after", 0, "continue --tree after this child invocation at the selected run")
	} else {
		output.flags(flags)
	}
	jobs := flags.Int("jobs", 0, "maximum simultaneous steps (default: pipeline setting or GOMAXPROCS, minimum 2)")
	progress := flags.Bool("progress", false, "show standalone pipeline and step progress on stderr")
	previews := flags.Bool("previews", false, "store small step inputs and outputs for the dashboard")
	input := inputFlag(flags)
	moduleRoot := flags.String("module-root", "", "root for local pipeline imports (default: pipeline directory)")
	remote := flags.Bool("remote", false, "submit the module closure to the coordinator")
	server := flags.String("server", defaultServer(), "coordinator URL")
	detach := flags.Bool("detach", false, "return once the coordinator has accepted a submission")
	priority := flags.String("priority", "", "run priority (critical, high, normal, low, idle)")
	queue := flags.String("queue", "", "scheduling queue")
	var host grants
	host.flags(flags)
	flags.BoolVar(&host.noCache, "no-cache", false, "skip cache reads and writes for new build commands")
	timeout := flags.Duration("timeout", 0, "execution timeout per turn (default: pipeline setting or 30s)")
	if len(args) == 0 || (args[0] != "run" && args[0] != "resume" && args[0] != "inspect") {
		flags.Usage()
		if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
			return flag.ErrHelp
		}
		return fmt.Errorf("unknown command %q", args[0])
	}
	pos, err := parseArgs(flags, args[1:])
	if err != nil {
		return err
	}
	output.ID = *id
	if output.asJSON {
		defer func() { err = output.writeJSON(err) }()
	}
	inspect := args[0] == "inspect"
	if (inspect && len(pos) != 0) || (!inspect && len(pos) != 1) {
		flags.Usage()
		return fmt.Errorf("invalid arguments for %s", args[0])
	}
	if *jobs < 0 || *jobs > orchestration.MaxJobs {
		return fmt.Errorf("--jobs must be 1–%d or zero for automatic sizing", orchestration.MaxJobs)
	}
	if *timeout <= 0 && hasFlag(flags, "timeout") {
		return errors.New("--timeout must be positive")
	}
	if *progress && (*remote || inspect) {
		return errors.New("--progress requires a standalone run or resume")
	}
	if *remote {
		if args[0] != "run" || hasFlag(flags, "db") || host.requested() {
			return errors.New("remote runs use the coordinator's database and host grants")
		}
		return submit(ctx, *server, pos[0], *moduleRoot, *input, *priority, *queue, *jobs, *timeout, hasFlag(flags, "jobs"), *previews, *detach, &output)
	}
	if hasFlag(flags, "server") {
		return errors.New("--server requires --remote")
	}
	if *detach || *priority != "" || *queue != "" {
		return errors.New("queue, priority and detach require --remote")
	}
	if !inspect && engine.IsChildID(*id) {
		return errors.New("child run IDs are reserved; resume the owning parent instead")
	}
	if *jobs == 0 && hasFlag(flags, "jobs") {
		*jobs = max(2, runtime.GOMAXPROCS(0))
	}
	execution := engine.Run{ID: *id, Resume: args[0] == "resume", Parallelism: *jobs, Private: !*previews}
	logs = &lockedWriter{out: logs}
	if err := host.extensions.load(logs, false); err != nil {
		return err
	}
	var service runs.Service
	if *db != "" || *id != "" || args[0] != "run" {
		if *db == "" || *id == "" {
			return fmt.Errorf("provide both --db and --id for a named run")
		}
		open := history.OpenExisting
		if args[0] == "run" {
			open = history.Open
		}
		store, err := open(ctx, *db)
		if err != nil {
			return err
		}
		defer store.Close()
		service.Store = store
		host.journal = store
		if inspect {
			if tree {
				return inspectTree(ctx, store, *id, after, out)
			}
			if after != 0 {
				return errors.New("--after requires --tree")
			}
			detail, err := service.Inspect(ctx, *id, true)
			if err != nil {
				return fmt.Errorf("run %q: %w", *id, err)
			}
			encoder := json.NewEncoder(out)
			encoder.SetIndent("", "  ")
			// A standalone database may never have had a dashboard attached.
			// Warm only recent missing statistics, outside the execution path.
			if (detail.Status == "running" || detail.Status == engine.Waiting) && len(detail.Nodes) > 0 {
				warm, stop := context.WithTimeout(ctx, 100*time.Millisecond)
				_ = store.ProjectRecent(warm, detail.Nodes[0].Name)
				stop()
			}
			now := time.Now()
			observer := forecast.Observer{Profiles: forecast.New(store), Identity: store.RunIdentity}
			prediction := observer.Predict(ctx, *id, &detail, now.UnixMicro(), func(ctx context.Context, child string) (runs.Detail, error) {
				return service.Inspect(ctx, child, false)
			})
			return encoder.Encode(struct {
				engine.Trace
				runs.Execution
				runs.WallTime
				Forecast *forecast.Prediction `json:"forecast,omitempty"`
			}{detail.Trace, detail.Execution, detail.Measure(now), prediction})
		}
		release, err := store.Claim(*id)
		if err != nil {
			return err
		}
		defer release()
	}
	if err := host.configureRun(&execution, logs, pos[0]); err != nil {
		return err
	}
	release, err := host.acquireArtifacts(ctx, *db, &execution)
	if err != nil {
		return err
	}
	defer release()
	ctx, flush := recordStandalone(ctx, service, &execution, logs)
	defer flush()
	if *progress {
		enableProgress(&execution, logs)
	}
	return output.standalone(orchestration.ExecutePortableFile(ctx, pos[0], *moduleRoot, json.RawMessage(*input), execution, *timeout))
}

func (g grants) acquireArtifacts(ctx context.Context, db string, execution *engine.Run) (func(), error) {
	if g.artifacts == "" || execution.Verify == nil {
		return func() {}, nil
	}
	if db != "" {
		if err := maintenance.RegisterStore(ctx, db, g.artifacts, false); err != nil {
			return nil, err
		}
	}
	return maintenance.AcquireStore(g.artifacts)
}

func recordStandalone(ctx context.Context, service runs.Service, execution *engine.Run, logs io.Writer) (context.Context, func()) {
	if service.Store == nil {
		return ctx, func() {}
	}
	ctx, flush := service.Record(ctx, execution)
	return ctx, func() {
		if err := flush(); err != nil {
			fmt.Fprintln(logs, "monitor:", err)
		}
	}
}

// The engine's error channel is the source of truth. In particular a
// successful pipeline can return a perfect copy of any of these envelopes.
type runResult struct {
	Status string          `json:"status"`
	ID     string          `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	*engine.WaitingError
	Error *runFailure `json:"error,omitempty"`
}

type runFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func executionResult(id string, result json.RawMessage, err error) runResult {
	var waiting *engine.WaitingError
	if errors.As(err, &waiting) {
		return runResult{ID: id, Status: engine.Waiting, WaitingError: waiting}
	}
	if err != nil {
		return runResult{ID: id, Status: "failed", Error: &runFailure{"execution_failed", err.Error()}}
	}
	if len(result) == 0 {
		result = json.RawMessage("null")
	}
	return runResult{ID: id, Status: "passed", Result: result}
}

type runOutput struct {
	raw    io.Writer
	asJSON bool
	runResult
}

func (o *runOutput) flags(f *flag.FlagSet) {
	f.BoolVar(&o.asJSON, "json", false, "write the execution status and result or error as JSON")
}

// Called once on return after parsing flags, including early setup failures.
// A dry run writes its own plan and has no execution status.
func (o *runOutput) writeJSON(err error) error {
	if o.Status == "" {
		if err == nil {
			return nil
		}
		o.Status, o.Error = "failed", &runFailure{"command_failed", err.Error()}
	}
	if writeErr := json.NewEncoder(o.raw).Encode(o.runResult); writeErr != nil {
		return errors.Join(err, writeErr)
	}
	return err
}

func (o *runOutput) standalone(result json.RawMessage, err error) error {
	o.runResult = executionResult(o.ID, result, err)
	if o.WaitingError != nil {
		if o.asJSON {
			return nil
		}
		o.ID = "" // Preserve the original standalone wait receipt.
		return json.NewEncoder(o.raw).Encode(o.runResult)
	}
	if o.asJSON || err != nil {
		return err
	}
	_, err = fmt.Fprintln(o.raw, string(result))
	return err
}

func builtinSteps(logs io.Writer) engine.Registry {
	return engine.Registry{
		"sha256": engine.Step(func(_ context.Context, text string) (string, error) {
			return fmt.Sprintf("%x", sha256.Sum256([]byte(text))), nil
		}),
		"lineCount": engine.Step(func(_ context.Context, text string) (int, error) {
			n := strings.Count(text, "\n")
			if text != "" && !strings.HasSuffix(text, "\n") {
				n++
			}
			return n, nil
		}),
		"log": engine.Step(func(ctx context.Context, message string) (any, error) {
			_, err := fmt.Fprintln(engine.LogWriter(ctx, "log", logs), message)
			return nil, err
		}),
	}
}

func registry(file string, logs io.Writer) engine.Registry {
	steps := builtinSteps(logs)
	if file != "" {
		// The host supplies the path. Pipeline input never selects a host file.
		steps["readText"] = engine.Step(func(_ context.Context, _ any) (string, error) {
			f, err := os.Open(file)
			if err != nil {
				return "", err
			}
			defer f.Close()
			const limit = 1 << 20
			data, err := io.ReadAll(io.LimitReader(f, limit+1))
			if err != nil {
				return "", err
			}
			if len(data) > limit || !utf8.Valid(data) {
				return "", fmt.Errorf("expected UTF-8 text up to 1 MiB")
			}
			return string(data), nil
		})
	}
	return steps
}
