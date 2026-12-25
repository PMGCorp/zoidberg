package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/store"
)

// confirmByIdentity is a policy whose confirm rule is about who AWS says
// someone is: the dba group is two roles, and the person running it may not
// answer.
const confirmByIdentity = `{"identity": "sts",
 "principals": {"ops": ["AROAOPS:*", "AROAOTH:*"], "dba": ["AROADBA:*", "AROADBB:*"]},
 "targets": {"prod": {"rules": {"run": [{"groups": ["ops", "dba"]}],
   "confirm": [{"actions": ["s r"], "steps": ["promote"], "groups": ["dba"], "other": true}]}}}}`

// idWorld is a confirm world under a policy with principals, where each person
// has the session AWS gives them.
func newIDWorld(t *testing.T) *confirmWorld {
	t.Helper()
	dir := useSharedPolicy(t, confirmByIdentity)
	return sharedWorld(t, dir, `{"targets": {"prod": {"settings": {}}}}`)
}

// sharedWorld is a confirm world whose state is the team's, kept in dir.
func sharedWorld(t *testing.T, dir, targets string) *confirmWorld {
	t.Helper()
	w := newConfirmWorld(t, `{"state": `+teamState+`, "targets": `+strings.TrimPrefix(targets, `{"targets": `))
	w.state, w.shared = dir, true
	return w
}

// asID says who the program is, to the login name and to AWS.
func asID(w *confirmWorld, login, userID string) {
	w.as(login)
	fakeMu.Lock()
	fakeID = store.CallerIdentity{ARN: "arn:aws:sts::123456789012:assumed-role/" + strings.ToLower(strings.Fields(strings.ReplaceAll(userID, ":", " "))[0]) + "/" + login, UserID: userID, Account: "123456789012"}
	fakeMu.Unlock()
}

// answerFiles lists the answers kept in the state directory.
func answerFiles(t *testing.T, state string) []string {
	t.Helper()
	var out []string
	root := filepath.Join(state, "answers")
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

// Under principals the answer is kept under the name of whoever wrote it, the
// run takes that name as who confirmed, and the audit log has no answer line.
func TestConfirmByIdentityKeepsTheAnswerUnderTheWritersName(t *testing.T) {
	w := newIDWorld(t)
	asID(w, "carol", "AROAOPS:carol")
	bg := w.start("carol", promoteArgs...)
	run := w.awaiting("promote")

	// Not in the group; the runner's own role in the group's place; and another
	// session of the runner's role, which is the same person.
	asID(w, "dave", "AROAOTH:dave")
	_, _, err := w.exec("", "runs", "confirm", run, "promote", "--yes")
	if ExitCode(err) != ExitNotAllowed || !strings.Contains(err.Error(), "allows group dba") {
		t.Errorf("dave: exit %d, %v", ExitCode(err), err)
	}
	asID(w, "carol", "AROAOPS:carol2")
	if _, _, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); ExitCode(err) != ExitNotAllowed || !strings.Contains(err.Error(), "person running it") {
		t.Errorf("another session of the runner's role: exit %d, %v", ExitCode(err), err)
	}
	// AWS can't say.
	fakeMu.Lock()
	fakeIDErr = os.ErrDeadlineExceeded
	fakeMu.Unlock()
	if _, _, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); err == nil {
		t.Error("confirmed while AWS could not say who")
	}
	fakeMu.Lock()
	fakeIDErr = nil
	fakeMu.Unlock()
	if got := answerFiles(t, w.state); len(got) != 0 {
		t.Fatalf("a refused answer was kept: %v", got)
	}

	asID(w, "bob", "AROADBB:bob")
	if _, errOut, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	bg.wait(t)
	if bg.err != nil {
		t.Fatalf("%v\n%s", bg.err, bg.errOut)
	}
	files := answerFiles(t, w.state)
	if len(files) != 1 || !strings.HasPrefix(files[0], "AROADBB:bob/"+run+"/") {
		t.Errorf("answers %v, want one under AROADBB:bob", files)
	}
	for _, got := range w.ofStep("promote") {
		if strings.Contains(got, "via=confirm") {
			t.Errorf("the audit log has an answer line: %v", w.ofStep("promote"))
		}
	}
	if !strings.Contains(bg.errOut, "confirmed by AROADBB:bob") {
		t.Errorf("the run said:\n%s", bg.errOut)
	}
	if w.tool.post.applies != 1 {
		t.Errorf("the step after it ran %d times", w.tool.post.applies)
	}
	// Answered once: the next answer finds it so.
	asID(w, "eve", "AROADBA:eve")
	if _, _, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); ExitCode(err) != ExitUsage {
		t.Errorf("a second answer: exit %d, %v", ExitCode(err), err)
	}
}

