package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
)

const idPolicy = `{"identity": "sts", "targets": {"prod": {}}}`

func startLines(audit string) []string {
	var out []string
	for line := range strings.Lines(audit) {
		if strings.Contains(line, `"run":"start"`) {
			out = append(out, line)
		}
	}
	return out
}

// A policy that asks for identity puts who AWS says it is on the start line,
// beside the login name; one that doesn't, doesn't.
func TestIdentityOnTheStartLine(t *testing.T) {
	dir := useSharedPolicy(t, idPolicy)
	cfg := policyConfig(t, looseTargets, teamState)
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy"); err != nil {
		t.Fatal(err)
	}
	starts := startLines(readAudits(t, dir))
	if len(starts) != 1 {
		t.Fatalf("start lines %v", starts)
	}
	for _, want := range []string{
		`"user":"` + engine.Operator() + `"`,
		`"identity":"arn:aws:sts::123456789012:assumed-role/ops/alice"`,
		`"userid":"AROAEXAMPLE:alice"`,
		`"account":"123456789012"`,
	} {
		if !strings.Contains(starts[0], want) {
			t.Errorf("start line lacks %s:\n%s", want, starts[0])
		}
	}

	dir = useSharedPolicy(t, `{"targets": {"prod": {}}}`)
	cfg = policyConfig(t, looseTargets, teamState)
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy"); err != nil {
		t.Fatal(err)
	}
	a := readAudits(t, dir)
	if strings.Contains(a, `"identity"`) || strings.Contains(a, `"userid"`) || strings.Contains(a, `"account"`) {
		t.Errorf("a policy that doesn't ask for identity recorded one:\n%s", a)
	}
	if fakeIDCalls != 0 {
		t.Errorf("STS was asked %d times without the policy asking", fakeIDCalls)
	}
}

