package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

// A policy kept in memory and a state store that is a directory, each by a kind
// of its own, so that the tests read a policy and keep state the way a tool
// built with s3store does, without a server.
var (
	fakeMu     sync.Mutex
	fakeText   string
	fakeVer    string
	fakeErr    error
	fakeDir    string
	fakeSet    []byte // the settings the state store was last opened with
	fakeOnce   sync.Once
	fakeReads  int
	fakeStateK = "fakestate"

	// Who the fake STS says the credentials are, and what it was asked.
	fakeID         store.CallerIdentity
	fakeIDErr      error
	fakeIDEndpoint string
	fakeIDCalls    int
	// fakeWrap, if set, wraps the state store the tests get.
	fakeWrap func(store.Store) store.Store
)

type fakeReader struct{}

func (fakeReader) String() string { return "fake://policy" }
func (fakeReader) ReadPolicy(context.Context) ([]byte, string, error) {
	fakeMu.Lock()
	defer fakeMu.Unlock()
	fakeReads++
	if fakeErr != nil {
		return nil, "", fakeErr
	}
	return []byte(fakeText), fakeVer, nil
}

const (
	teamState  = `{"fakestate": {"bucket": "acme-ops-state", "prefix": "pgops"}}`
	teamPolicy = `{"fakestate": {"bucket": "acme-ops-state", "prefix": "pgops-policy"}}`
)

// useSharedPolicy builds the tool with a shared policy that reads text, and
// whose state is kept in the directory it returns.
func useSharedPolicy(t *testing.T, text string) (stateDir string) {
	t.Helper()
	fakeOnce.Do(func() {
		store.RegisterPolicy("fakestate", func(context.Context, []byte) (store.PolicyReader, error) { return fakeReader{}, nil })
		store.RegisterIdentity("fakestate", func(_ context.Context, _ []byte, endpoint string) (store.CallerIdentity, error) {
			fakeMu.Lock()
			defer fakeMu.Unlock()
			fakeIDCalls++
			fakeIDEndpoint = endpoint
			return fakeID, fakeIDErr
		})
		store.Register(fakeStateK, func(_ context.Context, settings []byte, _ string) (store.Store, error) {
			fakeMu.Lock()
			defer fakeMu.Unlock()
			fakeSet = settings
			if fakeWrap != nil {
				return fakeWrap(store.Local(fakeDir)), nil
			}
			return store.Local(fakeDir), nil
		})
	})
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	people(t, teamPeople)
	dir := t.TempDir()
	fakeMu.Lock()
	fakeText, fakeVer, fakeErr, fakeDir, fakeSet, fakeReads = text, "v7", nil, dir, nil, 0
	fakeID, fakeIDErr, fakeIDEndpoint, fakeIDCalls = store.CallerIdentity{ARN: "arn:aws:sts::123456789012:assumed-role/ops/alice", UserID: "AROAEXAMPLE:alice", Account: "123456789012"}, nil, "", 0
	fakeMu.Unlock()
	engine.SetCaller(engine.Caller{})
	t.Cleanup(func() { engine.SetCaller(engine.Caller{}) })
	old := SharedPolicy
	SharedPolicy = &PolicyLocation{State: teamState, Policy: teamPolicy}
	t.Cleanup(func() { SharedPolicy = old })
	return dir
}

// policyRun runs the tool as alice with this targets file, and no --state-dir,
// so that the state is where the file says.
func policyRun(t *testing.T, systems []System, cfg string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	as(t, "alice")
	root := New("tool", systems...)
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(append([]string{"--config", cfg}, args...))
	err = root.ExecuteContext(t.Context())
	return out.String(), errOut.String(), err
}

// filePolicy is a targets file for these tests: prod has a looser guard than the
// policy gives it, and the state is the team's.
func policyConfig(t *testing.T, targets, state string) string {
	t.Helper()
	return writeConfig(t, `{"state": `+state+`, "targets": `+targets+`}`)
}

const (
	looseTargets  = `{"prod": {"min_build": "v0.0.1", "settings": {"host": "db.prod"}}, "dev": {"settings": {"host": "db.dev"}}}`
	prodMinPolicy = `{"targets": {"prod": {"min_build": "v9.0.0", "require_reason": true}}}`
)

func steps(rt *reasonTool) int {
	return rt.first.checks + rt.first.applies + rt.second.checks + rt.second.applies
}

