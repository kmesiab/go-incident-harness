// incident investigates an incident using an explicitly configured worker and model.
package main

import (
	"context"
	"encoding/json"
	"errors"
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
func execute(ctx context.Context, args []string, out, errOut io.Writer) error {
	a, e := parseArgs(args, out, errOut)
	if e != nil || a.help {
		return e
	}
	if a.command == cmdReport || a.command == cmdReplay {
		return readStored(ctx, a, out)
	}
	c, e := config.Load(a.config)
	if e != nil {
		return e
	}
	svc, e := application.New(c)
	if e != nil {
		return e
	}
	switch a.command {
	case cmdValidate:
		_, e = fmt.Fprintln(out, "configuration valid")
		return e
	case cmdRun:
		_, e := svc.Run(ctx, application.RunRequest{
			Event:   a.event,
			Task:    a.task,
			Approve: engine.CommandApproval(os.Stdin, errOut),
			OnStarted: func(id string) error {
				_, err := fmt.Fprintf(out, "run_id=%s\n", id)
				return err
			},
			OnFinished: func(id, status string) error {
				_, err := fmt.Fprintf(out, "run_id=%s status=%s\n", id, status)
				return err
			},
		})
		return e
	default:
		return errors.New("unknown subcommand")
	}
}

func readStored(ctx context.Context, a arguments, out io.Writer) error {
	cfg, err := config.LoadMemory(a.config)
	if err != nil {
		return err
	}
	if a.command == cmdReport {
		report, err := application.Report(ctx, cfg, a.runID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, report)
		return err
	}
	events, err := application.Replay(ctx, cfg, a.runID)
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
