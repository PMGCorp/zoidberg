package cli

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TheLoomLabs/zoidberg/store"
)

var t0 = time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)

// logRig writes audit logs the way the engine does, for the timing of a run to read.
type logRig struct {
	t    *testing.T
	base string
	st   store.Store
	seq  int
}

func newLogRig(t *testing.T) *logRig {
	base := t.TempDir()
	return &logRig{t: t, base: base, st: store.Local(base)}
}

var timingAction = []string{"sys", "res", "act"}

// write appends a run, one text per line: "@10s a applied" is a line 10s after the
// run's clock at its start (absolute from at).
func (l *logRig) write(key string, reason string, lines ...string) {
	l.t.Helper()
	dir := filepath.Join(l.base, filepath.FromSlash(key))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		l.t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "audit.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		l.t.Fatal(err)
	}
	defer f.Close()
	for _, s := range lines {
		if strings.HasPrefix(s, "RAW ") {
			fmt.Fprintln(f, strings.TrimPrefix(s, "RAW "))
			continue
		}
		// "<run> <seconds> <what>", the what being "start", "start resume", "end ok", or "step result [kind]".
		f2 := strings.Fields(s)
		var secs int
		fmt.Sscanf(f2[1], "%d", &secs)
		rec := map[string]any{"time": t0.Add(time.Duration(secs) * time.Second), "run_id": f2[0]}
		switch f2[2] {
		case "start":
			rec["run"] = "start"
			if reason != "" {
				rec["reason"] = reason
			}
			if len(f2) > 3 && f2[3] == "resume" {
				rec["resume"] = true
			}
			if len(f2) > 3 && strings.HasPrefix(f2[3], "reverts=") {
				rec["reverts"] = strings.TrimPrefix(f2[3], "reverts=")
			}
		case "end":
			rec["run"], rec["result"] = "end", f2[3]
		default:
			rec["step"], rec["result"] = f2[2], f2[3]
			for _, extra := range f2[4:] {
				k, v, _ := strings.Cut(extra, "=")
				rec[k] = v
			}
		}
		b, _ := json.Marshal(rec)
		fmt.Fprintf(f, "%s\n", b)
	}
}

func (l *logRig) touch(key string, at time.Time) {
	l.t.Helper()
	if err := os.Chtimes(filepath.Join(l.base, filepath.FromSlash(key), "audit.jsonl"), at, at); err != nil {
		l.t.Fatal(err)
	}
}

func okRun(id string, from int, steps ...string) []string {
	out := []string{fmt.Sprintf("%s %d start", id, from)}
	at := from
	for _, s := range steps {
		name, secs, _ := strings.Cut(s, ":")
		var n int
		fmt.Sscanf(secs, "%d", &n)
		at += n
		out = append(out, fmt.Sprintf("%s %d %s applied", id, at, name))
	}
	return append(out, fmt.Sprintf("%s %d end ok", id, at))
}

func keyFor(v Values) string { return actionKey(timingAction, nil, v) }

func TestLoadHistoryGivesEachStepsTimeFromTheNewestOKRun(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "", okRun("r1", 0, "a:99", "b:99")...)
	l.write(keyFor(v), "", okRun("r2", 1000, "a:72", "b:600")...)
	// The newest run failed, so it isn't compared with.
	l.write(keyFor(v), "", "r3 2000 start", "r3 2010 a applied", "r3 2011 b failed", "r3 2011 end failed")
	h := loadHistory(t.Context(), l.st, timingAction, nil, v, false)
	if h == nil {
		t.Fatal("no history")
	}
	if h.Steps["a"].Last != 72*time.Second || h.Steps["b"].Last != 600*time.Second || h.Total != 672*time.Second || h.OtherValues {
		t.Errorf("%+v", h)
	}
	if !h.RunAt.Equal(t0.Add(1000 * time.Second)) {
		t.Errorf("RunAt %v", h.RunAt)
	}
}

func TestLoadHistoryWithNoOKRunIsNone(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, false); h != nil {
		t.Errorf("a log never written has history %+v", h)
	}
	l.write(keyFor(v), "", "r1 0 start", "r1 10 a failed", "r1 10 end failed")
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, false); h != nil {
		t.Errorf("a failed run is compared with: %+v", h)
	}
}

