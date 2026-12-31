package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// Keep the local commands visible without requiring an engine configuration.
var usage = []string{
	"chat-value policy.json report.json ...   Compare chat quality, speed and usage offline",
	"market-changes before.json after.json    Compare two saved catalogs offline",
	"market-import models.dev snapshot.json   Convert a saved models.dev catalog",
	"market-import openrouter snapshot.json   Convert a saved OpenRouter catalog",
	"market-candidates rules.json catalog.json   Shortlist models offline",
	"market-update rules.json last.json       Fetch models.dev and update a saved catalog",
	"judge-sample -records records -batch 1   Sample a complete group of draft verdicts",
}

func commandHelp(args []string, out io.Writer) (bool, error) {
	if len(args) != 2 || (args[1] != "-h" && args[1] != "--help") {
		return false, nil
	}
	shown := false
	for _, line := range usage {
		if strings.HasPrefix(line, args[0]+" ") {
			if _, err := fmt.Fprintln(out, "kturbine", line); err != nil {
				return true, err
			}
			shown = true
		}
	}
	return shown, nil
}

func engineHelp(flags *flag.FlagSet, out io.Writer) error {
	var text strings.Builder
	text.WriteString("Check coding agent changes and compare the results that were kept.\n\n")
	for _, line := range usage {
		fmt.Fprintln(&text, "  kturbine", line)
	}
	text.WriteString("\nEngine commands need reviewed settings. A task starts an agent even without -draft.\n")
	text.WriteString("  kturbine -config settings.json -report\n\n")
	flags.SetOutput(&text)
	flags.PrintDefaults()
	_, err := io.WriteString(out, text.String())
	return err
}

func checkActions(flags *flag.FlagSet) error {
	var actions []string
	var missing string
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "task", "repeat", "config", "add-lane":
			if strings.TrimSpace(f.Value.String()) == "" {
				missing = f.Name
			}
		default:
			if f.Value.String() == "false" {
				return
			}
		}
		if f.Name != "config" {
			actions = append(actions, "-"+f.Name)
		}
	})
	if missing != "" {
		return fmt.Errorf("-%s needs a value. Run kturbine -h", missing)
	}
	switch strings.Join(actions, " ") {
	case "", "-create", "-add-lane", "-task", "-draft -task", "-judge", "-judge-preview", "-report", "-repeat", "-repeat -report":
		return nil
	case "-draft":
		return errors.New("-draft requires -task task.json")
	default:
		return fmt.Errorf("cannot combine %s. Choose one action, -task with -draft, or -report with -repeat", strings.Join(actions, " "))
	}
}
