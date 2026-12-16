package cli

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/store"
)

// guardedTargets has guards of several kinds, settings, and a target with none.
const guardedTargets = `{
	"prod": {"min_build": "v1.2.0", "require_reason": true, "production": true,
		"windows": [{"days": "mon-sun", "from": "00:00", "to": "23:59", "zone": "UTC"}],
		"rules": {"run": [{"actions": ["s r deploy"], "users": ["alice"]}]},
		"settings": {"host": "db.prod"}},
	"dev": {"settings": {"host": "db.dev"}}}`

// What export prints, read as the policy, is the policy the file already meant:
// diff against it finds nothing, and the file's settings and a target without a
// guard are not in it.
func TestPolicyExportRoundTrip(t *testing.T) {
	useSharedPolicy(t, `{}`)
	cfg := policyConfig(t, guardedTargets, teamState)
	out, errOut, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "export")
	if err != nil {
		t.Fatalf("export: %v\n%s", err, errOut)
	}
	if !strings.Contains(errOut, "dev") {
		t.Errorf("export doesn't say it left dev out:\n%s", errOut)
	}
	var p struct {
		Closed  bool                      `json:"closed"`
		Targets map[string]map[string]any `json:"targets"`
	}
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatalf("export is not JSON: %v\n%s", err, out)
	}
	if p.Closed || len(p.Targets) != 1 || p.Targets["prod"] == nil {
		t.Fatalf("export = %s, want prod only and not closed", out)
	}
	for _, left := range []string{"settings", "secrets", "approve", "null"} {
		if strings.Contains(out, left) {
			t.Errorf("export has %q:\n%s", left, out)
		}
	}
	// The tool reading it as its policy sees no difference.
	useSharedPolicy(t, out)
	out2, errOut, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "diff")
	if err != nil || !strings.Contains(out2, "agree") {
		t.Errorf("diff against its own export: %v\n%s\n%s", err, out2, errOut)
	}
	// And it governs the same: prod still wants a reason.
	rt := newReasonTool()
	asBuild(t, "v1.2.0")
	if _, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy"); ExitCode(err) != ExitUsage || steps(rt) != 0 {
		t.Errorf("a run without a reason: exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
	}
	// --closed says so.
	useSharedPolicy(t, `{}`)
	out, _, err = policyRun(t, newReasonTool().systems(), cfg, "policy", "export", "--closed")
	if err != nil || !strings.Contains(out, `"closed": true`) {
		t.Errorf("export --closed: %v\n%s", err, out)
	}
}