// What `runs confirm` writes as an audit line, for a target the policy asks
// identity of but doesn't decide by it, has the identity AWS gave.
func TestConfirmLineHasTheIdentity(t *testing.T) {
	dir := useSharedPolicy(t, `{"identity": "sts", "targets": {"prod": {}}}`)
	w := sharedWorld(t, dir, confirmConfig)
	asID(w, "carol", "AROAOPS:carol")
	bg := w.start("carol", "--target", "team", "s", "r", "promote", "--confirm-wait", "20s")
	run := w.awaiting("promote")
	asID(w, "alice", "AROADBA:alice")
	if _, errOut, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	bg.wait(t)
	var line *auditLine
	for _, l := range w.lines() {
		if l.Via == "confirm" {
			line = &l
		}
	}
	if line == nil {
		t.Fatalf("no confirm line: %+v", w.lines())
	}
	if line.UserID != "AROADBA:alice" || line.Account != "123456789012" || !strings.Contains(line.Identity, "assumed-role/") {
		t.Errorf("the confirm line has no identity: %+v", line)
	}
}

// A step that has been answered while the run was stopped is answered: a second
// confirm of the same ask is refused, and nothing more is kept.
func TestASecondConfirmOfTheSameAskIsRefused(t *testing.T) {
	w := newIDWorld(t)
	asID(w, "carol", "AROAOPS:carol")
	_, _, err := w.exec("", append(promoteArgs[:len(promoteArgs):len(promoteArgs)], "--confirm-wait", "0")...)
	if ExitCode(err) != ExitNeedsPerson {
		t.Fatalf("the run: exit %d, %v", ExitCode(err), err)
	}
	run := w.awaiting("promote")
	asID(w, "bob", "AROADBB:bob")
	if _, errOut, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	asID(w, "eve", "AROADBA:eve")
	_, _, err = w.exec("", "runs", "confirm", run, "promote", "--yes")
	if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "was answered already") {
		t.Errorf("a second confirm: exit %d, %v", ExitCode(err), err)
	}
	if got := answerFiles(t, w.state); len(got) != 1 {
		t.Errorf("answers %v, want only the first", got)
	}
}

// An answer kept under its writer's name isn't in the run's log, so a run killed
// while waiting can't say whether it was answered. Resuming is right either way:
// with no answer it asks again, with one it goes on.
func TestARunKilledWhileWaitingByIdentity(t *testing.T) {
	w := newIDWorld(t)
	asID(w, "carol", "AROAOPS:carol")
	args := append(slices.Clip(promoteArgs), "--confirm-wait", "0")
	if _, _, err := w.exec("", args...); ExitCode(err) != ExitNeedsPerson {
		t.Fatalf("the run: exit %d, %v", ExitCode(err), err)
	}
	run := w.awaiting("promote")
	// What a kill leaves: nothing after the line that says it is waiting.
	killed := func() {
		t.Helper()
		_ = filepath.WalkDir(w.state, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || d.Name() != "audit.jsonl" {
				return nil
			}
			data, _ := os.ReadFile(path)
			last := strings.LastIndex(string(data), `"result":"awaiting"`)
			end := last + strings.IndexByte(string(data[last:]), '\n') + 1
			if err := os.WriteFile(path, data[:end], 0o600); err != nil {
				t.Fatal(err)
			}
			return nil
		})
	}
	says := func() {
		t.Helper()
		killed()
		if out := w.mustExec("runs", "show", run); !strings.Contains(out, "their answer, if given, isn't shown here: resume it") {
			t.Errorf("runs show:\n%s", out)
		}
	}
	says()

	if _, _, err := w.exec("", append(args, "--resume")...); ExitCode(err) != ExitNeedsPerson || w.tool.post.applies != 0 {
		t.Fatalf("resumed with no answer: exit %d, %v", ExitCode(err), err)
	}
	asID(w, "bob", "AROADBB:bob")
	if _, errOut, err := w.exec("", "runs", "confirm", run, "promote", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	says()

	asID(w, "carol", "AROAOPS:carol")
	if _, errOut, err := w.exec("", append(args, "--resume")...); err != nil {
		t.Fatalf("resumed with an answer: %v\n%s", err, errOut)
	}
	if w.tool.post.applies != 1 {
		t.Errorf("post applied %d times, want 1", w.tool.post.applies)
	}
}

