package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
