package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"uuid"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/store"
)

// unlockAction breaks the lock held on an action's directory, for --unlock: a
// run that crashed in a store whose locks outlive their holders, or a holder
// that is known to be gone and whose lease hasn't run out. The break is
// recorded in the history, with who did it, whose lock it was and why.
func unlockAction(cmd *cobra.Command, g *globals, st store.Store, key string, things []thing, unseen error, path []string, tgt *target, values Values, reason, change string) error {
	ctx := cmd.Context()
	dir := st.Dir(key)
	u, ok := dir.(store.Unlocker)
	if !ok {
		return withCode(ExitUsage, errors.New("this tool keeps its state in a local directory, where a lock ends with the run that holds it: there is nothing to unlock. A run that seems stuck is a process still running; stop it"))
	}
	record := func(did string) error {
		line := auditLine{User: operator(), Params: values, Reason: reason, Change: change, Error: operator() + " " + did}
		if tgt != nil {
			line.Target = tgt.name
		}
		return writeUnlock(ctx, dir, line)
	}
	held, err := u.Unlock(ctx)
	if err != nil {
		err = fmt.Errorf("unlock %s: %w", dir, err)
		if held != "" { // its run was, or may have been, cut off, which the history says
			if werr := record(fmt.Sprintf("did not finish unlocking the lock held by %s: %v", held, err)); werr != nil {
				err = fmt.Errorf("%w; that couldn't be recorded in the history: %w", err, werr)
			}
		}
		return withCode(ExitFailed, err)
	}
	name := strings.Join(path, " ")
	if tgt != nil {
		name += " on " + tgt.name
	}
	out := cmd.OutOrStdout()
	if unseen != nil {
		defer fmt.Fprintf(out, "warning: %s\n", printable.Line(fmt.Sprintf("the things it locks weren't looked at: %v; a lock of one ends by itself within 3 minutes", unseen)))
	}
	// The run's lock and the things' end at different moments after a crash, so
	// the things are looked at whether or not the run's was still held.
	broke, holders, unfinished, err := unlockThings(ctx, g, st, key, things, out)
	if held == "" && len(broke) == 0 && unfinished == "" {
		if err != nil {
			return withCode(ExitFailed, err)
		}
		fmt.Fprintf(out, "%s isn't locked\n", printable.Line(name))
		return nil
	}
	var did []string // what the history says was done
	var said string  // what the person is told was unlocked
	switch {
	case held != "":
		what := fmt.Sprintf("broke the lock held by %s", held)
		said = fmt.Sprintf("unlocked %s: it was held by %s", name, held)
		if len(broke) > 0 {
			what += "; also of " + strings.Join(broke, ", ")
			said += "; unlocked " + strings.Join(broke, ", ") + " too"
		}
		did = append(did, what)
	case len(broke) > 0:
		did = append(did, fmt.Sprintf("broke the lock of %s held by %s", strings.Join(broke, ", "), strings.Join(holders, ", ")))
		said = fmt.Sprintf("unlocked %s: it was held by %s", strings.Join(broke, ", "), strings.Join(holders, ", "))
	}
	if unfinished != "" {
		did = append(did, fmt.Sprintf("did not finish unlocking %s: %v", unfinished, err))
	}
	if werr := record(strings.Join(did, "; ")); werr != nil {
		werr = fmt.Errorf("the lock of %s was changed, but that couldn't be recorded in the history: %w", dir, werr)
		return withCode(ExitFailed, errors.Join(err, werr))
	}
	if said != "" {
		fmt.Fprintln(out, printable.Line(said))
	}
	if err != nil {
		return withCode(ExitFailed, err)
	}
	return nil
}

// unlockThings breaks the lock of each thing whose record says the run at key
// holds it, and says of the others that they are left. It gives the labels of
// those it broke and who held them. unfinished names a thing whose holder was
// fenced although its lock stayed, which err then says why.
func unlockThings(ctx context.Context, g *globals, st store.Store, key string, things []thing, out io.Writer) (broke, holders []string, unfinished string, err error) {
	for _, t := range things {
		dir := st.Dir(t.key)
		held := dir.Held(ctx)
		if held == nil {
			continue
		}
		rec, rerr := readThing(ctx, dir)
		h := rec.Holder
		switch {
		case rerr == nil && h != nil && h.Key == key:
			u, ok := dir.(store.Unlocker)
			if !ok {
				continue
			}
			who, err := u.Unlock(ctx)
			if err != nil {
				if who != "" {
					unfinished = fmt.Sprintf("the lock of %s held by %s", t.label, who)
				}
				return broke, holders, unfinished, fmt.Errorf("unlock %s: %w", t.label, err)
			}
			if who != "" {
				broke, holders = append(broke, t.label), append(holders, who)
			}
		case !errors.Is(held, store.ErrLocked):
			return broke, holders, "", fmt.Errorf("unlock %s: %w", t.label, held)
		case rerr == nil && h != nil:
			fmt.Fprintln(out, printable.Line(fmt.Sprintf("%s was not unlocked: %s holds it, started by %s. If that run is gone: %s", t.label, h.describe(), h.who(), unlockCommand(g, *h))))
		default:
			fmt.Fprintln(out, printable.Line(fmt.Sprintf("%s was not unlocked: it is held by a run that has not said which; if it is gone, the lock ends by itself within 3 minutes", t.label)))
		}
	}
	return broke, holders, "", nil
}

// writeUnlock records a broken lock as a run of its own, with the result
// "unlocked".
func writeUnlock(ctx context.Context, dir store.Dir, line auditLine) error {
	line.Time = now().UTC().Truncate(time.Second)
	line.RunID = uuid.New().String()
	line.Run, line.Result = "unlocked", "unlocked"
	data, err := json.Marshal(line)
	if err != nil {
		return err
	}
	a, err := dir.Audit().Appender(ctx, line.RunID)
	if err != nil {
		return err
	}
	return errors.Join(a.Append(data), a.Close())
}