// The policy's guard replaces the file's for a target it lists: a file that sets
// a looser min_build, or none, is ignored and named, and settings stay the file's.
func TestSharedPolicyWins(t *testing.T) {
	useSharedPolicy(t, prodMinPolicy)
	asBuild(t, "v1.0.0")
	cfg := policyConfig(t, looseTargets, teamState)
	rt := newReasonTool()
	_, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy", "--reason", "x")
	if ExitCode(err) != ExitOldBuild || !strings.Contains(err.Error(), "v9.0.0") {
		t.Fatalf("a build older than the policy's min_build ran on prod: exit %d, %v", ExitCode(err), err)
	}
	if steps(rt) != 0 {
		t.Error("a step ran")
	}
	// A target the policy doesn't list is the file's.
	rt = newReasonTool()
	if _, _, err := policyRun(t, rt.systems(), cfg, "--target", "dev", "s", "r", "deploy"); err != nil {
		t.Errorf("dev: %v", err)
	}
	// The policy's require_reason, which the file doesn't set.
	asBuild(t, "v9.1.0")
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy"); ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "reason") {
		t.Errorf("prod without --reason: %v", err)
	}
	// The file's settings are what the run uses.
	rt = newReasonTool()
	out, _, err := policyRun(t, rt.systems(), cfg, "--target", "prod", "s", "r", "deploy", "--reason", "x")
	if err != nil || !strings.Contains(out, "host=db.prod") {
		t.Errorf("prod: %v\n%s", err, out)
	}
}

// config show and rules explain say where a rule came from and what was ignored.
func TestSharedPolicyIsShown(t *testing.T) {
	useSharedPolicy(t, prodMinPolicy)
	asBuild(t, "v1.0.0")
	cfg := policyConfig(t, looseTargets, teamState)
	out, _, err := policyRun(t, newReasonTool().systems(), cfg, "s", "config", "show")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"come from the shared policy", "fake://policy", "version v7 sha256:", "the targets file's own min_build is ignored"} {
		if !strings.Contains(out, want) {
			t.Errorf("config show lacks %q:\n%s", want, out)
		}
	}
	out, _, _ = policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "rules", "explain", "s", "r", "deploy")
	if !strings.Contains(out, "shared policy") || !strings.Contains(out, "v9.0.0") {
		t.Errorf("rules explain doesn't say the policy gave min_build v9.0.0:\n%s", out)
	}
}

// Closed: a target the policy doesn't list, and a run with no target, are refused.
func TestSharedPolicyClosed(t *testing.T) {
	useSharedPolicy(t, `{"closed": true, "targets": {"prod": {}}}`)
	cfg := policyConfig(t, looseTargets, teamState)
	for _, tc := range []struct {
		args []string
		code int
		word string
	}{
		{[]string{"--target", "dev", "s", "r", "deploy"}, ExitPolicy, "not in the shared policy"},
		{[]string{"s", "r", "deploy"}, ExitPolicy, "give --target"},
		{[]string{"--target", "prod", "s", "r", "deploy"}, 0, ""},
		{[]string{"--target", "dev", "s", "r", "deploy", "--dry-run"}, 0, ""},
	} {
		rt := newReasonTool()
		_, _, err := policyRun(t, rt.systems(), cfg, tc.args...)
		if ExitCode(err) != tc.code || (tc.word != "" && !strings.Contains(err.Error(), tc.word)) {
			t.Errorf("%v: exit %d (%v), want %d %q", tc.args, ExitCode(err), err, tc.code, tc.word)
		}
		if tc.code == ExitPolicy && steps(rt) != 0 {
			t.Errorf("%v: a step ran", tc.args)
		}
	}
}

// check says nothing about the policy when it was read.
func TestSharedPolicyCheckReadable(t *testing.T) {
	useSharedPolicy(t, prodMinPolicy)
	cfg := policyConfig(t, looseTargets, teamState)
	_, errOut, _ := policyRun(t, newReasonTool().systems(), cfg, "--target", "dev", "check")
	if strings.Contains(errOut, "shared policy") {
		t.Errorf("check mentions the policy though it was read:\n%s", errOut)
	}
}

