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

const principalsPolicy = `{"identity": "sts",
 "principals": {"ops": ["AROAEXAMPLE:*"], "other": ["AROAOTHER:*"]},
 "targets": {"prod": {"rules": {"run": [{"groups": ["ops"]}]}}, "staging": {"rules": {"run": [{"groups": ["other"]}]}}}}`

// With principals, the policy's rules are about who AWS says runs the tool: the
// login name and the machine's groups (alice is a dba here) mean nothing.
func TestPrincipalsDecideWhoMayRun(t *testing.T) {
	useSharedPolicy(t, principalsPolicy)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}, "staging": {"settings": {"host": "s"}}}`, teamState)

	rt := newReasonTool()
	if _, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy"); err != nil || steps(rt) == 0 {
		t.Errorf("a principal of group ops was refused: %v (steps %d)", err, steps(rt))
	}
	rt = newReasonTool()
	_, _, err := policyRun(t, rt.systems(), cfg, "--target", "staging", "s", "r", "deploy")
	if ExitCode(err) != ExitNotAllowed || steps(rt) != 0 || !strings.Contains(err.Error(), "arn:aws:sts::123456789012:assumed-role/ops/alice") {
		t.Errorf("a principal of another role ran: exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
	}
	// Another role, same login name and machine groups.
	fakeMu.Lock()
	fakeID.UserID, fakeID.ARN = "AROAOTHER:alice", "arn:aws:sts::123456789012:assumed-role/other/alice"
	fakeMu.Unlock()
	rt = newReasonTool()
	if _, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy"); ExitCode(err) != ExitNotAllowed || steps(rt) != 0 {
		t.Errorf("another role ran on prod: exit %d (%v)", ExitCode(err), err)
	}
}

// A principals group named like a machine group that the caller is in doesn't
// count for the machine group: alice is a dba here, and the policy's dba group
// is another role.
func TestPrincipalsGroupNamedLikeAMachineGroup(t *testing.T) {
	useSharedPolicy(t, `{"identity": "sts", "principals": {"dba": ["AROAOTHER:*"]},
 "targets": {"prod": {"rules": {"run": [{"groups": ["dba"]}]}}}}`)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	rt := newReasonTool()
	_, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitNotAllowed || steps(rt) != 0 {
		t.Errorf("a machine group of the same name let it run: exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
	}
}

// A user entry is a pattern on the identifier, and the policy's `users` under
// principals can't be a login name.
func TestPrincipalsUsersAndOverride(t *testing.T) {
	useSharedPolicy(t, `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:*"]},
 "targets": {"prod": {"windows": [{"days": "mon-sun", "from": "03:00", "to": "03:01", "zone": "UTC"}],
   "rules": {"run": [{"users": ["AROAEXAMPLE:*"]}], "override_window": {"users": ["AROAOTHER:*"]}}}}}`)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	asBuild(t, "v1.0.0")
	rt := newReasonTool()
	_, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy", "--outside-window", "--reason", "x")
	if ExitCode(err) != ExitNotAllowed || steps(rt) != 0 || !strings.Contains(err.Error(), "override_window") {
		t.Errorf("outside the window by a principal override_window doesn't allow: exit %d (%v)", ExitCode(err), err)
	}
}

// Policies that principals can't make sense of are not policies.
func TestPrincipalsPolicyMembers(t *testing.T) {
	for name, text := range map[string]string{
		"without identity":                    `{"principals": {"ops": ["AROAEXAMPLE:*"]}, "targets": {"prod": {}}}`,
		"pinned_roles alone":                  `{"identity": "sts", "pinned_roles": ["AROAEXAMPLE"], "targets": {"prod": {}}}`,
		"a session of an unpinned role":       `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:alice"]}, "targets": {"prod": {}}}`,
		"a login name":                        `{"identity": "sts", "principals": {"ops": ["alice"]}, "targets": {"prod": {}}}`,
		"a group not in principals":           `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:*"]}, "targets": {"prod": {"rules": {"run": [{"groups": ["dba"]}]}}}}`,
		"a user that is a login name":         `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:*"]}, "targets": {"prod": {"rules": {"run": [{"users": ["alice"]}]}}}}`,
		"an approve group not in principals":  `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:*"]}, "targets": {"prod": {"rules": {"approve": {"groups": ["dba"]}}}}}`,
		"nobody may approve":                  `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:*"]}, "targets": {"prod": {"rules": {"approve": {}}}}}`,
		"a confirm group not in principals":   `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:*"]}, "targets": {"prod": {"rules": {"confirm": [{"groups": ["dba"]}]}}}}`,
		"a confirm user that is a login name": `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:*"]}, "targets": {"prod": {"rules": {"confirm": [{"users": ["alice"]}]}}}}`,
		"empty principals":                    `{"identity": "sts", "principals": {}, "targets": {"prod": {}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			useSharedPolicy(t, text)
			cfg := policyConfig(t, looseTargets, teamState)
			rt := newReasonTool()
			_, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy")
			if ExitCode(err) != ExitPolicy || steps(rt) != 0 {
				t.Errorf("exit %d (%v), steps %d", ExitCode(err), err, steps(rt))
			}
		})
	}
	// A session of a pinned role is a policy.
	useSharedPolicy(t, `{"identity": "sts", "principals": {"leads": ["AROAPIN:carol@acme.example"]}, "pinned_roles": ["AROAPIN"], "targets": {"prod": {}}}`)
	if _, _, err := policyRun(t, newReasonTool().systems(), policyConfig(t, looseTargets, teamState), "--target", "prod", "s", "r", "deploy"); err != nil {
		t.Errorf("pinned: %v", err)
	}
}

// Without principals the rules are as before: login names and the machine's groups.
func TestWithoutPrincipalsRulesAreLoginNames(t *testing.T) {
	useSharedPolicy(t, `{"identity": "sts", "targets": {"prod": {"rules": {"run": [{"groups": ["dba"]}]}}}}`)
	rt := newReasonTool()
	if _, _, err := policyRun(t, rt.systems(), policyConfig(t, looseTargets, teamState), "--target", "prod", "s", "r", "deploy"); err != nil || steps(rt) == 0 {
		t.Errorf("alice, a dba here, was refused: %v", err)
	}
}

// Under observe the identity rules are said, not applied: the targets file's
// rules (about login names) decide, and the run and policy diff say where they
// would differ.
func TestPrincipalsObserve(t *testing.T) {
	useSharedPolicy(t, principalsPolicy)
	SharedPolicy.Observe = true
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}, "staging": {"settings": {"host": "s"}, "rules": {"run": [{"users": ["alice"]}]}}}`, teamState)
	// staging: the file lets alice run; the policy, by role, would not.
	rt := newReasonTool()
	_, errOut, err := policyRun(t, rt.systems(), cfg, "--target", "staging", "s", "r", "deploy")
	if err != nil || steps(rt) == 0 || !strings.Contains(errOut, "enforcing the shared policy would refuse this run") {
		t.Errorf("staging: %v (steps %d)\n%s", err, steps(rt), errOut)
	}
	// prod: the file has no rule; the policy allows the role; nothing to say.
	rt = newReasonTool()
	_, errOut, err = policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy")
	if err != nil || strings.Contains(errOut, "would refuse") || strings.Contains(errOut, "would allow") {
		t.Errorf("prod: %v\n%s", err, errOut)
	}
	out, _, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "diff")
	if ExitCode(err) != ExitWouldChange || !strings.Contains(out, "who AWS says is asking") {
		t.Errorf("policy diff: exit %d\n%s", ExitCode(err), out)
	}
}