func TestPolicyDiff(t *testing.T) {
	useSharedPolicy(t, prodMinPolicy)
	cfg := policyConfig(t, looseTargets, teamState)
	_, errOut, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "diff")
	if ExitCode(err) != ExitWouldChange {
		t.Fatalf("diff: exit %d (%v), want %d\n%s", ExitCode(err), err, ExitWouldChange, errOut)
	}
	out, _, _ := policyRun(t, newReasonTool().systems(), cfg, "policy", "diff")
	for _, want := range []string{"target prod: min_build", `"v0.0.1"`, `"v9.0.0"`, "target prod: require_reason"} {
		if !strings.Contains(out, want) {
			t.Errorf("diff lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "dev") {
		t.Errorf("diff names dev, which the policy doesn't list and doesn't close:\n%s", out)
	}
	// JSON: one object per difference.
	out, _, _ = policyRun(t, newReasonTool().systems(), cfg, "policy", "diff", "--output", "json")
	if n := strings.Count(strings.TrimSpace(out), "\n") + 1; n != 2 || !strings.Contains(out, `"member":"min_build"`) {
		t.Errorf("diff --output json:\n%s", out)
	}
	// A closed policy that doesn't list dev: dev is a difference, and a policy-only target is said.
	useSharedPolicy(t, `{"closed": true, "targets": {"prod": {"min_build": "v0.0.1"}, "ghost": {"min_build": "v1.0.0"}}}`)
	out, _, err = policyRun(t, newReasonTool().systems(), cfg, "policy", "diff")
	if ExitCode(err) != ExitWouldChange || !strings.Contains(out, "target dev: not in the shared policy") || !strings.Contains(out, "target ghost is in the shared policy and not on this machine") {
		t.Errorf("closed diff: exit %d\n%s", ExitCode(err), out)
	}
	// A policy that agrees, even in what it leaves empty, is exit 0.
	useSharedPolicy(t, `{"targets": {"prod": {"min_build": "v0.0.1"}}}`)
	if out, _, err = policyRun(t, newReasonTool().systems(), cfg, "policy", "diff"); err != nil {
		t.Errorf("agreeing diff: %v\n%s", err, out)
	}
	// Unreadable: 14.
	useSharedPolicy(t, `<html>`)
	if _, _, err = policyRun(t, newReasonTool().systems(), cfg, "policy", "diff"); ExitCode(err) != ExitPolicy {
		t.Errorf("unreadable: exit %d (%v), want %d", ExitCode(err), err, ExitPolicy)
	}
	// No shared policy in the build: nothing to compare.
	old := SharedPolicy
	SharedPolicy = nil
	defer func() { SharedPolicy = old }()
	if _, _, err = policyRun(t, newReasonTool().systems(), cfg, "policy", "diff"); ExitCode(err) != ExitUsage {
		t.Errorf("no shared policy: exit %d (%v), want %d", ExitCode(err), err, ExitUsage)
	}
}

// In observe mode nothing is governed or refused: the file's guard is used and
// where the policy differs is said.
func TestSharedPolicyObserve(t *testing.T) {
	dir := useSharedPolicy(t, `{"closed": true, "targets": {"prod": {"min_build": "v9.0.0", "require_reason": true}}}`)
	SharedPolicy.Observe = true
	cfg := policyConfig(t, looseTargets, teamState)
	asBuild(t, "v1.0.0")

	// A changing run on prod, with no reason and an old build, runs as the file says, and says what differs.
	rt := newReasonTool()
	_, errOut, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy")
	if err != nil || steps(rt) == 0 {
		t.Fatalf("observe refused a run: %v (steps %d)\n%s", err, steps(rt), errOut)
	}
	for _, want := range []string{"target prod: min_build", "target prod: require_reason"} {
		if !strings.Contains(errOut, want) {
			t.Errorf("run says nothing of %q:\n%s", want, errOut)
		}
	}
	// The start line says the policy was only observed.
	if a := readAudits(t, dir); !strings.Contains(a, `"policy":"observed v7 sha256:`) {
		t.Errorf("start line does not say observed:\n%s", a)
	}
	// A target a closed policy doesn't list is said, not refused.
	rt = newReasonTool()
	_, errOut, err = policyRun(t, rt.systems(), cfg, "--target", "dev", "s", "r", "deploy")
	if err != nil || steps(rt) == 0 || !strings.Contains(errOut, "not in the shared policy") {
		t.Errorf("dev: %v (steps %d)\n%s", err, steps(rt), errOut)
	}
	// check and config show say it too.
	_, errOut, _ = policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "check")
	if !strings.Contains(errOut, "target prod: min_build") {
		t.Errorf("check:\n%s", errOut)
	}
	out, _, err := policyRun(t, newReasonTool().systems(), cfg, "s", "config", "show")
	if err != nil || !strings.Contains(out, "observed: target prod: min_build") {
		t.Errorf("config show: %v\n%s", err, out)
	}
	// An unreadable policy is a note, and a run still happens, with the state wherever the file says.
	useSharedPolicy(t, `<html>`)
	SharedPolicy.Observe = true
	rt = newReasonTool()
	_, errOut, err = policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy")
	if err != nil || steps(rt) == 0 || !strings.Contains(errOut, "only observes it") {
		t.Errorf("unreadable under observe: %v (steps %d)\n%s", err, steps(rt), errOut)
	}
	// rules explain says the file is what a run is held to.
	out, _, _ = policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "rules", "explain", "s", "r", "deploy")
	if !strings.Contains(out, "the targets file is what a run is held to") || strings.Contains(out, "may not be what a run is held to") {
		t.Errorf("rules explain under observe:\n%s", out)
	}
	// Not observing, the same policy refuses.
	SharedPolicy.Observe = false
	if _, _, err = policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy"); ExitCode(err) != ExitPolicy {
		t.Errorf("enforcing: exit %d, want %d", ExitCode(err), ExitPolicy)
	}
}

// What the policy refuses is said before the store is opened, so a bucket that is
// down or wrong doesn't hide it behind exit 2; a store that fails for a target
// the policy has no objection to is still the store's error.
func TestSharedPolicyStopsBeforeTheStore(t *testing.T) {
	useSharedPolicy(t, `{"targets": {"prod": {"require_reason": true}}}`)
	const brokenState = `{"nosuchstore": {"bucket": "x"}}`
	cfg := policyConfig(t, looseTargets, brokenState)
	// prod is governed and its state is not the team's: 14, not the store's 2.
	_, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy", "--reason", "x")
	if ExitCode(err) != ExitPolicy {
		t.Errorf("governed target, broken state: exit %d (%v), want %d", ExitCode(err), err, ExitPolicy)
	}
	// dev is not governed and the policy is fine: the store's own error.
	_, _, err = policyRun(t, newReasonTool().systems(), cfg, "--target", "dev", "s", "r", "deploy")
	if ExitCode(err) != ExitUsage {
		t.Errorf("ungoverned target, broken state: exit %d (%v), want %d", ExitCode(err), err, ExitUsage)
	}
	// An unreadable policy is 14 whatever the state is.
	useSharedPolicy(t, `<html>`)
	_, _, err = policyRun(t, newReasonTool().systems(), cfg, "--target", "dev", "s", "r", "deploy")
	if ExitCode(err) != ExitPolicy {
		t.Errorf("unreadable policy, broken state: exit %d (%v), want %d", ExitCode(err), err, ExitPolicy)
	}
}