// A runner whom the rule allows to answer is asked, as without the rule: the
// step is not handed to anyone, and no answer is waited for.
func TestARunnerTheRuleAllowsIsAskedAndNotHandedOff(t *testing.T) {
	dir := useSharedPolicy(t, `{"identity": "sts",
	 "principals": {"dba": ["AROADBA:*"]},
	 "targets": {"prod": {"rules": {"run": [{"groups": ["dba"]}],
	   "confirm": [{"actions": ["s r"], "steps": ["promote"], "groups": ["dba"]}]}}}}`)
	w := sharedWorld(t, dir, `{"targets": {"prod": {"settings": {}}}}`)
	asID(w, "carol", "AROADBA:carol")
	_, _, _ = w.exec("", "--target", "prod", "s", "r", "promote", "--confirm-wait", "0")
	for _, l := range w.lines() {
		if l.Result == "awaiting" {
			t.Errorf("the step was handed off to someone else: %+v", l)
		}
	}
	if got := answerFiles(t, w.state); len(got) != 0 {
		t.Errorf("answers %v", got)
	}
}

// "other" is not satisfied when the run doesn't say who runs it: nobody can be
// told apart from them.
func TestOtherNeedsToKnowTheRunner(t *testing.T) {
	pr := &principals{groups: map[string][]string{"dba": {"AROADBA:*"}}}
	tgt := &target{name: "prod"}
	rule := confirmRule{Groups: []string{"dba"}, Other: true}
	if why := rule.refusesID(tgt, pr, "AROADBA:bob", ""); !strings.Contains(why, "doesn't say who runs it") {
		t.Errorf("an unknown runner: %q", why)
	}
	if why := rule.refusesID(tgt, pr, "AROADBA:bob", "AROADBA:bob2"); !strings.Contains(why, "person running it") {
		t.Errorf("the runner's own role: %q", why)
	}
	if why := rule.refusesID(tgt, pr, "AROADBA:bob", "AROAOPS:carol"); why != "" {
		t.Errorf("someone else: %q", why)
	}
}

// A run waiting in the history of a build that didn't ask by identity has no ask
// to answer under: confirm says so and writes nothing.
func TestAnAwaitingLineWithoutAnAskIsNotAnswered(t *testing.T) {
	w := newIDWorld(t)
	asID(w, "carol", "AROAOPS:carol")
	_, _, err := w.exec("", append(promoteArgs[:len(promoteArgs):len(promoteArgs)], "--confirm-wait", "0")...)
	if ExitCode(err) != ExitNeedsPerson {
		t.Fatalf("the run: exit %d, %v", ExitCode(err), err)
	}
	run := w.awaiting("promote")
	_ = filepath.WalkDir(w.state, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "audit.jsonl" {
			return nil
		}
		data, _ := os.ReadFile(path)
		var out strings.Builder
		for line := range strings.Lines(string(data)) {
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) != nil {
				t.Fatalf("a line of the audit log: %q", line)
			}
			delete(m, "ask")
			b, _ := json.Marshal(m)
			out.Write(b)
			out.WriteByte('\n')
		}
		if err := os.WriteFile(path, []byte(out.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	asID(w, "bob", "AROADBB:bob")
	_, _, err = w.exec("", "runs", "confirm", run, "promote", "--yes")
	if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "didn't ask by identity") {
		t.Errorf("exit %d, %v", ExitCode(err), err)
	}
	if got := answerFiles(t, w.state); len(got) != 0 {
		t.Errorf("answers %v", got)
	}
}
