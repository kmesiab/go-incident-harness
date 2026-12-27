// incident investigates an incident using an explicitly configured worker and model.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/kmesiab/go-incident-harness/internal/application"
	"github.com/kmesiab/go-incident-harness/internal/config"
	"github.com/kmesiab/go-incident-harness/internal/engine"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := execute(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "incident:", err)
		os.Exit(1)
	}
}

const usage = "usage: incident {validate|run|report|replay} [flags]"

func execute(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	cmd := args[0]
	flags := flag.NewFlagSet(cmd, flag.ContinueOnError)
	flags.SetOutput(errOut)
	path := flags.String("config", "harness.yaml", "operator YAML configuration")
	var req application.RunRequest
	var id string
	switch cmd {
	case "help", "--help", "-h":
		if len(args) != 1 {
			return errors.New(usage)
		}
		_, err := fmt.Fprintln(out, usage)
		return err
	case "run":
		flags.StringVar(&req.Event, "event", "", "incident JSON file")
		flags.StringVar(&req.Task, "task", "", "incident assignment")
	case "report", "replay":
		flags.StringVar(&id, "run-id", "", "independent run identifier")
	case "validate":
	default:
		return errors.New(usage)
	}
	switch err := flags.Parse(args[1:]); {
	case err == flag.ErrHelp:
		return nil
	case err != nil:
		return err
	case flags.NArg() != 0:
		return errors.New("unexpected positional arguments")
	case cmd == "report" || cmd == "replay":
		return readStored(ctx, *path, cmd, id, out)
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	if cmd == "validate" {
		_, err = fmt.Fprintln(out, "configuration valid")
		return err
	}
	req.Approve = engine.CommandApproval(os.Stdin, errOut)
	req.OnStarted = func(id string) error {
		_, err := fmt.Fprintf(out, "run_id=%s\n", id)
		return err
	}
	result, err := application.Run(ctx, cfg, req)
	if result.RunID != "" {
		_, writeErr := fmt.Fprintf(out, "run_id=%s status=%s\n", result.RunID, result.Status)
		err = errors.Join(err, writeErr)
	}
	return err
}
func readStored(ctx context.Context, path, cmd, id string, out io.Writer) error {
	dbPath, err := config.LoadStoragePath(path)
	if err != nil {
		return err
	}
	if cmd == "report" {
		report, err := application.Report(ctx, dbPath, id)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, report)
		return err
	}
	events, err := application.Replay(ctx, dbPath, id)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	for _, event := range events {
		if err := enc.Encode(event); err != nil {
			return err
		}
	}
	return nil
}