// A run outside the window under observe says where the policy's override_window,
// asked as the identity AWS gave, would decide differently from the file's.
func TestPrincipalsObserveOverrideWindow(t *testing.T) {
	closed := `{"days": "mon-sun", "from": "03:00", "to": "03:01", "zone": "UTC"}`
	open := `{"days": "mon-sun", "from": "00:00", "to": "23:59", "zone": "UTC"}`
	policy := func(window string) string {
		return `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:*"], "other": ["AROAOTHER:*"]},
 "targets": {"prod": {"windows": [` + window + `], "rules": {"override_window": {"groups": ["other"]}}}}}`
	}
	file := func(window string) string {
		return `{"prod": {"settings": {"host": "p"}, "windows": [` + window + `], "rules": {"override_window": {"users": ["alice"]}}}}`
	}
	// The note is about the policy's window: enforcing it is what would refuse.
	for _, c := range []struct {
		name, policyWindow, fileWindow string
		note                           bool
	}{
		{"both closed", closed, closed, true},
		{"the policy's window is closed, the file's open", closed, open, true},
		{"the policy's window is open, the file's closed", open, closed, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			useSharedPolicy(t, policy(c.policyWindow))
			SharedPolicy.Observe = true
			cfg := policyConfig(t, file(c.fileWindow), teamState)
			asBuild(t, "v1.0.0")
			rt := newReasonTool()
			_, errOut, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy", "--outside-window", "--reason", "x")
			if got := strings.Contains(errOut, "would refuse this run outside the window"); err != nil || steps(rt) == 0 || got != c.note {
				t.Errorf("%v (steps %d, note %v, want %v)\n%s", err, steps(rt), got, c.note, errOut)
			}
		})
	}
}

