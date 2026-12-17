package cli

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/store"
)

// planByIdentity: a plan is required on prod, and approved by the dba group,
// which is two roles; the ops group makes plans.
const planByIdentity = `{"identity": "sts",
 "principals": {"ops": ["AROAOPS:*"], "dba": ["AROADBA:*", "AROADBB:*"]},
 "targets": {"prod": {"require_plan": true, "rules": {"run": [{"groups": ["ops", "dba"]}],
   "approve": {"groups": ["dba"]}}}}}`

func idNow(userID string) {
	fakeMu.Lock()
	fakeID = store.CallerIdentity{ARN: "arn:aws:sts::123456789012:assumed-role/x/" + userID, UserID: userID, Account: "123456789012"}
	fakeMu.Unlock()
}

// Under principals a plan is made and approved under the names of whoever did
// it, and apply reads those names, not the plan file.
func TestPlanApprovalsByIdentity(t *testing.T) {
	dir := useSharedPolicy(t, planByIdentity)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	asBuild(t, "v1.0.0")
	file := filepath.Join(t.TempDir(), "change.plan")
	run := func(args ...string) (*reasonTool, error) {
		rt := newReasonTool()
		if len(args) == 2 && args[0] == "--apply" {
			_, _, err := policyRun(t, rt.systems(), cfg, "apply", args[1])
			return rt, err
		}
		_, _, err := policyRun(t, rt.systems(), cfg, append([]string{"--target", "prod", "s", "r", "deploy"}, args...)...)
		return rt, err
	}
	plan := func(args ...string) error {
		_, _, err := policyRun(t, newReasonTool().systems(), cfg, args...)
		return err
	}

	idNow("AROAOPS:carol")
	if _, err := run("--plan", file); err != nil {
		t.Fatal(err)
	}
	if got := answerFiles(t, dir); len(got) != 1 || !strings.HasPrefix(got[0], "AROAOPS:carol/plans/") || !strings.HasSuffix(got[0], "/made.json") {
		t.Fatalf("answers %v, want made.json under the planner", got)
	}

	// Not approved: apply says approve it again.
	if rt, err := run("--apply", file); ExitCode(err) != ExitPlanRefused || steps(rt) != 0 {
		t.Errorf("an unapproved plan: exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
	}
	// Approving: not in rules.approve; a session of the planner's role.
	idNow("AROAOPS:dave")
	if err := plan("plan", "approve", file); ExitCode(err) != ExitNotAllowed {
		t.Errorf("a principal outside rules.approve: exit %d (%v)", ExitCode(err), err)
	}
	if got := answerFiles(t, dir); len(got) != 1 {
		t.Errorf("a refused approval was kept: %v", got)
	}
	// The plan file can't stand in for the store: someone who says they approved
	// it in the file, and has nothing under their key, is not an approval.
	idNow("AROADBA:erin")
	if err := plan("plan", "approve", file); err != nil {
		t.Fatalf("a dba approved: %v", err)
	}
	if got := answerFiles(t, dir); len(got) != 2 {
		t.Errorf("answers %v, want made and approved", got)
	}
	idNow("AROAOPS:carol")
	rt, err := run("--apply", file)
	if err != nil || steps(rt) == 0 {
		t.Fatalf("apply of an approved plan: %v, steps %d", err, steps(rt))
	}
}

// Whoever made the plan can't approve it, even as a dba and under another
// session of their role; and an approval that rules.approve doesn't allow, kept
// under a key, doesn't stand at apply.
func TestPlanApprovalNeedsSomeoneElse(t *testing.T) {
	dir := useSharedPolicy(t, planByIdentity)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	asBuild(t, "v1.0.0")
	file := filepath.Join(t.TempDir(), "change.plan")
	idNow("AROADBA:alice")
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy", "--plan", file); err != nil {
		t.Fatal(err)
	}
	idNow("AROADBA:alice2")
	_, _, err := policyRun(t, newReasonTool().systems(), cfg, "plan", "approve", file)
	if ExitCode(err) != ExitPlanRefused || !strings.Contains(err.Error(), "someone else") {
		t.Errorf("another session of the planner's role: exit %d (%v)", ExitCode(err), err)
	}
	// An approval put in the store by someone rules.approve doesn't allow, or by
	// the planner's role, doesn't make the plan applicable.
	answers := store.Local(dir).(store.Answers)
	p, rerr := readPlan(file)
	if rerr != nil {
		t.Fatal(rerr)
	}
	for _, w := range []string{"AROAOPS:dave", "AROADBA:alice2"} {
		if err := keepPlanNote(t.Context(), answers, w, planApproved, p); err != nil {
			t.Fatal(err)
		}
	}
	p.Approved = &planApproval{By: "alice2", At: now()}
	p.Approved.Sum = p.Approved.sum(p.Digest)
	if err := p.write(file, true); err != nil {
		t.Fatal(err)
	}
	rt := newReasonTool()
	_, _, err = policyRun(t, rt.systems(), cfg, "apply", file)
	if ExitCode(err) != ExitNotAllowed || steps(rt) != 0 {
		t.Errorf("approvals nobody may give: exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
	}
	idNow("AROADBB:bob")
	if err := keepPlanNote(t.Context(), answers, "AROADBB:bob", planApproved, p); err != nil {
		t.Fatal(err)
	}
	rt = newReasonTool()
	if _, _, err = policyRun(t, rt.systems(), cfg, "apply", file); err != nil || steps(rt) == 0 {
		t.Errorf("approved by another role's dba: %v, steps %d", err, steps(rt))
	}
}

// denyingStore keeps answers, and refuses to write or delete: the bucket that
// has the Deny of the guide.
type denyingStore struct{ store.Store }

func (d denyingStore) PutAnswer(context.Context, string, []byte) error {
	return errors.New("AccessDenied")
}
func (d denyingStore) DeleteAnswer(context.Context, string) error { return errors.New("AccessDenied") }
func (d denyingStore) GetAnswer(ctx context.Context, n string) (store.Answer, error) {
	return d.Store.(store.Answers).GetAnswer(ctx, n)
}
func (d denyingStore) AnswerWriters(ctx context.Context) ([]string, error) {
	return d.Store.(store.Answers).AnswerWriters(ctx)
}

// policy identity --check expects the store to refuse a write and a delete under
// another principal's name; if either goes through, it cleans up and says so.
func TestPolicyIdentityCheck(t *testing.T) {
	dir := useSharedPolicy(t, planByIdentity)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	idNow("AROAOPS:carol")

	fakeMu.Lock()
	fakeWrap = func(s store.Store) store.Store { return denyingStore{s} }
	fakeMu.Unlock()
	t.Cleanup(func() { fakeMu.Lock(); fakeWrap = nil; fakeMu.Unlock() })
	out, _, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "identity", "--check")
	if err != nil || !strings.Contains(out, "both refused") || !strings.Contains(out, "AROAOPS:carol") {
		t.Errorf("a bucket that refuses: %v\n%s", err, out)
	}

	fakeMu.Lock()
	fakeWrap = nil
	fakeMu.Unlock()
	_, _, err = policyRun(t, newReasonTool().systems(), cfg, "policy", "identity", "--check")
	if ExitCode(err) != ExitFailed || !strings.Contains(err.Error(), "accepted") || !strings.Contains(err.Error(), "removed again") {
		t.Errorf("a bucket that accepts: exit %d, %v", ExitCode(err), err)
	}
	if got := answerFiles(t, dir); len(got) != 0 {
		t.Errorf("the check left %v", got)
	}
}

