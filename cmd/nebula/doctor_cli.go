package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"nebula/internal/fleet"
)

func doctorCommand(ctx context.Context, args []string, out, logs io.Writer) error {
	f := flag.NewFlagSet("doctor", flag.ContinueOnError)
	f.SetOutput(logs)
	server := f.String("server", "", "check a live coordinator (administrator)")
	asJSON := f.Bool("json", false, "print live findings as JSON")
	f.String("db", "runs.db", "offline SQLite history file")
	f.String("artifacts", "", "offline artifact directory")
	f.Bool("postgres", false, "operate offline on NEBULA_POSTGRES_URL")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	// A saved login or NEBULA_SERVER must never switch a local check to live.
	if !hasFlag(f, "server") && !hasFlag(f, "json") {
		return maintenanceCommand(ctx, args, out, logs)
	}
	if *server == "" || f.NArg() != 0 || hasFlag(f, "db") || hasFlag(f, "artifacts") || hasFlag(f, "postgres") {
		return errors.New("usage: nebula doctor --server URL [--json] (omit offline storage flags)")
	}
	base, err := coordinatorURL(*server)
	if err != nil {
		return err
	}
	key, err := coordinatorToken(base)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var report fleet.Diagnostics
	if err := credentialRequest(ctx, base, "/api/doctor", key, nil, &report); err != nil {
		return fmt.Errorf("doctor: check the coordinator URL and administrator access: %w", err)
	}
	if len(report.Findings) == 0 {
		return errors.New("doctor: empty report from coordinator")
	}
	failed := false
	text := bufio.NewWriter(out)
	for _, v := range report.Findings {
		switch v.Level {
		case "ok", "warning":
		case "error":
			failed = true
		default:
			return errors.New("doctor: invalid finding level")
		}
		if !*asJSON {
			fmt.Fprintf(text, "%-7s %s: %s\n", v.Level, v.Check, v.Detail)
			if v.Remedy != "" {
				fmt.Fprintln(text, "        "+v.Remedy)
			}
		}
	}
	if *asJSON {
		if err := json.NewEncoder(out).Encode(report); err != nil {
			return err
		}
	} else if err := text.Flush(); err != nil {
		return err
	}
	if failed {
		return errors.New("doctor: one or more live checks failed")
	}
	return nil
}