// A policy over the cap is refused, naming the cap, however a store reads it.
func TestSharedPolicyTooLarge(t *testing.T) {
	useSharedPolicy(t, `{"targets": {}}`+strings.Repeat(" ", store.MaxPolicySize))
	cfg := policyConfig(t, looseTargets, teamState)
	_, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "dev", "s", "r", "deploy")
	if ExitCode(err) != ExitPolicy || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a policy over the cap: exit %d (%v), want %d naming the size", ExitCode(err), err, ExitPolicy)
	}
}

// The state pin is the one refusal that doesn't depend on the policy's contents,
// so observe and diff say it: a machine whose state is not the team's would be
// refused on the day the policy is enforced.
func TestObserveAndDiffSayTheStatePin(t *testing.T) {
	useSharedPolicy(t, `{"targets": {"prod": {"min_build": "v0.0.1"}}}`)
	asBuild(t, "v1.0.0")
	elsewhere := `{"fakestate": {"bucket": "someone-elses", "prefix": "x"}}`
	cfg := policyConfig(t, looseTargets, elsewhere)
	teams := policyConfig(t, looseTargets, teamState)

	out, _, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "diff")
	if ExitCode(err) != ExitWouldChange || !strings.Contains(out, "target prod: enforcing the shared policy would refuse its runs") {
		t.Errorf("diff with another bucket: exit %d\n%s", ExitCode(err), out)
	}
	out, _, err = policyRun(t, newReasonTool().systems(), cfg, "policy", "diff", "--output", "json")
	if ExitCode(err) != ExitWouldChange || !strings.Contains(out, `"why":"enforcing`) {
		t.Errorf("diff --output json: exit %d\n%s", ExitCode(err), out)
	}
	// --state-dir too, and the team's own file with no flag agrees.
	if _, _, err = policyRun(t, newReasonTool().systems(), teams, "--state-dir", t.TempDir(), "policy", "diff"); ExitCode(err) != ExitWouldChange {
		t.Errorf("diff with --state-dir: exit %d, want %d", ExitCode(err), ExitWouldChange)
	}
	if out, _, err = policyRun(t, newReasonTool().systems(), teams, "policy", "diff"); err != nil {
		t.Errorf("diff with the team's state: %v\n%s", err, out)
	}

	SharedPolicy.Observe = true
	rt := newReasonTool()
	_, errOut, err := policyRun(t, rt.systems(), cfg, "--state-dir", t.TempDir(), "--target", "prod", "s", "r", "deploy")
	if err != nil || steps(rt) == 0 || !strings.Contains(errOut, "enforcing the shared policy would refuse its runs") {
		t.Errorf("observe, --state-dir: %v (steps %d)\n%s", err, steps(rt), errOut)
	}
	_, errOut, _ = policyRun(t, newReasonTool().systems(), cfg, "--state-dir", t.TempDir(), "--target", "prod", "check")
	if !strings.Contains(errOut, "would refuse its runs") {
		t.Errorf("observe, check:\n%s", errOut)
	}
	out, _, _ = policyRun(t, newReasonTool().systems(), cfg, "s", "config", "show")
	if !strings.Contains(out, "observed: target prod: enforcing") {
		t.Errorf("config show:\n%s", out)
	}
	// With the team's state there is nothing to say.
	_, errOut, err = policyRun(t, newReasonTool().systems(), teams, "--target", "prod", "s", "r", "deploy")
	if err != nil || strings.Contains(errOut, "would refuse") {
		t.Errorf("observe with the team's state: %v\n%s", err, errOut)
	}
}

// A fleet takes the policy's refusals before the store too.
func TestSharedPolicyFleetStopsBeforeTheStore(t *testing.T) {
	useSharedPolicy(t, `<html>`)
	cfg := policyConfig(t, looseTargets, `{"nosuchstore": {"bucket": "x"}}`)
	_, _, err := policyRun(t, newReasonTool().systems(), cfg, "--targets", "prod,dev", "s", "r", "deploy")
	if ExitCode(err) != ExitPolicy {
		t.Errorf("fleet, unreadable policy, broken state: exit %d (%v), want %d", ExitCode(err), err, ExitPolicy)
	}
	// A dry run is not held to it.
	_, _, err = policyRun(t, newReasonTool().systems(), cfg, "--targets", "prod,dev", "s", "r", "deploy", "--dry-run")
	if ExitCode(err) == ExitPolicy {
		t.Errorf("fleet dry run was refused by the policy: %v", err)
	}
}
