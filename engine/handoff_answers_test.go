package engine

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/store"
)

// answersRun is a handed-off step whose answers are kept under their writers'
// names, in a store of its own, and not in the audit log.
type answersRun struct {
	*handoffRun
	base string
	st   store.Answers
}

func newAnswersRun(t *testing.T) *answersRun {
	t.Helper()
	h := newHandoffRun(t, false)
	base := t.TempDir()
	st := store.Local(base).(store.Answers)
	h.h.Answers, h.h.AcceptID = st, func(w string) string {
		if w == "AROAX:runner" {
			return "that is the person running it"
		}
		return ""
	}
	h.r.Handoffs = map[string]Handoff{"promote": h.h}
	return &answersRun{handoffRun: h, base: base, st: st}
}

// ask is the ask on the newest awaiting line.
func (a *answersRun) ask() string {
	a.t.Helper()
	ask := ""
	for _, r := range readAudit(a.t, a.r.AuditPath) {
		if r.Result == Awaiting {
			ask = r.Ask
		}
	}
	if ask == "" {
		a.t.Fatal("no awaiting line with an ask")
	}
	return ask
}

// put stores an answer under the writer's name.
func (a *answersRun) put(writer, run, ask string, ans Answer) {
	a.t.Helper()
	ans.RunID, ans.Step, ans.Ask, ans.Time = run, "promote", ask, time.Now().UTC()
	if ans.Process == "" {
		ans.Process = fingerprint(a.r.Version, a.r.Steps)
	}
	data, err := json.Marshal(ans)
	if err != nil {
		a.t.Fatal(err)
	}
	if err := a.st.PutAnswer(a.t.Context(), AnswerName(writer, run, "promote", ask), data); err != nil {
		a.t.Fatal(err)
	}
}

func TestAnswersAreTakenFromTheNameTheyAreKeptUnder(t *testing.T) {
	SetCaller(Caller{Identity: "arn:aws:sts::123456789012:assumed-role/ops/runner", UserID: "AROAX:runner", Account: "123456789012"})
	t.Cleanup(func() { SetCaller(Caller{}) })
	a := newAnswersRun(t)
	a.r.ConfirmWait = 10 * time.Second
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		run := a.waiting()
		ask := a.ask()
		// The runner may not answer, whatever its answer says; an answer to another
		// ask is none; one that names someone else in its text is still its writer's.
		a.put("AROAX:runner", run, ask, Answer{Result: Confirmed})
		a.put("AROAX:dana", run, "another-ask", Answer{Result: Confirmed})
		a.out.said(10*time.Second, "ignored the answer of step promote by AROAX:runner")
		data := `{"run_id":"` + run + `","step":"promote","ask":"` + ask + `","result":"confirmed","user":"somebody-else","process":"` + fingerprint(a.r.Version, a.r.Steps) + `"}`
		if err := a.st.PutAnswer(t.Context(), AnswerName("AROAX:erin", run, "promote", ask), []byte(data)); err != nil {
			t.Error(err)
		}
	}()
	if err := a.run(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, a.out.String())
	}
	wg.Wait()
	recs := readAudit(t, a.r.AuditPath)
	if got := results(recs); !equalResults(got, Awaiting, Confirmed, Applied) {
		t.Fatalf("results %v: no line of the audit log is an answer", got)
	}
	if recs[1].ConfirmedBy != "AROAX:erin" {
		t.Errorf("confirmed by %q, want the name the answer was kept under", recs[1].ConfirmedBy)
	}
	if recs[0].Ask == "" || recs[0].UserID != "AROAX:runner" || recs[0].Account != "123456789012" || !strings.Contains(recs[0].Identity, "assumed-role/ops/runner") {
		t.Errorf("the awaiting line: %+v", recs[0])
	}
	if strings.Count(a.out.String(), "ignored") != 1 {
		t.Errorf("one answer was ignored, once:\n%s", a.out.String())
	}
}

