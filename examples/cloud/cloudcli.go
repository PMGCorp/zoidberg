package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/shell"
)

// run makes the executor the three CLIs run through: the real one, with the
// tool's own environment (so the CLI finds its credentials the way it does for
// you). A test replaces it with a fake and restores it with t.Cleanup, so the
// test runs this tool's own steps.
var run = func() shell.Executor { return shell.Exec{} }

// cloudCLI runs one CLI against one place. where holds the flags that name that
// place, such as --context, --profile and --project, and every call starts with
// them: a run never uses whichever context, profile or project is current.
type cloudCLI struct {
	exec  shell.Executor
	bin   string
	where []string
}

// argv is the command line for args: the CLI, the flags that name the place, then args.
func (c cloudCLI) argv(args ...string) []string {
	return append([]string{c.bin}, append(slices.Clone(c.where), args...)...)
}

// out runs the CLI with args and returns what it prints. A command that fails,
// for any reason, is an error and never "not done": a check that read an
// unreachable cluster as "the Deployment is missing" would create it again.
func (c cloudCLI) out(ctx context.Context, args ...string) (string, error) {
	stdout, stderr, err := c.exec.Run(ctx, c.bin, append(slices.Clone(c.where), args...)...)
	if err != nil {
		// A real command's error already holds its stderr; a runner's may not.
		if msg := strings.TrimSpace(string(stderr)); msg != "" && !strings.Contains(err.Error(), msg) {
			err = fmt.Errorf("%w: %s", err, msg)
		}
		return "", fmt.Errorf("%s %s: %w", c.bin, args[0], err)
	}
	return strings.TrimSpace(string(stdout)), nil
}

// cloudStep is a step of functions, so a check can read what the CLI prints
// and tell "not done" from "couldn't tell". A step with no apply only checks.
type cloudStep struct {
	name  string
	doc   string
	check func(ctx context.Context) (bool, error)
	apply func(ctx context.Context) error
}

func (s *cloudStep) Name() string { return s.name }

func (s *cloudStep) Check(ctx context.Context, _ *engine.Env) (bool, error) { return s.check(ctx) }

func (s *cloudStep) Apply(ctx context.Context, _ *engine.Env) error {
	if s.apply == nil {
		return errors.New(s.name + " only checks") // not reached: its check fails or waits instead
	}
	return s.apply(ctx)
}

// Doc says what the step checks and does, for docs.
func (s *cloudStep) Doc() string { return s.doc }
