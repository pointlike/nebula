package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/project"
)

func configCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	usage := errors.New("usage: nebula config explain PROJECT/PIPELINE | --run ID [--json] [--server URL]")
	if len(args) == 0 || args[0] != "explain" {
		return usage
	}
	f := flag.NewFlagSet("config explain", flag.ContinueOnError)
	f.SetOutput(logs)
	server := f.String("server", defaultServer(), "coordinator URL")
	asJSON := f.Bool("json", false, "write compact JSON")
	run := f.String("run", "", "explain a recorded admission instead of a future launch")
	revision := f.String("revision", "", "preview this pipeline revision")
	queue := f.String("queue", "", "preview a queue override")
	priority := f.String("priority", "", "preview a priority override")
	jobs := f.Int("jobs", 0, "preview a parallelism override")
	timeout := f.Duration("timeout", 0, "preview a timeout override")
	pos, err := parseArgs(f, args[1:])
	if err != nil {
		return err
	}
	q := url.Values{}
	if *run != "" {
		if len(pos) > 0 || hasFlag(f, "revision") || hasFlag(f, "queue") || hasFlag(f, "priority") || hasFlag(f, "jobs") || hasFlag(f, "timeout") {
			return usage
		}
		q.Set("run", *run)
	} else {
		if len(pos) != 1 || hasFlag(f, "run") {
			return usage
		}
		name, key, _ := strings.Cut(pos[0], "/")
		if !project.ValidID(name) || !project.ValidID(key) {
			return usage
		}
		if *jobs < 0 || *timeout != 0 && *timeout < time.Millisecond {
			return errors.New("invalid parallelism or timeout")
		}
		q.Set("pipeline", pos[0])
		for k, v := range map[string]string{"revision": *revision, "priority": *priority, "queue": *queue} {
			if v != "" {
				q.Set(k, v)
			}
		}
		if *jobs != 0 {
			q.Set("jobs", strconv.Itoa(*jobs))
		}
		if *timeout != 0 {
			q.Set("timeoutMs", strconv.FormatInt(timeout.Milliseconds(), 10))
		}
	}
	path := configurationPath + "?" + q.Encode()
	if *asJSON {
		return client(ctx, *server, path, nil, out)
	}
	data, err := coordinatorResponse(ctx, *server, path, nil)
	if err != nil {
		return err
	}
	defer data.Close()
	var c catalog.Configuration
	if err := json.NewDecoder(data).Decode(&c); err != nil {
		return err
	}
	return printConfiguration(out, c)
}

func printConfiguration(out io.Writer, c catalog.Configuration) error {
	if c.Run != "" {
		fmt.Fprintf(out, "Run %s · recorded at admission", c.Run)
	} else {
		fmt.Fprint(out, "Launch preview")
	}
	if c.Scope != "" {
		fmt.Fprintf(out, " · %s @ %s", c.Scope, c.Revision)
	}
	fmt.Fprintf(out, " · config v%d\n", c.Version)
	if c.Blocked != "" {
		fmt.Fprintln(out, "Blocked:", c.Blocked)
	}
	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "SETTING\tREQUESTED\tEFFECTIVE\tSOURCE\tCONSTRAINTS")
	row := func(name string, requested, effective any, source string, constraints []string) {
		fmt.Fprintf(w, "%s\t%v\t%v\t%s\t%s\n", name, requested, effective, source, strings.Join(constraints, "; "))
	}
	row("Queue", c.Queue.Requested, c.Queue.Effective, c.Queue.Source, c.Queue.Constraints)
	row("Priority", c.Priority.Requested, c.Priority.Effective, c.Priority.Source, c.Priority.Constraints)
	row("Jobs", c.Jobs.Requested, c.Jobs.Effective, c.Jobs.Source, c.Jobs.Constraints)
	row("Timeout", time.Duration(c.TimeoutMs.Requested)*time.Millisecond, time.Duration(c.TimeoutMs.Effective)*time.Millisecond, c.TimeoutMs.Source, c.TimeoutMs.Constraints)
	row("Identity", c.Identity.Requested, c.Identity.Effective, c.Identity.Source, c.Identity.Constraints)
	return w.Flush()
}