func TestAnAnswerNeedsTheCurrentAsk(t *testing.T) {
	a := newAnswersRun(t)
	if err := a.run(t.Context()); !Awaited(err) {
		t.Fatalf("err = %v", err)
	}
	run, ask := <-a.runID, a.ask()
	a.put("AROAX:dana", run, "an-old-ask", Answer{Result: Confirmed})
	a.r.Resume = true
	if err := a.run(t.Context()); !Awaited(err) {
		t.Fatalf("an answer to another ask went on: %v", err)
	}
	if got := a.ask(); got != ask {
		t.Errorf("a resume that nothing answered asked with %q, not the ask %q it had", got, ask)
	}
	// One to the ask it has, given while the run was stopped, is found.
	a.put("AROAX:dana", run, ask, Answer{Result: Confirmed})
	a.out.Reset()
	if err := a.run(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, a.out.String())
	}
	if a.after.applies != 1 || strings.Contains(a.out.String(), "awaiting") {
		t.Errorf("applies %d:\n%s", a.after.applies, a.out.String())
	}
	if last := readAudit(t, a.r.AuditPath); last[len(last)-2].ConfirmedBy != "AROAX:dana" {
		t.Errorf("%+v", last)
	}
}

func TestADeclineIsUsedUpAndTheNextAskIsNew(t *testing.T) {
	a := newAnswersRun(t)
	a.r.ConfirmWait = 10 * time.Second
	go func() {
		run := a.waiting()
		a.put("AROAX:dana", run, a.ask(), Answer{Result: Refused, Error: "not yet"})
	}()
	err := a.run(t.Context())
	if !strings.Contains(err.Error(), "declined by AROAX:dana: not yet") {
		t.Fatalf("err = %v", err)
	}
	first := a.ask()
	a.r.Resume, a.r.ConfirmWait = true, 0
	if err := a.run(t.Context()); !Awaited(err) {
		t.Fatalf("a resume after a decline: %v", err)
	}
	if second := a.ask(); second == first {
		t.Errorf("the next ask is the old one, %q: its decline would answer it", first)
	}
}

func TestTheNewestAcceptedAnswerWinsAndAnotherVersionIsIgnored(t *testing.T) {
	a := newAnswersRun(t)
	if err := a.run(t.Context()); !Awaited(err) {
		t.Fatal(err)
	}
	run, ask := <-a.runID, a.ask()
	a.put("AROAX:dana", run, ask, Answer{Result: Refused, Error: "no"})
	a.put("AROAX:erin", run, ask, Answer{Result: Confirmed})
	a.put("AROAX:mallory", run, ask, Answer{Result: Confirmed, Process: "other"})
	older := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(a.base, "answers", AnswerName("AROAX:dana", run, "promote", ask)), older, older); err != nil {
		t.Fatal(err)
	}
	a.r.Resume = true
	if err := a.run(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, a.out.String())
	}
	if last := readAudit(t, a.r.AuditPath); last[len(last)-2].ConfirmedBy != "AROAX:erin" {
		t.Errorf("%+v", last)
	}
	if !strings.Contains(a.out.String(), "by AROAX:mallory: it was made against another version of the steps") {
		t.Errorf("another version isn't said:\n%s", a.out.String())
	}
}

// Of two answers by people the run accepts, the newer one decides, whichever
// way: a decline given after a confirm is the answer.
func TestANewerDeclineBeatsAnOlderConfirm(t *testing.T) {
	a := newAnswersRun(t)
	if err := a.run(t.Context()); !Awaited(err) {
		t.Fatal(err)
	}
	run, ask := <-a.runID, a.ask()
	a.put("AROAX:erin", run, ask, Answer{Result: Confirmed})
	a.put("AROAX:dana", run, ask, Answer{Result: Refused, Error: "no"})
	older := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(a.base, "answers", AnswerName("AROAX:erin", run, "promote", ask)), older, older); err != nil {
		t.Fatal(err)
	}
	a.r.Resume = true
	err := a.run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "declined by AROAX:dana") {
		t.Fatalf("err = %v\n%s", err, a.out.String())
	}
	if a.after.applies != 0 {
		t.Errorf("the step after it ran %d times", a.after.applies)
	}
}