func TestLoadHistoryOfAResumedRunLeavesTheGapOut(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "",
		"r1 0 start", "r1 10 a applied", "r1 15 b failed", "r1 15 end failed",
		"r1 3615 start resume", "r1 3645 b applied", "r1 3650 c applied", "r1 3650 end ok")
	h := loadHistory(t.Context(), l.st, timingAction, nil, v, false)
	if h == nil {
		t.Fatal("no history")
	}
	// b was tried for 5s, and for 30s after the resume; the hour between is not in it.
	if h.Steps["a"].Last != 10*time.Second || h.Steps["b"].Last != 35*time.Second || h.Steps["c"].Last != 5*time.Second || h.Total != 50*time.Second {
		t.Errorf("%+v", h)
	}
}

func TestLoadHistoryKnowsQuestionsParkedWaitsAndSkippedSteps(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "",
		"r1 0 start",
		"r1 5 done skipped",
		"r1 20 ask awaiting",
		"r1 20 ask confirmed confirmed_by=bob",
		"r1 21 other confirmed via=confirm",
		"r1 40 gate confirmed kind=gate",
		"r1 41 soak parked",
		"r1 3641 soak waited",
		"r1 3700 end ok")
	h := loadHistory(t.Context(), l.st, timingAction, nil, v, false)
	if h == nil {
		t.Fatal("no history")
	}
	if got := h.Steps["done"]; got.Last != 0 {
		t.Errorf("a skipped step took time: %+v", got)
	}
	if got := h.Steps["ask"]; !got.Question || got.Last != 15*time.Second {
		t.Errorf("a question: %+v", got)
	}
	if _, ok := h.Steps["other"]; ok {
		t.Error("a line another person wrote counted as a step")
	}
	if got := h.Steps["gate"]; !got.Question || got.Last != 20*time.Second {
		t.Errorf("a gate: %+v", got)
	}
	if got := h.Steps["soak"]; !got.Parked {
		t.Errorf("a parked wait: %+v", got)
	}
	if h.Questions != 35*time.Second {
		t.Errorf("questions %v", h.Questions)
	}
}

func TestLoadHistoryComparesARehearsalWithARehearsal(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "", okRun("r1", 0, "a:60")...)
	l.write(keyFor(v), rehearsalReason, okRun("r2", 100, "a:7")...)
	l.write(keyFor(v), "", okRun("r3", 200, "a:90")...)
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, true); h == nil || h.Steps["a"].Last != 7*time.Second {
		t.Errorf("a rehearsal was compared with %+v", h)
	}
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, false); h == nil || h.Steps["a"].Last != 90*time.Second {
		t.Errorf("a run was compared with %+v", h)
	}
}

func TestLoadHistoryDoesNotCompareWithARevertOrARunWithoutItsStart(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "", okRun("r1", 0, "a:60")...)
	l.write(keyFor(v), "", "r2 100 start reverts=r1", "r2 150 a applied", "r2 150 end ok")
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, false); h == nil || h.Steps["a"].Last != 60*time.Second {
		t.Errorf("a revert was compared with: %+v", h)
	}
	l = newLogRig(t)
	l.write(keyFor(v), "", "r1 50 a applied", "r1 60 end ok") // the log's start is gone
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, false); h != nil {
		t.Errorf("part of a run was compared with: %+v", h)
	}
}

func TestLoadHistorySkipsATornLine(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "", okRun("r1", 0, "a:60")...)
	l.write(keyFor(v), "", `RAW {"time":"2026-12-10T03:05:00Z","run_id":"r2","ru`)
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, false); h == nil || h.Steps["a"].Last != 60*time.Second {
		t.Errorf("%+v", h)
	}
}

func TestLoadHistoryReadsNoMoreThanItsCap(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "", okRun("r1", 0, "a:60")...)
	var junk []string
	for i := 0; i < 5010; i++ {
		junk = append(junk, fmt.Sprintf("RAW {\"time\":\"2026-12-10T04:00:00Z\",\"run_id\":\"j%d\",\"step\":\"x\",\"result\":\"failed\"}", i))
	}
	l.write(keyFor(v), "", junk...)
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, false); h != nil {
		t.Errorf("a run %d lines back was found: %+v", 5010, h)
	}
}

func TestLoadHistoryOfARunThatTookUnderFiveSecondsIsNone(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "", okRun("r1", 0, "a:4")...)
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, false); h != nil {
		t.Errorf("%+v", h)
	}
}