// The policy members that name how to ask are checked: anything that can't mean
// what it says makes the policy not a policy.
func TestIdentityPolicyMembers(t *testing.T) {
	for name, text := range map[string]string{
		"another way":    `{"identity": "oidc", "targets": {"prod": {}}}`,
		"endpoint alone": `{"sts_endpoint": "https://sts.example.com", "targets": {"prod": {}}}`,
		"plain http":     `{"identity": "sts", "sts_endpoint": "http://sts.example.com", "targets": {"prod": {}}}`,
		"no scheme":      `{"identity": "sts", "sts_endpoint": "sts.example.com", "targets": {"prod": {}}}`,
		"userinfo":       `{"identity": "sts", "sts_endpoint": "https://a:b@sts.example.com", "targets": {"prod": {}}}`,
		"a query":        `{"identity": "sts", "sts_endpoint": "https://sts.example.com/?x=1", "targets": {"prod": {}}}`,
		"a fragment":     `{"identity": "sts", "sts_endpoint": "https://sts.example.com/#x", "targets": {"prod": {}}}`,
		"no host":        `{"identity": "sts", "sts_endpoint": "https://", "targets": {"prod": {}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			useSharedPolicy(t, text)
			cfg := policyConfig(t, looseTargets, teamState)
			rt := newReasonTool()
			_, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy")
			if ExitCode(err) != ExitPolicy || steps(rt) != 0 {
				t.Errorf("exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
			}
			if fakeIDCalls != 0 {
				t.Errorf("STS was asked under a refused policy")
			}
		})
	}
}

// An https endpoint the policy names is the one the finder is given.
func TestIdentityPolicyEndpoint(t *testing.T) {
	useSharedPolicy(t, `{"identity": "sts", "sts_endpoint": "https://vpce-0abc.sts.eu-west-1.vpce.amazonaws.com", "targets": {"prod": {}}}`)
	cfg := policyConfig(t, looseTargets, teamState)
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy"); err != nil {
		t.Fatal(err)
	}
	if fakeIDEndpoint != "https://vpce-0abc.sts.eu-west-1.vpce.amazonaws.com" {
		t.Errorf("endpoint %q", fakeIDEndpoint)
	}
}

// When AWS can't say, a run that changes something of a governed target is
// refused with 14; a target the policy doesn't govern runs, with a note; what
// only reads goes on, with a note.
func TestIdentityUnavailable(t *testing.T) {
	useSharedPolicy(t, idPolicy)
	fakeMu.Lock()
	fakeIDErr = errors.New("dial tcp: no route to host")
	fakeMu.Unlock()
	cfg := policyConfig(t, looseTargets, teamState)

	rt := newReasonTool()
	_, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitPolicy || steps(rt) != 0 || !strings.Contains(err.Error(), "could not say who") {
		t.Errorf("prod: exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
	}

	rt = newReasonTool()
	_, errOut, err := policyRun(t, rt.systems(), cfg, "--target", "dev", "s", "r", "deploy")
	if err != nil || steps(rt) == 0 || !strings.Contains(errOut, "could not say who") {
		t.Errorf("dev: %v, steps %d\n%s", err, steps(rt), errOut)
	}

	rt = newReasonTool()
	_, errOut, err = policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy", "--dry-run")
	if err != nil || !strings.Contains(errOut, "could not say who") {
		t.Errorf("dry run: %v\n%s", err, errOut)
	}

	_, errOut, _ = policyRun(t, newReasonTool().systems(), cfg, "--target", "dev", "check")
	if !strings.Contains(errOut, "could not say who") {
		t.Errorf("check:\n%s", errOut)
	}

	rt = newReasonTool()
	_, _, err = policyRun(t, rt.systems(), cfg, "--targets", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitPolicy || steps(rt) != 0 {
		t.Errorf("fleet: exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
	}
}

// Under observe the identity is looked up and recorded, and nothing is refused.
func TestIdentityObserve(t *testing.T) {
	asBuild(t, "v1.0.0")
	dir := useSharedPolicy(t, idPolicy)
	SharedPolicy.Observe = true
	cfg := policyConfig(t, looseTargets, teamState)
	rt := newReasonTool()
	if _, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy"); err != nil || steps(rt) == 0 {
		t.Fatalf("observe: %v, steps %d", err, steps(rt))
	}
	if a := readAudits(t, dir); !strings.Contains(a, `"userid":"AROAEXAMPLE:alice"`) {
		t.Errorf("observe did not record the identity:\n%s", a)
	}

	useSharedPolicy(t, idPolicy)
	SharedPolicy.Observe = true
	fakeMu.Lock()
	fakeIDErr = errors.New("no route")
	fakeMu.Unlock()
	rt = newReasonTool()
	if _, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy"); err != nil || steps(rt) == 0 {
		t.Errorf("observe refused a run when STS was down: %v, steps %d", err, steps(rt))
	}
}

// policy identity says who AWS says the credentials are, whether or not the
// policy asks for it yet.
func TestPolicyIdentityCommand(t *testing.T) {
	useSharedPolicy(t, `{"targets": {"prod": {}}}`)
	cfg := policyConfig(t, looseTargets, teamState)
	out, _, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "identity")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"identity  arn:aws:sts::123456789012:assumed-role/ops/alice",
		"userid    AROAEXAMPLE:alice",
		"account   123456789012",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q:\n%s", want, out)
		}
	}

	useSharedPolicy(t, `{"identity": "sts", "sts_endpoint": "https://sts.example.com", "targets": {"prod": {}}}`)
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "identity"); err != nil || fakeIDEndpoint != "https://sts.example.com" {
		t.Errorf("endpoint %q, %v", fakeIDEndpoint, err)
	}

	useSharedPolicy(t, `{"targets": {"prod": {}}}`)
	fakeMu.Lock()
	fakeIDErr = errors.New("no route")
	fakeMu.Unlock()
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "identity"); ExitCode(err) != ExitFailed {
		t.Errorf("when AWS can't say: exit %d (%v)", ExitCode(err), err)
	}

	old := SharedPolicy
	SharedPolicy = nil
	defer func() { SharedPolicy = old }()
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "identity"); ExitCode(err) != ExitUsage {
		t.Errorf("no shared policy: exit %d (%v)", ExitCode(err), err)
	}
}