// A plan can't be made when AWS can't say who is making it, and that leaves no
// plan file behind: apply would refuse it anyway, as made by no one.
func TestPlanWhenAWSCantSayLeavesNoFile(t *testing.T) {
	useSharedPolicy(t, planByIdentity)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	asBuild(t, "v1.0.0")
	fakeMu.Lock()
	fakeIDErr = errors.New("no route")
	fakeMu.Unlock()
	t.Cleanup(func() { fakeMu.Lock(); fakeIDErr = nil; fakeMu.Unlock() })
	file := filepath.Join(t.TempDir(), "change.plan")
	rt := newReasonTool()
	_, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy", "--plan", file)
	if ExitCode(err) != ExitPolicy {
		t.Errorf("exit %d (%v), want %d", ExitCode(err), err, ExitPolicy)
	}
	if _, serr := os.Stat(file); !errors.Is(serr, fs.ErrNotExist) {
		t.Errorf("a plan file was left behind: %v", serr)
	}
}

// A plan approved under a key, with no record that anyone made it, doesn't apply:
// there is nobody the approver could be told apart from.
func TestApplyNeedsARecordedMaker(t *testing.T) {
	dir := useSharedPolicy(t, planByIdentity)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	asBuild(t, "v1.0.0")
	file := filepath.Join(t.TempDir(), "change.plan")
	idNow("AROAOPS:carol")
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy", "--plan", file); err != nil {
		t.Fatal(err)
	}
	idNow("AROADBA:erin")
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "plan", "approve", file); err != nil {
		t.Fatal(err)
	}
	p, err := readPlan(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Local(dir).(store.Answers).DeleteAnswer(t.Context(), planName("AROAOPS:carol", p.Digest, planMade)); err != nil {
		t.Fatal(err)
	}
	rt := newReasonTool()
	_, _, err = policyRun(t, rt.systems(), cfg, "apply", file)
	if ExitCode(err) != ExitPlanRefused || steps(rt) != 0 {
		t.Errorf("apply with an approval and no maker: exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
	}
}

// Who may approve is decided by the identity AWS gives, not by the login name:
// a login the machine puts in no group, so not in the policy's dba group by name, still approves as a dba by identity.
func TestApprovalByIdentityIgnoresTheLoginName(t *testing.T) {
	useSharedPolicy(t, planByIdentity)
	oldGroups := groupsOf
	groupsOf = func(string) ([]string, error) { return nil, nil }
	t.Cleanup(func() { groupsOf = oldGroups })
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	asBuild(t, "v1.0.0")
	file := filepath.Join(t.TempDir(), "change.plan")
	idNow("AROAOPS:carol")
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy", "--plan", file); err != nil {
		t.Fatal(err)
	}
	idNow("AROADBA:erin")
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "plan", "approve", file); err != nil {
		t.Errorf("a dba by identity, with a login the machine has no groups for: exit %d, %v", ExitCode(err), err)
	}
}

// The approver must differ from every maker, not only the first: a second made.json
// for the digest, under the approver's role, is enough to refuse.
func TestPlanApproverDiffersFromEveryMaker(t *testing.T) {
	dir := useSharedPolicy(t, planByIdentity)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	asBuild(t, "v1.0.0")
	file := filepath.Join(t.TempDir(), "change.plan")
	idNow("AROADBA:alice")
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy", "--plan", file); err != nil {
		t.Fatal(err)
	}
	p, err := readPlan(file)
	if err != nil {
		t.Fatal(err)
	}
	// Written by hand: a second maker, who sorts after the first.
	if err := keepPlanNote(t.Context(), store.Local(dir).(store.Answers), "AROADBB:carol", planMade, p); err != nil {
		t.Fatal(err)
	}
	idNow("AROADBB:bob")
	_, _, err = policyRun(t, newReasonTool().systems(), cfg, "plan", "approve", file)
	if ExitCode(err) != ExitPlanRefused || !strings.Contains(err.Error(), "AROADBB:carol") {
		t.Errorf("approved by the second maker's role: exit %d (%v)", ExitCode(err), err)
	}
}