func TestLoadHistoryFallsBackToTheNewestOKRunOfOtherValues(t *testing.T) {
	l := newLogRig(t)
	mine, old, newer, failed := Values{"host": "a"}, Values{"host": "b"}, Values{"host": "c"}, Values{"host": "d"}
	l.write(keyFor(old), "", okRun("r1", 0, "a:11")...)
	l.write(keyFor(newer), "", okRun("r2", 100, "a:22")...)
	l.write(keyFor(failed), "", "r3 200 start", "r3 210 a failed", "r3 210 end failed")
	for i, v := range []Values{old, newer, failed} {
		l.touch(keyFor(v), t0.Add(time.Duration(i)*time.Hour))
	}
	// The newest log holds no ok run: it is skipped and the next is used.
	h := loadHistory(t.Context(), l.st, timingAction, nil, mine, false)
	if h == nil || !h.OtherValues || h.Steps["a"].Last != 22*time.Second {
		t.Fatalf("%+v", h)
	}
	// This log's own ok run comes first, and is not "other values".
	l.write(keyFor(mine), "", okRun("r4", 300, "a:5")...)
	if h := loadHistory(t.Context(), l.st, timingAction, nil, mine, false); h == nil || h.OtherValues || h.Steps["a"].Last != 5*time.Second {
		t.Errorf("%+v", h)
	}
}

func TestLoadHistoryTriesOnlyTheNewestThreeLogsOfOtherValues(t *testing.T) {
	l := newLogRig(t)
	mine := Values{"host": "a"}
	l.write(keyFor(Values{"host": "ok"}), "", okRun("r0", 0, "a:50")...)
	l.touch(keyFor(Values{"host": "ok"}), t0)
	for i := 1; i <= 3; i++ {
		v := Values{"host": fmt.Sprint("f", i)}
		l.write(keyFor(v), "", "r 0 start", "r 5 a failed", "r 5 end failed")
		l.touch(keyFor(v), t0.Add(time.Duration(i)*time.Hour))
	}
	if h := loadHistory(t.Context(), l.st, timingAction, nil, mine, false); h != nil {
		t.Errorf("the fourth newest log was read: %+v", h)
	}
}

func TestLoadHistoryOfAnActionWithoutValuesHasNoSiblings(t *testing.T) {
	l := newLogRig(t)
	l.write(keyFor(Values{"host": "b"}), "", okRun("r1", 0, "a:50")...)
	if h := loadHistory(t.Context(), l.st, timingAction, nil, nil, false); h != nil {
		t.Errorf("%+v", h)
	}
}

func TestLoadHistoryOfAnActionWithNoTargetLeavesOtherTargetsOut(t *testing.T) {
	l := newLogRig(t)
	// Another target's log, with no values, is newer than the log of other values.
	l.write("sys/res/act/target-eu", "", okRun("r1", 0, "a:50")...)
	l.write(keyFor(Values{"host": "b"}), "", okRun("r2", 0, "a:30")...)
	l.touch(keyFor(Values{"host": "b"}), t0)
	l.touch("sys/res/act/target-eu", t0.Add(time.Hour))
	h := loadHistory(t.Context(), l.st, timingAction, nil, Values{"host": "a"}, false)
	if h == nil || h.Steps["a"].Last != 30*time.Second {
		t.Errorf("%+v", h)
	}
}

type noSiblings struct{ store.Store }

func TestLoadHistoryOfAStoreWithoutSiblingsHasTheSameValuesOnly(t *testing.T) {
	l := newLogRig(t)
	l.write(keyFor(Values{"host": "b"}), "", okRun("r1", 0, "a:50")...)
	if h := loadHistory(t.Context(), noSiblings{l.st}, timingAction, nil, Values{"host": "a"}, false); h != nil {
		t.Errorf("%+v", h)
	}
}

func TestLoadHistoryAQuestionIsEitherAskedOrConfirmedByAnother(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "",
		"r1 0 start",
		"r1 5 handed awaiting",
		"r1 9 handed confirmed",
		"r1 20 signed confirmed confirmed_by=bob",
		"r1 30 soak parked",
		"r1 3630 soak waited",
		"r1 3640 end ok")
	h := loadHistory(t.Context(), l.st, timingAction, nil, v, false)
	if h == nil || !h.Steps["handed"].Question || !h.Steps["signed"].Question {
		t.Fatalf("%+v", h)
	}
	// The parked wait is no part of the total; the questions are 9s and 11s.
	if h.Total != 20*time.Second || h.Questions != 20*time.Second {
		t.Errorf("total %v, questions %v", h.Total, h.Questions)
	}
}