// When the policy can't be read a run that changes something is refused, with
// 14; what only reads still works and says so.
func TestSharedPolicyUnreadable(t *testing.T) {
	for name, set := range map[string]func(){
		"no network":      func() { fakeErr = errors.New("dial tcp: no route to host") },
		"nothing there":   func() { fakeErr = store.ErrNotExist },
		"not a policy":    func() { fakeText = `{"clozed": true}` },
		"settings in it":  func() { fakeText = `{"targets": {"prod": {"settings": {"host": "x"}}}}` },
		"a bad value":     func() { fakeText = `{"targets": {"prod": {"min_build": "latest"}}}` },
		"a null target":   func() { fakeText = `{"targets": {"prod": null}}` },
		"a bad name":      func() { fakeText = `{"targets": {"Prod": {}}}` },
		"not json":        func() { fakeText = `<html>` },
		"secrets in it":   func() { fakeText = `{"targets": {"prod": {"secrets": {"t": "env:T"}}}}` },
		"an unknown rule": func() { fakeText = `{"targets": {"prod": {"rules": {"fly": ["alice"]}}}}` },
	} {
		t.Run(name, func(t *testing.T) {
			useSharedPolicy(t, prodMinPolicy)
			fakeMu.Lock()
			set()
			fakeMu.Unlock()
			cfg := policyConfig(t, looseTargets, teamState)
			for _, args := range [][]string{
				{"--target", "prod", "s", "r", "deploy"},
				{"--target", "dev", "s", "r", "deploy"},
				{"s", "r", "deploy"},
				{"--target", "dev", "s", "r", "deploy", "--resume"},
			} {
				rt := newReasonTool()
				_, _, err := policyRun(t, rt.systems(), cfg, args...)
				if ExitCode(err) != ExitPolicy || !strings.Contains(err.Error(), "fake://policy") {
					t.Errorf("%v: exit %d (%v), want %d naming the policy", args, ExitCode(err), err, ExitPolicy)
				}
				if steps(rt) != 0 {
					t.Errorf("%v: a step ran", args)
				}
			}
			// What only reads still works, and says so.
			_, errOut, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy", "--dry-run")
			if err != nil || !strings.Contains(errOut, "could not be read") {
				t.Errorf("dry run: %v\n%s", err, errOut)
			}
			out, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "rules", "explain", "s", "r", "deploy")
			if err != nil && ExitCode(err) != ExitNotAllowed && ExitCode(err) != ExitPolicy {
				t.Errorf("rules explain: %v", err)
			}
			if !strings.Contains(out, "could not be read") {
				t.Errorf("rules explain doesn't say the policy was not read:\n%s", out)
			}
			_, errOut, err = policyRun(t, newReasonTool().systems(), cfg, "s", "config", "show")
			if err != nil || !strings.Contains(errOut, "could not be read") {
				t.Errorf("config show: %v\n%s", err, errOut)
			}
			// check says so too, on stderr, and still checks.
			out, errOut, _ = policyRun(t, newReasonTool().systems(), cfg, "--target", "dev", "check")
			if !strings.Contains(errOut, "shared policy") || !strings.Contains(errOut, "could not be read") || !strings.Contains(out, "on target dev") {
				t.Errorf("check: no note about the policy, or it didn't check:\n%s\n%s", out, errOut)
			}
		})
	}
}

// A governed target's state must be the team's: another bucket or prefix, none,
// and --state-dir are refused; the same one is not, and a target the policy
// doesn't govern isn't held to it.
func TestSharedPolicyPinsTheState(t *testing.T) {
	useSharedPolicy(t, `{"targets": {"prod": {}}}`)
	for _, tc := range []struct {
		name, state string
		extra       []string
		target      string
		ok          bool
	}{
		{"the team's", teamState, nil, "prod", true},
		{"the team's, a slash on the prefix", `{"fakestate": {"bucket": "acme-ops-state", "prefix": "pgops/"}}`, nil, "prod", true},
		{"another bucket", `{"fakestate": {"bucket": "mine", "prefix": "pgops"}}`, nil, "prod", false},
		{"another prefix", `{"fakestate": {"bucket": "acme-ops-state", "prefix": "other"}}`, nil, "prod", false},
		{"another kind", `{"local": {}}`, nil, "prod", false},
		{"--state-dir", teamState, []string{"--state-dir", t.TempDir()}, "prod", false},
		{"not governed, another prefix", `{"fakestate": {"bucket": "acme-ops-state", "prefix": "other"}}`, nil, "dev", true},
	} {
		cfg := policyConfig(t, looseTargets, tc.state)
		if tc.state == `{"local": {}}` {
			cfg = writeConfig(t, `{"targets": `+looseTargets+`}`) // no state member at all
		}
		rt := newReasonTool()
		args := append(append([]string{}, tc.extra...), "--target", tc.target, "s", "r", "deploy")
		_, _, err := policyRun(t, rt.systems(), cfg, args...)
		switch {
		case tc.ok && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case !tc.ok && (ExitCode(err) != ExitPolicy || !strings.Contains(err.Error(), "team's store")):
			t.Errorf("%s: exit %d (%v), want %d", tc.name, ExitCode(err), err, ExitPolicy)
		case !tc.ok && steps(rt) != 0:
			t.Errorf("%s: a step ran", tc.name)
		}
	}
	// A dry run is not held to it.
	cfg := policyConfig(t, looseTargets, `{"fakestate": {"bucket": "mine", "prefix": "x"}}`)
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy", "--dry-run"); err != nil {
		t.Errorf("dry run: %v", err)
	}
}

