package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

// How often runs watch reads the history again: every watchEvery, or every
// watchShared for the list of runs of a shared store, where a list costs many
// requests; and never more often than a tenth of the time it spends reading.
var (
	watchEvery  = 10 * time.Second
	watchShared = time.Minute
)

const (
	watchSlowest = 5 * time.Minute // the longest wait after errors
	watchTimeout = 2 * time.Minute // one read
)

func runsWatchCmd(g *globals) *cobra.Command {
	var filter runsFilter
	cmd := &cobra.Command{
		Use:   "watch [run]",
		Short: "Show runs on a full screen that reads them again; nothing is changed from it",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			q, err := filter.query(cmd)
			if err != nil {
				return err
			}
			in, inFile := cmd.InOrStdin().(*os.File)
			out, outFile := cmd.OutOrStdout().(*os.File)
			if !inFile || !outFile || !term.IsTerminal(int(in.Fd())) || !term.IsTerminal(int(out.Fd())) || os.Getenv("TERM") == "dumb" {
				return withCode(ExitUsage, fmt.Errorf("runs watch needs a terminal that can draw a screen: use '%[1]s runs' and '%[1]s runs show <run>'", g.tool))
			}
			st, err := g.openStore(cmd.Context())
			if err != nil {
				return withCode(ExitUsage, err)
			}
			kind, _, _ := g.stateSetting()
			rd := &runReader{g: g, st: st, q: q, steps: map[string][]engine.Step{}, commands: map[string]string{}}
			v := &view{tool: g.tool, base: commandBase(g), filtered: q.action != "" || q.target != "" || q.keep != nil}
			every := watchEvery
			if kind != "" && *g.stateDir == "" {
				every = watchShared
			}
			if len(args) == 1 {
				r, err := findRun(cmd.Context(), st, args[0])
				if err != nil {
					return err
				}
				v.open = new(rd.watched(cmd.Context(), r))
				v.read = time.Now()
			}
			return watchScreen(cmd.Context(), in, out, v, rd, every)
		},
	}
	filter.register(cmd.Flags())
	return cmd
}

// findRun is the one run whose ID begins with id.
func findRun(ctx context.Context, st store.Store, id string) (*runInfo, error) {
	match, err := readRuns(ctx, st, runQuery{
		keep:  func(r *runInfo) bool { return strings.HasPrefix(r.ID, id) },
		lines: true,
	}, io.Discard) // the read of the list says what it skips
	switch {
	case err != nil:
		return nil, err
	case len(match) == 0:
		return nil, withCode(ExitUsage, fmt.Errorf("no run %q", id))
	case len(match) > 1:
		return nil, withCode(ExitUsage, fmt.Errorf("%q is the start of %d runs' IDs; give more of it", id, len(match)))
	}
	return match[0], nil
}

// commandBase is the tool with the flags that a command printed for it needs.
func commandBase(g *globals) string {
	args := []string{g.tool}
	if *g.stateDir != "" {
		args = append(args, "--state-dir", *g.stateDir)
	}
	if *g.config != "" {
		args = append(args, "--config", *g.config)
	}
	for i, a := range args {
		args[i] = shellQuote(a)
	}
	return strings.Join(args, " ")
}

// runReader reads what the screen shows. One goroutine uses it at a time.
type runReader struct {
	g    *globals
	st   store.Store
	q    runQuery
	warn bytes.Buffer
	// steps and commands are worked out once for each run shown: a tool's
	// Build and targets file are the team's own code.
	steps    map[string][]engine.Step
	commands map[string]string
}

// reading is what one read gave: the list of runs, or the one asked for.
type reading struct {
	list    []watched
	of      string // the ID of the run asked for, or "" for the list
	one     *watched
	isList  bool
	at      time.Time
	took    time.Duration
	warning string
	err     error
}

// read reads the run of, or the list of runs when of is nil.
func (rd *runReader) read(ctx context.Context, of *runInfo) reading {
	ctx, cancel := context.WithTimeout(ctx, watchTimeout)
	defer cancel()
	start := time.Now()
	out := reading{isList: of == nil}
	rd.warn.Reset()
	if of == nil {
		q := rd.q
		q.lines = true
		runs, err := readRuns(ctx, rd.st, q, &rd.warn)
		out.err = err
		for _, r := range runs {
			out.list = append(out.list, rd.watched(ctx, r))
		}
	} else {
		out.of = of.ID
		runs, err := readAudit(ctx, rd.st, auditLog{key: of.log, action: of.path},
			runQuery{limit: 1, lines: true, keep: func(r *runInfo) bool { return r.ID == of.ID }},
			stateRunID(ctx, rd.st.Dir(of.log)), &rd.warn)
		switch {
		case errors.Is(err, fs.ErrNotExist) || err == nil && len(runs) == 0:
			out.err = errGone
		case err != nil:
			out.err = err
		default:
			out.one = new(rd.watched(ctx, runs[0]))
		}
	}
	if out.err == nil {
		out.err = ctx.Err()
	}
	out.at, out.took = time.Now(), time.Since(start)
	out.warning, _, _ = strings.Cut(rd.warn.String(), "\n")
	return out
}

// watched adds to r what the screen says of it.
func (rd *runReader) watched(ctx context.Context, r *runInfo) watched {
	r, lock := probe(ctx, rd.st, r)
	w := watched{r: r}
	if ranThrough(r.Result) && r.process() == "" {
		return w
	}
	key := r.ID + " " + r.process()
	steps, ok := rd.steps[key]
	if !ok {
		steps = rd.g.stepsOf(r.Action, r.Target, r.process(), r.Params)
		rd.steps[key] = steps
	}
	w.steps = steps
	w.now = r.now(lock, steps)
	if r.Resumable {
		command, ok := rd.commands[r.ID]
		if !ok {
			command = resumeCommand(rd.g, r)
			rd.commands[r.ID] = command
		}
		w.resume = command
	}
	return w
}

// errGone is what reading an opened run gives when the history no longer has it.
var errGone = errors.New("the run is no longer in the history")

// nextRead is how long after a read the next one is: every, longer when reading
// takes long, and after errors twice as long as the last wait, up to a limit.
func nextRead(every, took, last time.Duration, failed bool) time.Duration {
	wait := max(every, 10*took)
	if failed {
		wait = min(max(wait, 2*last), watchSlowest)
	}
	return wait
}

// watchHook is where a test makes the screen's goroutines panic or hang.
var watchHook = func(string) {}

type panicKey struct{}

// restoringOnPanic is what a goroutine of the screen defers, so that a panic on
// it doesn't leave the terminal as the screen had it.
func restoringOnPanic(ctx context.Context) func() {
	restore, _ := ctx.Value(panicKey{}).(func())
	return func() {
		if restore == nil {
			return
		}
		if p := recover(); p != nil {
			restore()
			panic(p)
		}
	}
}
