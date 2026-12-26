package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/kmesiab/go-incident-harness/internal/application"
)

const (
	cmdValidate = "validate"
	cmdRun      = "run"
	cmdReport   = "report"
	cmdReplay   = "replay"
	usage       = "usage: incident {validate|run|report|replay} [flags]"
)

type arguments struct {
	command, config, event, task, runID string
	help                                bool
}

// parseArgs handles all CLI syntax without reading config or opening services.
func parseArgs(args []string, out, errOut io.Writer) (arguments, error) {
	var a arguments
	if len(args) == 0 {
		return a, errors.New(usage)
	}
	a.command = args[0]
	switch a.command {
	case "help", "--help", "-h":
		if len(args) != 1 {
			return a, errors.New("help takes no arguments")
		}
		_, err := fmt.Fprintln(out, usage)
		a.help = true
		return a, err
	case cmdValidate, cmdRun, cmdReport, cmdReplay:
	default:
		return a, errors.New("unknown subcommand")
	}
	fs := flag.NewFlagSet(a.command, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.StringVar(&a.config, "config", "harness.yaml", "operator YAML configuration")
	switch a.command {
	case cmdRun:
		fs.StringVar(&a.event, "event", "", "incident JSON file")
		fs.StringVar(&a.task, "task", "", "incident assignment")
	case cmdReport, cmdReplay:
		fs.StringVar(&a.runID, "run-id", "", "independent run identifier")
	}
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			a.help = true
			return a, nil
		}
		return a, err
	}
	if fs.NArg() != 0 {
		return a, errors.New("unexpected positional arguments")
	}
	switch a.command {
	case cmdRun:
		if (a.event == "") == (a.task == "") {
			return a, errors.New("exactly one of --event and --task required")
		}
	case cmdReport, cmdReplay:
		if !application.ValidRunID(a.runID) {
			return a, errors.New("valid --run-id required")
		}
	}
	return a, nil
}