// The file can't redirect the team's store: its endpoint is not used.
func TestSharedPolicyStateIgnoresTheFilesEndpoint(t *testing.T) {
	useSharedPolicy(t, `{"targets": {"prod": {}}}`)
	cfg := policyConfig(t, looseTargets, `{"fakestate": {"bucket": "acme-ops-state", "prefix": "pgops", "endpoint": "http://127.0.0.1:1"}}`)
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy"); err != nil {
		t.Fatal(err)
	}
	fakeMu.Lock()
	got := string(fakeSet)
	fakeMu.Unlock()
	if strings.Contains(got, "endpoint") || !strings.Contains(got, "acme-ops-state") {
		t.Errorf("the store was opened with %s", got)
	}
}

// The start line says which policy governed the run, and only for a governed target.
func TestSharedPolicyOnTheAuditLine(t *testing.T) {
	dir := useSharedPolicy(t, `{"targets": {"prod": {}}}`)
	cfg := policyConfig(t, looseTargets, teamState)
	for _, target := range []string{"prod", "dev"} {
		if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", target, "s", "r", "deploy"); err != nil {
			t.Fatal(err)
		}
	}
	var governed, other int
	for line := range strings.Lines(readAudits(t, dir)) {
		if !strings.Contains(line, `"run":"start"`) {
			continue
		}
		switch {
		case strings.Contains(line, `"target":"prod"`) && strings.Contains(line, `"policy":"v7 sha256:`):
			governed++
		case strings.Contains(line, `"target":"dev"`) && !strings.Contains(line, `"policy"`):
			other++
		}
	}
	if governed != 1 || other != 1 {
		t.Errorf("start lines with the policy: prod %d, dev without %d\n%s", governed, other, readAudits(t, dir))
	}
}

// The targets an inventory lists are governed too.
func TestSharedPolicyGovernsInventoryTargets(t *testing.T) {
	useSharedPolicy(t, `{"targets": {"web-1": {"min_build": "v9.0.0"}}}`)
	asBuild(t, "v1.0.0")
	cfg := inventoryDir(t, fileLocal, hostsCmd, threeWeb)
	data, _ := os.ReadFile(cfg)
	if err := os.WriteFile(cfg, bytes.Replace(data, []byte(`{"inventories"`), []byte(`{"state": `+teamState+`, "inventories"`), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	it := newInvTool()
	_, _, err := policyRun(t, it.systems(), cfg, "--target", "web-1", "s", "r", "ship")
	if ExitCode(err) != ExitOldBuild || it.count() != 0 {
		t.Errorf("web-1: exit %d (%v), ran %d", ExitCode(err), err, it.count())
	}
	if _, _, err := policyRun(t, it.systems(), cfg, "--target", "web-2", "s", "r", "ship"); err != nil {
		t.Errorf("web-2: %v", err)
	}
}

// A fleet counts a target the policy refuses as refused, not failed, and runs none of it.
func TestSharedPolicyInAFleet(t *testing.T) {
	useSharedPolicy(t, `{"closed": true, "targets": {"prod": {}}}`)
	cfg := policyConfig(t, looseTargets, teamState)
	rt := newReasonTool()
	_, _, err := policyRun(t, rt.systems(), cfg, "--targets", "prod,dev", "s", "r", "deploy")
	if err == nil {
		t.Fatal("dev ran in a closed policy")
	}
	if rt.first.applies != 1 {
		t.Errorf("prod ran %d times, want once", rt.first.applies)
	}
}

// The policy sets each guarding member of a target, and no other: a new member
// of a target is either one of them or a thing the file keeps, so it is decided.
func TestGuardFieldsCoverTarget(t *testing.T) {
	keeps := map[string]bool{"settings": true, "secrets": true}
	var covered []string
	for _, f := range guardFields {
		covered = append(covered, f.name)
	}
	rt := reflect.TypeFor[target]()
	for f := range rt.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" || name == "-" || keeps[name] {
			continue
		}
		if !slices.Contains(covered, name) {
			t.Errorf("target member %q is neither in guardFields nor kept by the file: decide which", name)
		}
	}
	for _, name := range covered {
		if !slices.Contains(fileOnly, name) && name != "production" {
			t.Errorf("guardFields has %q, which is neither file-only nor production", name)
		}
	}
	for _, name := range fileOnly {
		if !slices.Contains(covered, name) {
			t.Errorf("file-only member %q isn't set by the policy", name)
		}
	}
}

