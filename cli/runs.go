package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"encoding/json/v2"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/expected"
	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/store"
)

// auditLine is one line of an action's audit log (see engine): a step's
// result, or the start or end of one invocation of a run.
type auditLine struct {
	Time   time.Time `json:"time"`
	RunID  string    `json:"run_id"`
	Step   string    `json:"step,omitempty"`
	Result string    `json:"result,omitempty"`
	Error  string    `json:"error,omitempty"`
	// Expected and Found are what a not done check said, on a failed or parked
	// step's line.
	Expected string            `json:"expected,omitempty"`
	Found    string            `json:"found,omitempty"`
	Params   map[string]string `json:"params,omitempty"`
	Target   string            `json:"target,omitempty"`
	Run      string            `json:"run,omitempty"`
	Resume   bool              `json:"resume,omitzero"`
	Reason   string            `json:"reason,omitempty"`
	// Change is the change ticket the invocation was made under, on a start line.
	Change string `json:"change,omitempty"`
	// Standard is on the start line of an invocation made as a standard change, without a plan.
	Standard bool `json:"standard,omitzero"`
	// RecoveryTime is on a start line: the objective the target set for the action then.
	RecoveryTime string `json:"recovery_time,omitempty"`
	// OutsideWindow is on the start line of an invocation that began
	// outside its target's maintenance window, with --outside-window.
	OutsideWindow bool   `json:"outside_window,omitzero"`
	User          string `json:"user,omitempty"`
	// Identity, UserID and Account are on a start line and on the line of an
	// answer: who the service behind the store says the credentials belong to.
	Identity string `json:"identity,omitempty"`
	UserID   string `json:"userid,omitempty"`
	Account  string `json:"account,omitempty"`
	// Note is on a start line: how the invocation was allowed to start, when
	// that isn't a reason (see engine.Options.Note).
	Note string `json:"note,omitempty"`
	// Who is on the awaiting line of a step another person confirms: who may.
	// Via is "confirm" on the line a person writes to answer it, and
	// ConfirmedBy is on the run's own line of a step they confirmed: who.
	Who string `json:"who,omitempty"`
	// Ask is on the awaiting line of a step whose answers are kept under their
	// writers' names: the token an answer must carry.
	Ask string `json:"ask,omitempty"`
	Via string `json:"via,omitempty"`
	// Lease, Path and Expires are on the lines of a credential made for the
	// run (see engine.CredentialMade): its ID, where it was made, when it ends.
	Lease   string    `json:"lease,omitempty"`
	Path    string    `json:"path,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	// DryRun is on the start line of a dry run that made a credential.
	DryRun bool `json:"dry_run,omitzero"`
	// Groups are the groups of a rules.confirm rule that the person who wrote a
	// confirmation was in, where they wrote it.
	Groups      []string `json:"groups,omitempty"`
	ConfirmedBy string   `json:"confirmed_by,omitempty"`
	// MarkedBy is on the line of a step marked done by hand: who. Reason is why.
	MarkedBy string `json:"marked_by,omitempty"`
	// Plan is on the start line of an invocation that carried out an
	// approved plan.
	Plan *engine.PlanRef `json:"plan,omitempty"`
	// Reverts is on the start line of a revert: the run it undoes.
	Reverts string `json:"reverts,omitempty"`
	// Fleet is on the start line of a run that was one target of a fleet run.
	Fleet string `json:"fleet,omitempty"`
	// FleetTargets are the targets the fleet run selected, on the start and
	// refusal lines of its runs.
	FleetTargets []string `json:"fleet_targets,omitempty"`
	Yes          bool     `json:"yes,omitzero"`
	// Kind is "manual" or "gate" on the line of a step that asked. Logs
	// from before it was written lack it.
	Kind string `json:"kind,omitempty"`
	// Attempt numbers the attempts of a step that can be tried more than
	// once.
	Attempt int `json:"attempt,omitzero"`
	// Checks and Waited are a waiting step's checks and how long it
	// waited.
	Checks int    `json:"checks,omitzero"`
	Waited string `json:"waited,omitempty"`
	// Due is on the line of a step that parked the run: when it is due.
	Due time.Time `json:"due,omitzero"`
	// Process is the fingerprint of the steps that ran. Logs from before it
	// was recorded lack it.
	Process string `json:"process,omitempty"`
	// Build is on a start line: the build of the tool that made the invocation.
	// StartedBy is on the start line of a resume by another build: the build
	// that started the run.
	Build     string `json:"build,omitempty"`
	StartedBy string `json:"started_by_build,omitempty"`
	// Policy is on a start line: the shared policy that governed the run.
	Policy string `json:"policy,omitempty"`
	// Scope and ScopePath are on the lines of a step of an action that another
	// action uses: the name of the use, and the used action's command path.
	Scope     string `json:"scope,omitempty"`
	ScopePath string `json:"scope_path,omitempty"`
}

// begins says that the line begins a run, or is a whole record of its own: no
// line of its run was written before it.
func (l auditLine) begins() bool {
	return l.Run == "start" && !l.Resume || l.Run == "refused" || l.Run == "unlocked"
}

// runInfo is one run, from its lines in the audit log: a first run and
// the resumes that continued it, which keep its ID.
type runInfo struct {
	ID      string            `json:"run_id"`
	Action  string            `json:"action"`
	Target  string            `json:"target,omitempty"`
	Params  map[string]string `json:"params,omitempty"`
	Started time.Time         `json:"started"`
	Ended   time.Time         `json:"ended"`
	User    string            `json:"user,omitempty"`
	// Reason is why the run was started, as its first --reason said; each
	// resume's is on its start line.
	Reason string `json:"reason,omitempty"`
	// Change is the change ticket the run was started under: the first of its
	// invocations that gave one. Changes is every ticket its invocations were made
	// under, in order, when a resume gave another; runs --change finds a run by any.
	Change    string   `json:"change,omitempty"`
	Changes   []string `json:"changes,omitempty"`
	changeIDs []string
	// ConfirmedBy are the people who confirmed a step of the run for the person running it
	// (runs confirm), in order, once each. A decline isn't a confirmation.
	ConfirmedBy []string `json:"confirmed_by,omitempty"`
	// users are the people who started, resumed or recorded an invocation, in order, once each.
	users []string
	// RecoveryTime is the objective the run began under, as the target wrote it, from
	// its first start line: a resume doesn't move it. ElapsedSeconds is the time from the
	// first start to the last line the run wrote itself (an answer or an abandon added
	// later doesn't count), so a run that wrote no end counts up to there. It is there
	// for every run that started, unless its clock stepped back and it had no recovery
	// time. Recovery says "within" or "over" for a run that ended ok; the others are
	// not judged.
	RecoveryTime   string  `json:"recovery_time,omitempty"`
	ElapsedSeconds float64 `json:"elapsed_seconds,omitzero"`
	Recovery       string  `json:"recovery,omitempty"`
	// Standard is set when the run was made as a standard change of its target:
	// the target lists the action as one that needs no plan, and none was used.
	Standard bool `json:"standard,omitzero"`
	// OutsideWindow is set when any invocation of the run began outside its
	// target's maintenance window, with --outside-window.
	OutsideWindow bool `json:"outside_window,omitzero"`
	// Plan is the approved plan the run carried out, when it did.
	Plan *engine.PlanRef `json:"plan,omitempty"`
	// Reverts is the run this run reverts, when it is a revert; RevertedBy are
	// the runs that reverted this one, however they ended, which runs show finds.
	Reverts    string   `json:"reverts,omitempty"`
	RevertedBy []string `json:"reverted_by,omitempty"`
	// Fleet is the fleet run this run was one target of (--targets), if any.
	Fleet      string `json:"fleet,omitempty"`
	Result     string `json:"result,omitempty"`
	FailedStep string `json:"failed_step,omitempty"`
	Error      string `json:"error,omitempty"`
	// Resumable is set when the run is the one its state file holds and it
	// didn't finish, so --resume continues it.
	Resumable bool `json:"resumable,omitzero"`
	// ParkedUntil is when a parked run is due (its result is "parked"), and
	// ParkedAt the step that waits.
	ParkedUntil time.Time   `json:"parked_until,omitzero"`
	ParkedAt    string      `json:"parked_at,omitempty"`
	Lines       []auditLine `json:"lines,omitempty"`
	path        []string
	log         string // the key of the audit log that holds the run
	// fleetTargets are the targets the run's fleet selected, when its lines say.
	fleetTargets []string
	hasStart     bool
	// revertResults is how each run in RevertedBy ended.
	revertResults []string
	// unreadable says why a parked run's state can't resume it (runs due).
	unreadable string
}

// runQuery says which runs readRuns returns.
type runQuery struct {
	// action and target, when set, keep only the runs of that action (or
	// of the actions under it) and against that target. A run's directory
	// says both, so other audit logs aren't read.
	action, target string
	// since, when set, leaves out the runs that ended before it: a log is
	// read from its end only as far as the first run that started before it,
	// which is still returned whole, and logs whose last record is before it
	// aren't read at all.
	since time.Time
	// keep, when set, keeps only the runs it accepts.
	keep func(*runInfo) bool
	// limit, when above 0, returns only the newest runs, at most that many.
	limit int
	// lines keeps each run's audit lines, which runs show prints.
	lines bool
	// unread keeps the logs whose last record couldn't be read, with a since, so that reading
	// them can say what is wrong; the export must not leave one out without a word.
	unread bool
	// skipped, when set, is called for each line of an audit log that isn't an audit record, which is left out.
	skipped func()
}

// readRuns returns the runs in the audit logs in the store, newest first. A
// line that isn't an audit record is skipped with a warning on warn.
//
// With a limit it reads as little as it can. An audit log is appended to
// run after run, since a run holds its directory's lock while it writes:
// a run's lines are together, in the order they were written. So each log
// is read from its end, and reading stops once it has given its newest runs;
// and the logs are read newest first, by the latest time in each one's newest
// run (see lastTime), until no older log can hold a newer run. That rests on
// the clock: a run begun on a clock that is behind is listed by where it is in
// its log, not by when it started.
func readRuns(ctx context.Context, st store.Store, q runQuery, warn io.Writer) ([]*runInfo, error) {
	logs, err := windowLogs(ctx, st, q, warn)
	if err != nil {
		return nil, err
	}
	var runs []*runInfo
	newest := func() {
		slices.SortStableFunc(runs, func(a, b *runInfo) int { return b.Started.Compare(a.Started) })
		if q.limit > 0 && len(runs) > q.limit {
			runs = runs[:q.limit]
		}
	}
	for _, l := range logs {
		if q.limit > 0 && len(runs) >= q.limit {
			newest()
			if l.last.Before(runs[len(runs)-1].Started) {
				break // this log and every later one hold only older runs
			}
		}
		found, err := readAudit(ctx, st, l, q, stateRunID(ctx, st.Dir(l.key)), warn)
		if errors.Is(err, store.ErrNotAnswering) {
			return nil, err // the logs after this one would be waited for as long
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) { // a log removed since it was found has no runs
			// One unreadable file hides only its own runs.
			warnUnreadable(warn, err)
		}
		runs = append(runs, found...)
	}
	newest()
	return runs, nil
}

// windowLogs finds the audit logs that can hold runs q wants, the one with the newest record
// first, without those that end before q.since.
func windowLogs(ctx context.Context, st store.Store, q runQuery, warn io.Writer) ([]auditLog, error) {
	logs, err := auditLogs(ctx, st, q, warn)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(logs, func(a, b auditLog) int { return b.last.Compare(a.last) })
	if !q.since.IsZero() {
		// Sorted newest first: from the first log that ends before since on,
		// no log holds a record in the window.
		if i := slices.IndexFunc(logs, func(l auditLog) bool { return l.last.Before(q.since) }); i >= 0 {
			var unread []auditLog
			if q.unread {
				unread = slices.DeleteFunc(slices.Clone(logs[i:]), func(l auditLog) bool { return !l.last.IsZero() })
			}
			logs = append(logs[:i], unread...)
		}
	}
	return logs, nil
}

// runFilter keeps the runs with this result, in this fleet run (by ID or the start of one) and made under
// this change ticket (by any invocation); an empty one keeps all. nil keeps every run.
func runFilter(result, fleet, change string) func(*runInfo) bool {
	if result == "" && fleet == "" && change == "" {
		return nil
	}
	return func(r *runInfo) bool {
		return (result == "" || r.Result == result) && (fleet == "" || r.Fleet != "" && strings.HasPrefix(r.Fleet, fleet)) &&
			(change == "" || slices.Contains(r.changeIDs, change))
	}
}

// auditLog is one action directory's audit log.
type auditLog struct {
	key    string    // in the store
	action []string  // system, resource, action
	last   time.Time // the time of its last audit record
}

// auditLogs finds the audit logs in the store that can hold runs q wants.
func auditLogs(ctx context.Context, st store.Store, q runQuery, warn io.Writer) ([]auditLog, error) {
	keys, err := st.Keys(ctx, func(err error) { warnUnreadable(warn, err) })
	if err != nil {
		return nil, err
	}
	var found []*auditLog
	// With a limit or a start time, each log's last time is read as it is found: one small
	// read a log, which for many logs is many system calls, done side by
	// side.
	var wg sync.WaitGroup
	read := make(chan *auditLog, 1024)
	needLast := q.limit > 0 || !q.since.IsZero()
	if needLast {
		for range runtime.GOMAXPROCS(0) {
			wg.Go(func() {
				defer restoringOnPanic(ctx)()
				for l := range read {
					watchHook("log")
					l.last, _ = lastTime(ctx, st.Dir(l.key).Audit()) // unreadable: the read of the log says so
				}
			})
		}
	}
	for _, key := range keys {
		parts, target, ok := keyParts(key)
		if !ok {
			continue // not an action's directory
		}
		action := strings.Join(parts, " ")
		if q.action != "" && action != q.action && !strings.HasPrefix(action, q.action+" ") {
			continue
		}
		if q.target != "" && target != q.target {
			continue
		}
		l := &auditLog{key: key, action: parts}
		found = append(found, l)
		if needLast {
			read <- l
		}
	}
	close(read)
	wg.Wait()
	logs := make([]auditLog, len(found))
	for i, l := range found {
		logs[i] = *l
	}
	return logs, nil
}

// recordStart is how every audit line begins.
const recordStart = `{"time":`

// tornLine reports whether a line that didn't read as a record is the front of one that was cut
// short: it begins as a record does, and its JSON ends too soon. That is what a crash, a full disk or a killed process
// leaves of the line it was writing, wherever in the log it is. After a power loss a file system can also leave the
// end of the file as zero bytes: NULs at the end of the line are no part of it (our writer never writes one raw), and
// a line of nothing else is what the loss left of a line that wasn't written yet. A line that is closed and wrong,
// has a character that isn't JSON (a NUL with more text after it too), isn't valid UTF-8, or begins as nothing of ours does
// is damage, and is not this.
func tornLine(data []byte) bool {
	d := auditText(data)
	if len(d) == 0 {
		return bytes.IndexByte(data, 0) >= 0 // nothing but NULs (and blanks)
	}
	d = bytes.TrimLeft(d, " \t")
	var l auditLine
	err := json.Unmarshal(d, &l)
	return len(d) > 0 && errors.Is(err, io.ErrUnexpectedEOF) && (bytes.HasPrefix(d, []byte(recordStart)) || bytes.HasPrefix([]byte(recordStart), d))
}

// auditText is a line of an audit log without what can follow it that isn't part of it: zero bytes, which a file
// system leaves after a power loss (our writer never writes one raw, so they are no part of a line), and the spaces, tabs
// and line ends around them. A record that is whole in front of them is a record.
func auditText(data []byte) []byte { return bytes.TrimRight(data, "\x00 \t\r\n") }

// lastTime is the latest time in the log's newest run, or zero when the log has
// no audit record. With an error it is the latest of what was read, which may
// not be the newest. The log is read back to the line that begins
// that run, and not only for its last line: what an invocation from a clock that
// is behind added reads last, with the earliest times. A log with no such line,
// from before runs had start lines, is read whole.
func lastTime(ctx context.Context, a store.Audit) (time.Time, error) {
	var last time.Time
	var newest string // the ID of the log's newest run
	err := a.ReadBackward(ctx, func(l store.Line) bool {
		var line auditLine
		if json.Unmarshal(auditText(l.Data), &line) != nil || line.RunID == "" || line.Time.IsZero() {
			return true // a half-written line, say
		}
		newest = cmp.Or(newest, line.RunID)
		if line.Time.After(last) {
			last = line.Time
		}
		return line.RunID != newest || !line.begins()
	})
	return last, err
}

// warnUnreadable warns that the runs in a file or directory err couldn't
// read aren't listed, writing its path under ~ as ~/... .
func warnUnreadable(warn io.Writer, err error) {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		pe.Path = homeRelative(pe.Path)
	}
	fmt.Fprintf(warn, "warning: %v; its runs aren't listed\n", err)
}

// stateRunID is the ID of the run the state in dir holds, if any.
func stateRunID(ctx context.Context, dir store.Dir) string {
	data, err := dir.LoadState(ctx)
	if err != nil {
		return ""
	}
	var st struct {
		RunID     string `json:"run_id"`
		Abandoned bool   `json:"abandoned"`
	}
	if json.Unmarshal(data, &st) != nil || st.Abandoned {
		return "" // an abandoned run can't be resumed
	}
	return st.RunID
}

// readAudit returns the runs in one audit log that q wants, newest first,
// reading it from its end and stopping once it has q.limit of them. current
// is the ID of the run its directory's state holds.
func readAudit(ctx context.Context, st store.Store, l auditLog, q runQuery, current string, warn io.Writer) ([]*runInfo, error) {
	var (
		found    []*runInfo
		pending  []*runInfo // finished, but older lines of theirs may still be further up the log
		byID     = map[string]*runInfo{}
		finished = map[*runInfo]bool{}
		complete = map[*runInfo]bool{} // the line that begins the run has been read: nothing older is its
		cur      *runInfo              // the run whose lines are being read
		old      bool                  // the start of a run from before q.since has been read
	)
	// accept keeps r when q wants it, and reports whether more runs are wanted. It is
	// called with every line of r read: keep must judge the whole run, and not the part
	// of it that another person's line split off.
	accept := func(r *runInfo) bool {
		if q.keep != nil && !q.keep(r) {
			r.Lines = nil
			return true
		}
		found = append(found, r)
		return q.limit <= 0 || len(found) < q.limit || len(pending) > 0
	}
	// resolve makes r again from all of its lines, and accepts it.
	resolve := func(r *runInfo) bool {
		*r = runInfo{ID: r.ID, Action: r.Action, path: r.path, log: r.log, Resumable: r.ID == current, Lines: r.Lines}
		r.finish()
		return accept(r)
	}
	// done finishes cur, whose last line has been read, and reports
	// whether more runs are wanted.
	done := func() bool {
		if cur == nil {
			return true
		}
		r := cur
		cur, finished[r] = nil, true
		slices.Reverse(r.Lines) // read last first
		if !complete[r] {
			pending = append(pending, r) // summed up when it is whole: finish moves lines
			return true
		}
		r.finish()
		return accept(r)
	}
	err := st.Dir(l.key).Audit().ReadBackward(ctx, func(sl store.Line) bool {
		var line auditLine
		if jerr := json.Unmarshal(auditText(sl.Data), &line); jerr != nil || line.RunID == "" || line.Time.IsZero() {
			if tornLine(sl.Data) {
				// What a crash leaves of the line it was writing: nothing is wrong with the rest of the log.
				fmt.Fprintf(warn, "warning: %s: skipped a half-written line, cut short as a crash leaves it\n", homeRelative(sl.Where()))
				return true
			}
			fmt.Fprintf(warn, "warning: %s: skipped a line that isn't an audit record\n", homeRelative(sl.Where()))
			if q.skipped != nil {
				q.skipped()
			}
			return true
		}
		run := byID[line.RunID]
		if run == nil {
			run = &runInfo{ID: line.RunID, Action: strings.Join(l.action, " "), path: l.action, log: l.key, Resumable: line.RunID == current}
			byID[line.RunID] = run
		}
		begins := line.begins()
		if run != cur {
			if !done() {
				return false
			}
			if old && len(pending) == 0 {
				return false // the run that started before since is done
			}
			if finished[run] {
				// A run seen again further up the log: another person's line
				// came between its lines (a confirmation by someone else, a
				// refusal of someone who tried), so the lines of the run
				// aren't together. They belong to it: older than what was read.
				if i := slices.Index(pending, run); i >= 0 {
					run.Lines = slices.Insert(run.Lines, 0, line)
					if begins {
						// Whole now: judged with every line, and no longer waited for.
						pending = slices.Delete(pending, i, i+1)
						complete[run] = true
						return resolve(run)
					}
				}
				return true
			}
			if old {
				return true // past since, only the lines of a run that is waited for are wanted
			}
			cur = run
		}
		// Only a run's start says how old the log is here: a later line of it can
		// carry the time of a clock that is behind.
		old = old || begins && line.Time.Before(q.since)
		run.Lines = append(run.Lines, line)
		complete[run] = complete[run] || begins
		return true
	})
	if err == nil {
		done()
	}
	// What began before the log's start, or before q.since, is judged with the lines it has.
	for _, r := range pending {
		resolve(r)
	}
	for _, r := range found {
		if !q.lines {
			r.Lines = nil
		}
	}
	return found, err
}

// placeAnswers moves each answer that another person wrote with confirm back to
// where its time puts it. It is written beside the run, not by it: an S3 store
// keeps it in an object of its own, which reads after all the lines of the run
// that was waiting. It never goes back past its own step's question or a
// start line.
func placeAnswers(lines []auditLine) {
	for i := range lines {
		if lines[i].Via == "" {
			continue
		}
		for j := i; j > 0; j-- {
			before := lines[j-1]
			asked := before.Result == string(engine.Awaiting) && before.Step == lines[j].Step
			if asked || before.Run == "start" || !before.Time.After(lines[j].Time) {
				break
			}
			lines[j-1], lines[j] = lines[j], before
		}
	}
}

// declined returns the decline someone else wrote with confirm that says why
// the run stopped, or nil. The lines are in the order they were read, which is
// before placeAnswers moves any of them: an answer reads after all the lines of
// the invocation that was waiting, those it wrote after the answer included,
// so it says more than that invocation's "waiting". It doesn't say more than
// the run's own record of an answer to the same ask, or than what a later
// invocation says of the step.
func declined(lines []auditLine) *auditLine {
	var found *auditLine
	answered := map[string]bool{} // the steps whose last question the run has recorded an answer to
	for _, l := range lines {
		switch {
		case l.Via != "":
			if l.Result == string(engine.Refused) && !answered[l.Step] {
				found = new(l)
			}
		case l.Step != "":
			if found != nil && found.Step == l.Step {
				found = nil
			}
			switch l.Result {
			case string(engine.Awaiting):
				delete(answered, l.Step)
			case string(engine.Confirmed), string(engine.Refused):
				answered[l.Step] = true
			}
		}
	}
	return found
}

// finish works out the run's summary from its lines, which are in the order
// they were written. That order says what happened, and their times don't: a
// computer's clock can step back during a run.
func (r *runInfo) finish() {
	decline := declined(r.Lines)
	placeAnswers(r.Lines)
	// The latest time, not the last line's, so that no run ends before it began.
	r.Started = r.Lines[0].Time
	r.Ended = slices.MaxFunc(r.Lines, func(a, b auditLine) int { return a.Time.Compare(b.Time) }).Time
	ended := false // the last invocation has an end line
	failed := false
	for _, l := range r.Lines {
		r.Target = cmp.Or(l.Target, r.Target)
		if l.Params != nil {
			r.Params = l.Params
		}
		if l.Change != "" && !slices.Contains(r.changeIDs, l.Change) {
			r.changeIDs = append(r.changeIDs, l.Change)
		}
		if (l.Run == "start" || l.Run == "refused" || l.Run == "unlocked") && l.User != "" && !slices.Contains(r.users, l.User) {
			r.users = append(r.users, l.User)
		}
		if l.Result == "confirmed" && l.ConfirmedBy != "" && !slices.Contains(r.ConfirmedBy, l.ConfirmedBy) {
			r.ConfirmedBy = append(r.ConfirmedBy, l.ConfirmedBy)
		}
		switch {
		case l.Run == "start":
			r.Standard = r.Standard || l.Standard
			r.OutsideWindow = r.OutsideWindow || l.OutsideWindow
			if l.Plan != nil && r.Plan == nil {
				r.Plan = l.Plan
			}
			if l.Reverts != "" {
				r.Reverts = l.Reverts
			}
			r.Fleet = cmp.Or(r.Fleet, l.Fleet)
			if r.fleetTargets == nil {
				r.fleetTargets = l.FleetTargets
			}
			if !r.hasStart {
				r.User, r.Reason = l.User, l.Reason
			}
			r.hasStart, ended = true, false
		case l.Run == "end":
			ended, r.Result = true, l.Result
			if l.Result != string(engine.Parked) {
				r.ParkedUntil, r.ParkedAt = time.Time{}, ""
			}
			if l.Result == "abandoned" {
				r.Error = l.Error
			}
		case l.Result == string(engine.Parked):
			r.ParkedAt, r.ParkedUntil = l.Step, l.Due
		case l.Run == "refused":
			// Stopped by the target's rules before a run began.
			ended, failed = true, false
			r.Fleet = cmp.Or(r.Fleet, l.Fleet)
			if r.fleetTargets == nil {
				r.fleetTargets = l.FleetTargets
			}
			r.Result, r.Error, r.User, r.Reason = "refused", l.Error, l.User, l.Reason
		case l.Run == "unlocked":
			// A lock that someone broke: not a run, but the history keeps it.
			ended, failed = true, false
			r.Result, r.Error, r.User, r.Reason = "unlocked", l.Error, l.User, l.Reason
		case l.Via != "":
			// Someone else's answer: a decline is judged below.
		case l.Result == "failed" || l.Result == "refused":
			failed, r.FailedStep, r.Error = true, l.Step, l.Error
		}
	}
	// A decline never replaces a failure at another step, nor the word on who
	// abandoned the run.
	if decline != nil && (!failed || r.FailedStep == decline.Step) {
		failed, r.FailedStep = true, decline.Step
		if r.Result != "abandoned" {
			r.Error = decline.Error
		}
	}
	switch {
	case ended:
	case r.hasStart:
		// Still running, or stopped without a chance to write its end.
		r.Result = "unfinished"
	case failed:
		r.Result = "failed" // a run from before the end lines
	}
	if r.Result == "ok" {
		r.FailedStep, r.Error = "", ""
	}
	if len(r.changeIDs) > 0 {
		r.Change = r.changeIDs[0]
	}
	if len(r.changeIDs) > 1 {
		r.Changes = r.changeIDs // runs --output json has changes only for a run under more than one
	}
	r.Resumable = r.Resumable && r.Result != "ok" && r.Result != ""
	r.judge()
	// A revert that ran to its end and left a step not undone isn't plain ok,
	// though its end line says so: the command exited 1. This goes by the step
	// lines, so runs recorded before are told the same way.
	if r.Result == "ok" && r.Reverts != "" && slices.ContainsFunc(r.Lines, func(l auditLine) bool { return l.Result == string(engine.NotUndone) }) {
		r.Result = string(engine.NotUndone)
	}
}

// ranThrough says that a run with this result went through all its steps: it
// isn't resumed and its history changes no more.
func ranThrough(result string) bool { return result == "ok" || result == string(engine.NotUndone) }

// judge sets how long the run took from its first start to the last line it wrote
// itself, what the first start line says it was to take, and whether that was within
// it. Only a run that ended ok is judged: another shows its time so far.
func (r *runInfo) judge() {
	a := attempts(r.Lines)
	elapsed := a.last.Sub(r.Started) // used only for a run with a start line, one of its own
	if r.hasStart && a.ordered {
		r.ElapsedSeconds = elapsed.Seconds()
	}
	for _, l := range r.Lines {
		if l.Run != "start" {
			continue
		}
		r.RecoveryTime = l.RecoveryTime
		break
	}
	d, err := parseSpan(r.RecoveryTime)
	if r.RecoveryTime == "" || err != nil {
		r.RecoveryTime = ""
		return
	}
	r.ElapsedSeconds = elapsed.Seconds()
	if r.Result == "ok" {
		r.Recovery = "within"
		if elapsed > d {
			r.Recovery = "over"
		}
	}
}

// recoveryText is, for the list of runs, how long a run that had a recovery time took.
func (r *runInfo) recoveryText() string {
	if r.RecoveryTime == "" || r.Result != "ok" {
		return ""
	}
	if r.Recovery == "over" {
		return " in " + timeText(r.ElapsedSeconds) + " (over target " + r.RecoveryTime + ")"
	}
	return " in " + timeText(r.ElapsedSeconds) + " (target " + r.RecoveryTime + ")"
}

// reasonText is the run's first reason, marked when it began outside the
// maintenance window.
func (r *runInfo) reasonText() string {
	text := r.Reason
	if r.OutsideWindow {
		text = "[outside the window] " + text
	}
	if r.Change != "" {
		text = strings.TrimSpace("[" + r.Change + "] " + text)
	}
	return text
}

// resultText is how the run ended, with the step it failed at.
// revertText says, for the list of runs, that the run is a revert.
func (r *runInfo) revertText() string {
	if r.Reverts == "" {
		return ""
	}
	return " (undoes " + r.Reverts[:min(8, len(r.Reverts))] + ")"
}

func (r *runInfo) resultText() string {
	if r.Result == string(engine.Parked) && !r.ParkedUntil.IsZero() {
		return fmt.Sprintf("parked at %s until %s", r.ParkedAt, utc(r.ParkedUntil))
	}
	if r.FailedStep != "" {
		return dash(r.Result) + " at " + r.FailedStep
	}
	return dash(r.Result)
}

// runsFilter is the flags that choose the runs of runs and runs watch.
type runsFilter struct {
	action, target, result, fleet, change string
	limit                                 int
}

func (r *runsFilter) register(f *pflag.FlagSet) {
	f.StringVar(&r.action, "action", "", `only runs of this action, such as "site release deploy", or of all actions under "site release"`)
	f.StringVar(&r.target, "target", "", "only runs against this target")
	f.StringVar(&r.result, "result", "", resultUsage())
	f.StringVar(&r.fleet, "fleet", "", "only the runs of this fleet run (--targets), by ID or the start of one; reads every log unless --action, --target or --limit narrow it")
	f.StringVar(&r.change, "change", "", "only the runs made under this change ticket, exactly as it was given: a run counts if any of its invocations (a resume has its own) was made under it; reads every log unless --action, --target or --limit narrow it")
	f.IntVar(&r.limit, "limit", 20, "show at most this many runs; 0 shows all")
}

func (r *runsFilter) query(cmd *cobra.Command) (runQuery, error) {
	q := runQuery{action: r.action, target: r.target, limit: r.limit}
	if cmd.Flags().Changed("fleet") && strings.TrimSpace(r.fleet) == "" {
		return q, withCode(ExitUsage, errors.New("--fleet needs the ID of a fleet run, from the summary of a --targets run"))
	}
	if cmd.Flags().Changed("change") && strings.TrimSpace(r.change) == "" {
		return q, withCode(ExitUsage, errors.New("--change needs the ID of a change ticket, such as CHG-1234"))
	}
	if err := checkResultFlag(r.result); err != nil {
		return q, err
	}
	q.keep = runFilter(r.result, r.fleet, strings.TrimSpace(r.change))
	return q, nil
}

func runsCmd(g *globals) *cobra.Command {
	var filter runsFilter
	var output string
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "List recent runs, newest first",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			q, err := filter.query(cmd)
			if err != nil {
				return err
			}
			shown, err := loadRuns(cmd.Context(), g, output, q, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if filter.fleet != "" {
				ids := map[string]bool{}
				for _, r := range shown {
					ids[r.Fleet] = true
				}
				if len(ids) > 1 {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: %q is the start of %d fleets' IDs: give more of it\n", filter.fleet, len(ids))
				}
			}
			out := cmd.OutOrStdout()
			if output == "json" {
				for _, r := range shown {
					s := *r
					s.Lines = nil
					writeJSON(out, &s)
				}
				return nil
			}
			if len(shown) == 0 {
				fmt.Fprintln(out, "no runs")
				return nil
			}
			w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "STARTED\tACTION\tTARGET\tRESULT\tUSER\tRUN\tVALUES\tREASON")
			for _, r := range shown {
				// Everything here comes from the audit log, whose values
				// and errors can hold escape sequences.
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Started.Local().Format(time.DateTime), printable.Line(r.Action),
					printable.Line(dash(r.Target)), printable.Line(r.resultText()+r.recoveryText()+r.revertText()), printable.Line(dash(r.User)),
					printable.Line(r.ID[:min(8, len(r.ID))]), printable.Line(Values(r.Params).String()), printable.Line(r.reasonText()))
			}
			return w.Flush()
		},
	}
	f := cmd.Flags()
	filter.register(f)
	f.StringVar(&output, "output", "text", "text, or json for one JSON object per run")
	cmd.AddCommand(runShowCmd(g), runsReportCmd(g), runsCleanCmd(g), runsExportCmd(g), runsConfirmCmd(g), runsDeclineCmd(g), runsDueCmd(g), runsResumeDueCmd(g), runsWatchCmd(g))
	return cmd
}

// reverted splits the runs that reverted r into those that undid it, which
// ended ok, and the others, each with how it ended. name writes a run's ID.
func (r *runInfo) reverted(name func(id string) string) (undone, tried []string) {
	for i, id := range r.RevertedBy {
		if result := r.revertResults[i]; result == "ok" {
			undone = append(undone, "run "+name(id))
		} else {
			tried = append(tried, "run "+name(id)+" ("+dash(result)+")")
		}
	}
	return undone, tried
}

// markReverted notes the runs that reverted r, from the history of its action.
func markReverted(ctx context.Context, g *globals, output string, r *runInfo, warn io.Writer) error {
	undoing, err := loadRuns(ctx, g, output, runQuery{action: r.Action, target: r.Target, keep: func(x *runInfo) bool { return x.Reverts == r.ID }}, warn)
	if err != nil {
		return err
	}
	for _, u := range slices.Backward(undoing) { // oldest first
		r.RevertedBy = append(r.RevertedBy, u.ID)
		r.revertResults = append(r.revertResults, u.Result)
	}
	return nil
}

func runShowCmd(g *globals) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "show <run>",
		Short: "Show one run's steps; <run> is its ID or the start of it",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if output == "md" {
				output = "markdown"
			}
			if output != "text" && output != "json" && output != "markdown" {
				return withCode(ExitUsage, fmt.Errorf("--output must be text, json or markdown, not %q", output))
			}
			load := output
			if load == "markdown" {
				load = "text" // the same runs, shown another way
			}
			match, err := loadRuns(cmd.Context(), g, load, runQuery{
				keep:  func(r *runInfo) bool { return strings.HasPrefix(r.ID, args[0]) },
				lines: true,
			}, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			switch {
			case len(match) == 0:
				return withCode(ExitUsage, fmt.Errorf("no run %q", args[0]))
			case len(match) > 1:
				return withCode(ExitUsage, fmt.Errorf("%q is the start of %d runs' IDs; give more of it", args[0], len(match)))
			}
			r := match[0]
			if err := markReverted(cmd.Context(), g, load, r, cmd.ErrOrStderr()); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if output == "json" {
				writeJSON(out, r)
				return nil
			}
			if output == "markdown" {
				resume := ""
				if r.Resumable {
					resume = resumeCommand(g, r)
				}
				writeRecord(out, r, resume)
				return nil
			}
			lock := lockUnknown
			if r.Result == "unfinished" {
				st, err := g.openStore(cmd.Context())
				if err != nil {
					return withCode(ExitUsage, err)
				}
				r, lock = probe(cmd.Context(), st, r) // before anything of r is printed
			}
			steps := g.stepsOf(r.Action, r.Target, r.process(), r.Params)
			w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			// Everything shown comes from the audit log, whose values and
			// errors can hold escape sequences.
			fmt.Fprintf(w, "run\t%s\n", printable.Line(r.ID))
			fmt.Fprintf(w, "action\t%s\n", printable.Line(r.Action))
			if r.Target != "" {
				fmt.Fprintf(w, "target\t%s\n", printable.Line(r.Target))
			}
			if len(r.Params) > 0 {
				fmt.Fprintf(w, "values\t%s\n", printable.Line(Values(r.Params).String()))
			}
			started := r.Started.Local().Format(time.DateTime)
			if r.User != "" {
				started += " by " + r.User
			}
			fmt.Fprintf(w, "started\t%s\n", printable.Line(started))
			n := r.now(lock, steps)
			if took := r.tookWords(n.held); took != "" {
				fmt.Fprintf(w, "took\t%s\n", took)
			}
			if r.Reason != "" {
				fmt.Fprintf(w, "reason\t%s\n", printable.Line(r.Reason))
			}
			if r.RecoveryTime != "" {
				fmt.Fprintf(w, "recovery\t%s\n", printable.Line(r.recoveryRow()))
			}
			if len(r.changeIDs) > 0 {
				fmt.Fprintf(w, "change\t%s\n", printable.Line(strings.Join(r.changeIDs, ", ")))
			}
			if r.Standard {
				fmt.Fprintf(w, "standard\tstandard change, no plan\n")
			}
			if r.OutsideWindow {
				fmt.Fprintf(w, "window\tstarted outside the maintenance window, with --outside-window\n")
			}
			if p := r.Plan; p != nil {
				fmt.Fprintf(w, "plan\t%s\n", printable.Line(fmt.Sprintf("%s, planned by %s at %s, approved by %s at %s", p.ID, p.PlannedBy, utc(p.PlannedAt), p.ApprovedBy, utc(p.ApprovedAt))))
			}
			if r.Reverts != "" {
				fmt.Fprintf(w, "undoes\trun %s\n", printable.Line(r.Reverts))
			}
			if r.Fleet != "" {
				fmt.Fprintf(w, "fleet\t%s\n", printable.Line(r.Fleet))
			}
			undone, tried := r.reverted(func(id string) string { return id })
			if len(undone) > 0 {
				fmt.Fprintf(w, "undone by\t%s\n", printable.Line(strings.Join(undone, ", ")))
			}
			if len(tried) > 0 {
				fmt.Fprintf(w, "revert tried\t%s\n", printable.Line(strings.Join(tried, ", ")))
			}
			fmt.Fprintf(w, "result\t%s\n", printable.Line(r.resultText()))
			if text := n.text(time.Now()); text != "" {
				fmt.Fprintf(w, "now\t%s\n", printable.Line(text))
			}
			w.Flush()
			fmt.Fprintln(out, "steps:")
			times := lineTimes(r.Lines)
			for i, l := range r.Lines {
				at := l.Time.Local().Format(time.TimeOnly)
				switch {
				case l.Lease != "":
					line := fmt.Sprintf("  %s  %s %s (lease %s", at, l.Result, l.Path, l.Lease)
					// When it ends by itself matters while it may still be live.
					if !l.Expires.IsZero() && l.Result != string(engine.CredentialRevoked) {
						line += ", ends " + l.Expires.Local().Format(time.TimeOnly)
					}
					line += ")"
					if l.Error != "" {
						line += ": " + l.Error
					}
					fmt.Fprintln(out, printable.Line(line))
				case l.Run == "start":
					verb := "started"
					if l.Resume {
						verb = "resumed"
					}
					if l.DryRun {
						verb = "dry run"
					}
					line := fmt.Sprintf("  %s  %-11s by %s", at, verb, dash(l.User))
					if l.OutsideWindow {
						line += " outside the window"
					}
					if l.Change != "" {
						line += " (change " + l.Change + ")"
					}
					if l.Standard {
						line += " (standard change)"
					}
					if l.Reason != "" {
						line += ": " + l.Reason
					}
					if l.Note != "" {
						line += " (" + l.Note + ")"
					}
					fmt.Fprintln(out, printable.Line(line))
				case l.Run == "end":
					if l.Result == "abandoned" {
						by := ""
						if l.Note != "" {
							by = " (by " + l.Note + ")"
						}
						if l.Change != "" {
							by += " (change " + l.Change + ")"
						}
						fmt.Fprintf(out, "  %s  %-11s abandoned by %s%s: %s\n", at, "ended", printable.Line(dash(l.User)), by, printable.Line(l.Reason))
						continue
					}
					fmt.Fprintf(out, "  %s  %-11s %s\n", at, "ended", printable.Line(l.Result))
				default:
					line := fmt.Sprintf("  %s  %-11s %s", at, l.Result, l.Step)
					if l.Attempt > 0 {
						line += fmt.Sprintf(" (attempt %d)", l.Attempt)
					}
					switch {
					case l.Waited != "":
						line += fmt.Sprintf(" (after %s, %d checks)", printable.Line(l.Waited), l.Checks)
					case l.Checks > 0:
						line += fmt.Sprintf(" (%d checks)", l.Checks)
					}
					if l.Result == string(engine.Parked) {
						line += " until " + utc(l.Due)
					}
					switch {
					case l.Yes:
						line += " (--yes, " + l.User + ")"
					case l.Via != "":
						line += " (" + l.User + ", from their own terminal)"
					case l.User != "":
						line += " (" + l.User + ")"
					}
					if l.Who != "" {
						line += ": waiting for " + l.Who
					}
					if l.ConfirmedBy != "" {
						line += ", confirmed by " + l.ConfirmedBy
					}
					if l.MarkedBy != "" {
						line += " (by hand, by " + l.MarkedBy + "): " + l.Reason
					}
					line += stepTook(l, times[i])
					if l.Error != "" {
						line += ": " + l.Error
					} else if w := expected.Words(l.Expected, l.Found); w != "" {
						line += ": " + w // a parked step; a failure's error has them
					}
					fmt.Fprintln(out, printable.Line(line))
				}
			}
			if n.state == nowRunning && n.step != "" {
				fmt.Fprintf(out, "            %-11s %s\n", "running", printable.Line(n.step))
			}
			for _, step := range r.notStarted(n, steps) {
				fmt.Fprintf(out, "            %-11s %s\n", "not started", printable.Line(step))
			}
			if r.Resumable {
				if step := r.stoppedAtFailure(); step != "" {
					fmt.Fprintf(out, "%s\n", markDoneHint(step))
				}
				fmt.Fprintf(out, "continue it with: %s\n", resumeCommand(g, r))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&output, "output", "text", "text, json for the run as one JSON object, or markdown (md) for a change record to paste into a ticket")
	return cmd
}

// loadRuns reads the runs in the state directory.
func loadRuns(ctx context.Context, g *globals, output string, q runQuery, warn io.Writer) ([]*runInfo, error) {
	if output != "text" && output != "json" {
		return nil, withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
	}
	st, err := g.openStore(ctx)
	if err != nil {
		return nil, withCode(ExitUsage, err)
	}
	return readRuns(ctx, st, q, warn)
}

// resumeCommand is the command line that continues r: its target, and a
// --name=value flag for each value the target doesn't set, which it
// refuses as a flag. The = keeps a Bool's value and a value starting with
// '-' with their flag. An empty value is left out when leaving the flag
// out gives it too, since a typed parameter or one with choices refuses
// an empty flag.
func resumeCommand(g *globals, r *runInfo) string {
	return resumeCommandFor(g, r, nil)
}

// resumeCommandFor is resumeCommand with only the recorded values that keep(name) says to
// give: a value left out must be one that leaving its flag out gives again. nil gives all.
// A revert is continued as the revert of the run it undoes. On a target that
// needs a plan, a run that applied one is continued by applying it again: the
// history doesn't record where the plan's file is. A revert there that applied
// none, the one --undo-on-failure started, takes a plan of a new revert.
func resumeCommandFor(g *globals, r *runInfo, keep func(name string) bool) string {
	if it, ok := findAction(g, r.Action); ok && r.Target != "" && (r.Plan != nil || r.Reverts != "") {
		if c, err := loadConfig(g); err == nil && demandsOf(c.Targets[r.Target], it.path, it.act).plan {
			if r.Plan != nil {
				return shellJoin(append(toolArgs(g), "apply", "FILE", "--resume"))
			}
			return plannedUndo(g, r, keep)
		}
	}
	if r.Reverts != "" {
		return commandFor(g, r, keep, "--revert", r.Reverts, "--resume")
	}
	return commandFor(g, r, keep, "--resume")
}

// plannedUndo is the way on with the undo r on a target that takes a revert
// only with a plan, in the order the message of the stopped run gives it. A
// parked one is ended first: a plan of a revert is refused over it.
func plannedUndo(g *globals, r *runInfo, keep func(name string) bool) string {
	tool := shellJoin(toolArgs(g))
	way := fmt.Sprintf("%s, have someone else approve it with %s plan approve FILE, then run %s apply FILE",
		commandFor(g, r, keep, "--revert", r.Reverts, "--plan", "FILE"), tool, tool)
	if r.Result == string(engine.Parked) {
		way = commandFor(g, r, keep, "--abandon", "--reason", "WHY") + ", then undo the rest with " + way
	}
	return way
}

// commandFor is the command line of r's action with its target and values, as
// resumeCommandFor says, and end after them.
func commandFor(g *globals, r *runInfo, keep func(name string) bool, end ...string) string {
	args := toolArgs(g)
	var tgt *target
	if r.Target != "" {
		args = append(args, "--target", r.Target)
		if c, err := loadConfig(g); err == nil {
			tgt = c.Targets[r.Target]
		}
	}
	args = append(args, r.path...)
	defaults, fromEnv := map[string]string{}, map[string]bool{}
	for _, p := range g.actions[r.Action] {
		defaults[p.Name], fromEnv[p.Name] = p.Default, p.Env != ""
	}
	for _, k := range slices.Sorted(maps.Keys(r.Params)) {
		v := r.Params[k]
		// An empty value is left out when leaving the flag out gives it too: not for a
		// parameter that takes the environment's value, which a resume would take today.
		if _, ok := tgt.value(k); ok || v == "" && defaults[k] == "" && !fromEnv[k] || keep != nil && !keep(k) {
			continue
		}
		args = append(args, "--"+k+"="+v)
	}
	args = append(args, end...)
	if tgt != nil && tgt.RequireReason && !slices.Contains(end, "--reason") {
		args = append(args, "--reason", "WHY")
	}
	return shellJoin(args)
}

// toolArgs starts a printed command: the tool, and where it was told to look.
func toolArgs(g *globals) []string {
	args := []string{g.tool}
	if *g.stateDir != "" {
		args = append(args, "--state-dir", *g.stateDir)
	}
	if *g.config != "" {
		// The audit doesn't record the targets file: this is the one runs
		// was given.
		args = append(args, "--config", *g.config)
	}
	return args
}

func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	return strings.Join(quoted, " ")
}

var (
	plainWord = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)
)

// shellQuote quotes s for a POSIX shell when it needs it. A value with a
// control character is written as $'...' with the character escaped, as
// bash and zsh read it, so the hint never prints the character itself.
func shellQuote(s string) string {
	if plainWord.MatchString(s) {
		return s
	}
	if q := strconv.Quote(s); printable.Line(s) != s {
		// Quote's escapes for control characters (\x1b, \n, \a) are ones
		// $'...' reads, even in macOS's bash 3.2; other text stays as it
		// is. Only a quote needs escaping there, and a double quote doesn't.
		body := strings.ReplaceAll(q[1:len(q)-1], `\"`, `"`)
		return "$'" + strings.ReplaceAll(utf8Escapes(body), "'", `\'`) + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// utf8Escapes writes the \uXXXX and \UXXXXXXXX escapes of a quoted string as the bytes of the character
// (\xe2\x80\xae), which every bash reads: macOS's bash 3.2 reads no \u in $'...'. A backslash that is
// itself escaped (\\u) is left alone, and so is an escape above U+10FFFF, which is no character.
func utf8Escapes(body string) string {
	var b strings.Builder
	for i := 0; i < len(body); i++ {
		if body[i] != '\\' || i+1 == len(body) {
			b.WriteByte(body[i])
			continue
		}
		digits := 0
		switch body[i+1] {
		case 'u':
			digits = 4
		case 'U':
			digits = 8
		}
		if digits > 0 && i+2+digits <= len(body) {
			if r, err := strconv.ParseUint(body[i+2:i+2+digits], 16, 32); err == nil && r <= utf8.MaxRune {
				for _, c := range utf8.AppendRune(nil, rune(r)) {
					fmt.Fprintf(&b, `\x%02x`, c)
				}
				i += 1 + digits
				continue
			}
		}
		b.WriteString(body[i : i+2]) // an escape Quote writes and bash reads: \n, \x1b, \\
		i++
	}
	return b.String()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// recoveryRow says, for runs show and the change record, what the run was to take and
// what it took: judged when it ended ok, and the time so far otherwise.
func (r *runInfo) recoveryRow() string {
	took := timeText(r.ElapsedSeconds)
	switch r.Recovery {
	case "within":
		return took + ", within the recovery time of " + r.RecoveryTime
	case "over":
		return took + ", over the recovery time of " + r.RecoveryTime
	}
	return took + " so far, not judged against the recovery time of " + r.RecoveryTime + " (the run didn't end ok)"
}

// stoppedAtFailure is the step a run stopped at when that step failed, which can be marked done: the
// last step line of the run says failed, and is not a gate or a manual step. A revert, and a run stopped at a refusal, at a person's answer or parked, have none.
func (r *runInfo) stoppedAtFailure() string {
	if r.Reverts != "" {
		return ""
	}
	for _, l := range slices.Backward(r.Lines) {
		if l.Step == "" || l.Run != "" || l.Lease != "" {
			continue
		}
		if l.Result == string(engine.Failed) && l.Kind == "" && l.Step == r.FailedStep {
			return l.Step
		}
		return ""
	}
	return ""
}