// rules explain can't be asked about someone else where the rules are about who
// AWS says is asking, and says who it is for you.
func TestPrincipalsExplain(t *testing.T) {
	useSharedPolicy(t, principalsPolicy)
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}, "staging": {"settings": {"host": "s"}}}`, teamState)
	_, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "rules", "explain", "--user", "bob", "s", "r", "deploy")
	if ExitCode(err) != ExitUsage {
		t.Errorf("--user: exit %d (%v)", ExitCode(err), err)
	}
	out, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "staging", "rules", "explain", "s", "r", "deploy")
	if ExitCode(err) != 0 && ExitCode(err) != ExitNotAllowed || !strings.Contains(out, "staging") {
		t.Errorf("explain: exit %d\n%s", ExitCode(err), out)
	}
	// Where the rule allows, the line names who AWS says, and the groups of
	// the policy it is in, not the login name; the header says who counts.
	out, _, err = policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "rules", "explain", "s", "r", "deploy")
	if err != nil || !strings.Contains(out, "lets arn:aws:sts::123456789012:assumed-role/ops/alice (in principals group ops) run") || !strings.Contains(out, "is who counts, not the login name") {
		t.Errorf("explain prod: %v\n%s", err, out)
	}
}

// When AWS can't say, the principal's rules refuse: nobody is in no group.
func TestPrincipalsWhenAWSCantSay(t *testing.T) {
	useSharedPolicy(t, principalsPolicy)
	fakeMu.Lock()
	fakeIDErr = errors.New("no route")
	fakeMu.Unlock()
	cfg := policyConfig(t, `{"prod": {"settings": {"host": "p"}}}`, teamState)
	rt := newReasonTool()
	_, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitPolicy || steps(rt) != 0 {
		t.Errorf("exit %d (%v)", ExitCode(err), err)
	}
	// explain still answers, and says it can't be told.
	out, _, _ := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "rules", "explain", "s", "r", "deploy")
	if !strings.Contains(out, "is decided by who AWS says you are") {
		t.Errorf("explain:\n%s", out)
	}
	// The same for who may run outside the window.
	useSharedPolicy(t, `{"identity": "sts", "principals": {"ops": ["AROAEXAMPLE:*"]},
 "targets": {"prod": {"windows": [{"days": "mon-sun", "from": "03:00", "to": "03:01", "zone": "UTC"}],
   "rules": {"override_window": {"groups": ["ops"]}}}}}`)
	fakeMu.Lock()
	fakeIDErr = errors.New("no route")
	fakeMu.Unlock()
	out, _, _ = policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "rules", "explain", "s", "r", "deploy")
	if !strings.Contains(out, "rules.override_window of target prod is decided by who AWS says you are") {
		t.Errorf("explain, override_window:\n%s", out)
	}
}