// A tool without a shared policy is not changed: nothing is read, no stop is added.
func TestNoSharedPolicy(t *testing.T) {
	useSharedPolicy(t, `{"closed": true}`)
	SharedPolicy = nil
	asBuild(t, "v1.0.0")
	cfg := writeConfig(t, `{"targets": `+looseTargets+`}`)
	if _, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy", "--state-dir", t.TempDir()); err != nil {
		t.Errorf("%v", err)
	}
	fakeMu.Lock()
	defer fakeMu.Unlock()
	if fakeReads != 0 {
		t.Errorf("the policy was read %d times", fakeReads)
	}
}

// One policy is shared by every build in use, so a policy that names an action
// this build doesn't have (one a newer build added) still works for it: the
// entry can't apply here, and no other target is refused for it. A policy that is
// malformed is refused, as before.
func TestSharedPolicyNamesAnActionThisBuildLacks(t *testing.T) {
	newer := `{"targets": {"prod": {"min_build": "v9.0.0",
	  "standard": ["s r deploy-v2"], "recovery_time": {"s r deploy-v2": "30m"},
	  "rules": {"run": [{"users": ["alice"], "actions": ["s r deploy", "s r deploy-v2"]}], "confirm": [{"other": true, "actions": ["s r deploy-v2"]}]}}}}`
	useSharedPolicy(t, newer)
	asBuild(t, "v1.0.0")
	cfg := policyConfig(t, looseTargets, teamState)
	rt := newReasonTool()
	if _, _, err := policyRun(t, rt.systems(), cfg, "--target", "dev", "s", "r", "deploy"); err != nil {
		t.Errorf("dev, which the policy doesn't govern: %v", err)
	}
	_, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitOldBuild {
		t.Errorf("prod: exit %d (%v), want the policy's min_build to apply (%d)", ExitCode(err), err, ExitOldBuild)
	}
	for name, bad := range map[string]string{
		"spacing":  `{"targets": {"prod": {"standard": ["s  r deploy-v2"]}}}`,
		"duration": `{"targets": {"prod": {"recovery_time": {"s r deploy-v2": "soon"}}}}`,
		"member":   `{"targets": {"prod": {"standrd": ["s r deploy"]}}}`,
		"path":     `{"targets": {"prod": {"rules": {"run": [{"users": ["alice"], "actions": [""]}]}}}}`,
	} {
		useSharedPolicy(t, bad)
		_, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "dev", "s", "r", "deploy")
		if ExitCode(err) != ExitPolicy || !strings.Contains(err.Error(), "isn't a policy") {
			t.Errorf("%s: exit %d (%v), want %d, not a policy", name, ExitCode(err), err, ExitPolicy)
		}
	}
}

// What the policy refuses is said first: with the policy unreadable, a run that
// the file's own rules also refuse gives 14, not the rules' 9.
func TestSharedPolicyRefusesBeforeTheRules(t *testing.T) {
	useSharedPolicy(t, prodMinPolicy)
	fakeMu.Lock()
	fakeErr = errors.New("no route to host")
	fakeMu.Unlock()
	cfg := policyConfig(t, `{"prod": {"rules": {"run": [{"users": ["bob"]}]}}}`, teamState) // alice may not run
	_, _, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitPolicy {
		t.Errorf("exit %d (%v), want %d", ExitCode(err), err, ExitPolicy)
	}
	// With the policy readable the same run is the rules' to refuse.
	useSharedPolicy(t, `{"targets": {"other": {}}}`)
	_, _, err = policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy")
	if ExitCode(err) != ExitNotAllowed {
		t.Errorf("exit %d (%v), want %d", ExitCode(err), err, ExitNotAllowed)
	}
}