func TestLoadHistoryDoesNotTakeTheEndOfARunWhoseStartIsPastTheCap(t *testing.T) {
	l := newLogRig(t)
	v := Values{"host": "a"}
	l.write(keyFor(v), "", "r1 0 start", "r1 60 a applied", "r1 120 b applied", "r1 180 c applied", "r1 180 end ok")
	var junk []string
	for i := 0; i < 4997; i++ {
		junk = append(junk, fmt.Sprintf("RAW {\"time\":\"2026-12-10T04:00:00Z\",\"run_id\":\"j%d\",\"step\":\"x\",\"result\":\"failed\"}", i))
	}
	l.write(keyFor(v), "", junk...)
	// The cap ends at b: the run's end and its last two steps are read, not its start.
	if h := loadHistory(t.Context(), l.st, timingAction, nil, v, false); h != nil {
		t.Errorf("part of a run was compared with: %+v", h)
	}
}

func TestLoadHistoryOwnLogDoesNotTakeASiblingsPlace(t *testing.T) {
	l := newLogRig(t)
	mine := Values{"host": "a"}
	l.write(keyFor(mine), "", "r 0 start", "r 5 a failed", "r 5 end failed")
	l.touch(keyFor(mine), t0.Add(10*time.Hour))
	l.write(keyFor(Values{"host": "ok"}), "", okRun("r0", 0, "a:50")...)
	l.touch(keyFor(Values{"host": "ok"}), t0)
	for i := 1; i <= 2; i++ {
		v := Values{"host": fmt.Sprint("f", i)}
		l.write(keyFor(v), "", "r 0 start", "r 5 a failed", "r 5 end failed")
		l.touch(keyFor(v), t0.Add(time.Duration(i)*time.Hour))
	}
	if h := loadHistory(t.Context(), l.st, timingAction, nil, mine, false); h == nil || !h.OtherValues {
		t.Errorf("the ok log, third of the other logs, wasn't tried: %+v", h)
	}
}

func TestLoadHistoryOfATargetWithNoValuesHasNoSiblings(t *testing.T) {
	l := newLogRig(t)
	// Another target's log is a log beside this target's, but isn't of other values.
	l.write("sys/res/act/target-us", "", okRun("r1", 0, "a:50")...)
	l.write("sys/res/act/target-eu", "", "r 0 start", "r 5 a failed", "r 5 end failed")
	if h := loadHistory(t.Context(), l.st, timingAction, &target{name: "eu"}, nil, false); h != nil {
		t.Errorf("another target's run: %+v", h)
	}
}

func TestLoadHistoryOfAnActionWithNoTargetLeavesASubActionOut(t *testing.T) {
	l := newLogRig(t)
	// An action with a sub-action under it, as in "db replica promote standby": the folder
	// of the sub-action, with a log of its own, is not a log of other values.
	l.write("sys/res/act/standby", "", okRun("r1", 0, "a:50")...)
	l.touch("sys/res/act/standby", t0.Add(time.Hour))
	// A sub-action named in hex, but not 16 characters of it, is left out too.
	l.write("sys/res/act/beef", "", okRun("r3", 0, "a:70")...)
	l.touch("sys/res/act/beef", t0.Add(2*time.Hour))
	l.write(keyFor(Values{"host": "b"}), "", okRun("r2", 0, "a:30")...)
	l.touch(keyFor(Values{"host": "b"}), t0)
	if h := loadHistory(t.Context(), l.st, timingAction, nil, Values{"host": "a"}, false); h == nil || h.Steps["a"].Last != 30*time.Second {
		t.Errorf("%+v", h)
	}
}

func TestIsValueKeyIsHexOfTheLengthOfAKey(t *testing.T) {
	good := Values{"host": "a"}.key()
	if !isValueKey(good) {
		t.Fatalf("%q", good)
	}
	for _, name := range []string{"", good[:15], good + "0", strings.Repeat("g", len(good)), strings.Repeat("Z", len(good)), "target-" + good[:9]} {
		if isValueKey(name) {
			t.Errorf("%q taken for a key", name)
		}
	}
}

func TestStepTimesNeverTakeTimeAwayFromAStep(t *testing.T) {
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	h := stepTimes([]auditLine{
		{Run: "start", Time: at(100)},
		{Step: "a", Result: "applied", Time: at(90)}, // the clock went back
		{Step: "b", Result: "applied", Time: at(100)},
	})
	if h.Steps["a"].Last != 0 || h.Steps["b"].Last != 10*time.Second || h.Total != 10*time.Second {
		t.Errorf("%+v", h)
	}
}
