package cli

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSemver(t *testing.T) {
	for _, s := range []string{"v1.2.3", "v0.0.1", "v1.2.3-rc.1", "v1.2.4-0.20261216123456-abcdef123456", "v1.2.3+dirty", "v1.2.4-0.20261216123456-abcdef123456+dirty"} {
		if _, ok := parseSemver(s); !ok {
			t.Errorf("parseSemver(%q) is not a version", s)
		}
	}
	for _, s := range []string{"", "1.2.3", "v1.2", "v1.2.3.4", "v1.x.3", "v01.2.3", "v1.2.3-", "(development build)", "v-1.2.3"} {
		if _, ok := parseSemver(s); ok {
			t.Errorf("parseSemver(%q) is a version", s)
		}
	}
	// Each version is older than the one after it.
	order := []string{"v1.2.3-0.20261201-aaa", "v1.2.3-rc.1", "v1.2.3-rc.2", "v1.2.3-rc.10", "v1.2.3-rcx", "v1.2.3", "v1.2.4-0.20261216-bbb", "v1.2.4", "v1.10.0", "v2.0.0"}
	for i, a := range order {
		for j, b := range order {
			va, _ := parseSemver(a)
			vb, _ := parseSemver(b)
			if got := va.less(vb); got != (i < j) {
				t.Errorf("%s older than %s = %v, want %v", a, b, got, i < j)
			}
		}
	}
}

const buildTargets = `{
  "targets": {
    "prod": {"min_build": "v1.4.0", "settings": {"host": "db.prod"}},
    "dev": {"settings": {"host": "db.dev"}}
  }
}`

// asBuild makes the tool say it is the build with this --version.
func asBuild(t *testing.T, version string) {
	t.Helper()
	old := Version
	Version = version
	t.Cleanup(func() { Version = old })
}

// A target with min_build refuses a run that changes something by a build that
// is older, has no version or was made with local changes, with exit code 13 and
// the words to fix it, before any step runs; a build that is new enough, a dry
// run and a target without min_build are not held to it.
func TestMinBuild(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, buildTargets)
	for _, tc := range []struct {
		build, target string
		args          []string
		want          string // "" runs, else a word the refusal has
	}{
		{"v1.4.0", "prod", nil, ""},
		{"v1.5.2", "prod", nil, ""},
		{"v1.4.1-0.20261216123456-abcdef123456", "prod", nil, ""}, // a go install of a commit after v1.4.0
		{"v1.3.9", "prod", nil, "older"},
		{"v1.4.0-rc.1", "prod", nil, "older"},
		{"v1.3.9-0.20261216123456-abcdef123456", "prod", nil, "older"},
		{"v1.3.9", "prod", []string{"--resume"}, "older"},
		{"v1.4.1-0.20261216123456-abcdef123456+dirty", "prod", nil, "local changes"},
		{"v1.9.0+dirty", "prod", nil, "local changes"},
		{"", "prod", nil, "no version"},
		{"2026.12", "prod", nil, "isn't a version"},
		{"v1.3.9", "prod", []string{"--dry-run"}, ""},
		{"", "prod", []string{"--dry-run"}, ""},
		{"v1.3.9", "dev", nil, ""},
		{"", "dev", nil, ""},
	} {
		asBuild(t, tc.build)
		rt := newReasonTool()
		args := append([]string{"--config", cfg, "--target", tc.target, "s", "r", "deploy", "--output", "json"}, tc.args...)
		out, _, err := execute(t.Context(), t.TempDir(), rt.systems(), strings.NewReader(""), args...)
		name := tc.build + " on " + tc.target + " " + strings.Join(tc.args, " ")
		if tc.want == "" {
			if err != nil && !errors.Is(err, errWouldChange) {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if ExitCode(err) != ExitOldBuild {
			t.Errorf("%s: exit %d (%v), want %d", name, ExitCode(err), err, ExitOldBuild)
			continue
		}
		for _, want := range []string{tc.want, "v1.4.0", "target prod", "min_build"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s: the refusal lacks %q: %v", name, want, err)
			}
		}
		if rt.first.checks+rt.first.applies+rt.second.checks+rt.second.applies != 0 {
			t.Errorf("%s: a step ran", name)
		}
		if !strings.Contains(out, `"result":"old-build"`) || !strings.Contains(out, `"exit_code":13`) {
			t.Errorf("%s: the end event doesn't say old-build:\n%s", name, out)
		}
	}
}

// min_build is a version, and is the targets file's: an inventory can't set it.
func TestMinBuildIsChecked(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, v := range []string{"1.4.0", "v1.4", "latest", "v1.4.0+dirty"} {
		cfg := writeConfig(t, `{"targets": {"prod": {"min_build": "`+v+`"}}}`)
		_, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy")
		if err == nil || !strings.Contains(err.Error(), "min_build") {
			t.Errorf("min_build %q: %v", v, err)
		}
	}
	if !slices.Contains(fileOnly, "min_build") {
		t.Error("an inventory can set min_build")
	}
}

// A resume says when it is by another build than the one that started the run,
// in the output and on the start line of the audit log; a resume by the same
// build says nothing. A run keeps the build that started it.
func TestResumeAcrossBuilds(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, buildTargets)
	dir, rt := t.TempDir(), newReasonTool()
	args := func(extra ...string) []string {
		return append([]string{"--config", cfg, "--target", "dev", "s", "r", "deploy"}, extra...)
	}
	asBuild(t, "v1.0.0")
	rt.second.applyErr = errors.New("boom")
	if _, _, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), args()...); ExitCode(err) != ExitFailed {
		t.Fatalf("first run: %v", err)
	}
	rt.second.applyErr = nil

	// The same build: no word.
	rt.second.applyErr = errors.New("boom again")
	if out, errOut, _ := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), args("--resume")...); strings.Contains(out+errOut, "started by build") {
		t.Errorf("a resume by the same build says it is another:\n%s%s", out, errOut)
	}
	rt.second.applyErr = nil

	asBuild(t, "v1.1.0")
	out, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), args("--resume")...)
	if err != nil {
		t.Fatalf("resume: %v\n%s", err, errOut)
	}
	for _, want := range []string{"started by build v1.0.0", "continued by build v1.1.0"} {
		if !strings.Contains(out+errOut, want) {
			t.Errorf("the resume doesn't say %q:\n%s%s", want, out, errOut)
		}
	}

	matches, _ := filepath.Glob(filepath.Join(dir, "s", "r", "deploy", "target-dev", "*", "audit.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("audit logs: %v", matches)
	}
	data, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var starts []auditLine
	for line := range strings.Lines(string(data)) {
		var l auditLine
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatal(err)
		}
		if l.Run == "start" {
			starts = append(starts, l)
		}
	}
	if len(starts) != 3 {
		t.Fatalf("%d start lines, want 3: %s", len(starts), data)
	}
	for i, want := range [][2]string{{"v1.0.0", ""}, {"v1.0.0", ""}, {"v1.1.0", "v1.0.0"}} {
		if starts[i].Build != want[0] || starts[i].StartedBy != want[1] {
			t.Errorf("start line %d: build %q, started by %q; want %q, %q", i, starts[i].Build, starts[i].StartedBy, want[0], want[1])
		}
	}
}

// rules explain says what a build is held to, and whether this one meets it.
func TestMinBuildExplain(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, buildTargets)
	explain := func(build string) (string, error) {
		asBuild(t, build)
		out, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "rules", "explain", "--targets", "prod", "s", "r", "deploy")
		return out, err
	}
	out, err := explain("v1.4.0")
	if err != nil || !strings.Contains(out, "min_build") || !strings.Contains(out, "new enough") {
		t.Errorf("a new enough build: %v\n%s", err, out)
	}
	out, err = explain("v1.3.0")
	if !strings.Contains(out, "may not run it now") || !strings.Contains(out, "older") {
		t.Errorf("an old build: exit %d, %v\n%s", ExitCode(err), err, out)
	}
}

// A fleet run is held to it for each target: an old build is refused on the
// target that needs more, and runs the one that doesn't. A revert and a resume
// are held to it too.
func TestMinBuildFleetAndRevert(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, buildTargets)
	dir, rt := t.TempDir(), newReasonTool()

	asBuild(t, "v1.3.0")
	out, errOut, err := execute(t.Context(), dir, rt.systems(), strings.NewReader(""), "--config", cfg, "--targets", "prod,dev", "s", "r", "deploy")
	if err == nil || !strings.Contains(out+errOut, "prod") || !strings.Contains(out+errOut, "older") {
		t.Errorf("fleet: exit %d, %v\n%s%s", ExitCode(err), err, out, errOut)
	}
	if rt.first.applies != 1 {
		t.Errorf("the steps ran %d times, want once: for dev only", rt.first.applies)
	}

	// A run a good build made, undone by an old one.
	asBuild(t, "v1.4.0")
	out, _, err = execute(t.Context(), dir, newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--output", "json")
	if err != nil {
		t.Fatalf("run: %v\n%s", err, out)
	}
	_, id, ok := strings.Cut(out, `"run_id":"`)
	if !ok {
		t.Fatalf("no run id:\n%s", out)
	}
	id, _, _ = strings.Cut(id, `"`)
	asBuild(t, "v1.3.0")
	_, _, err = execute(t.Context(), dir, newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "--target", "prod", "s", "r", "deploy", "--revert", id)
	if ExitCode(err) != ExitOldBuild {
		t.Errorf("revert by an old build: exit %d, %v", ExitCode(err), err)
	}
}

const dueBuildConfig = `{"targets": {
  "prod": {"min_build": "v1.4.0"},
  "gated": {"min_build": "v1.4.0", "require_plan": true}
}}`

// A plan is made and approved by anyone, but the apply of it is held to the
// target's min_build: an old build is refused with 13 before a step runs, the
// plan stays unapplied, and a new enough build applies it.
func TestMinBuildApplyOfAPlan(t *testing.T) {
	c := newDueCtx(t)
	c.cfg = writeConfig(t, dueBuildConfig)
	plan := t.TempDir() + "/soak.plan"
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	asBuild(t, "v1.3.0")
	// Making the plan is a dry run, which an old build may do.
	if _, _, err := c.run("--target", "gated", "s", "r", "soak", "--plan", plan); err != nil {
		t.Fatalf("plan by the old build: %v", err)
	}
	as(t, "bob")
	if _, _, err := execute(t.Context(), c.state, c.tool.systems(), strings.NewReader(""), "--config", c.cfg, "plan", "approve", plan); err != nil {
		t.Fatal(err)
	}
	checks := c.tool.before.checks // the plan's dry run checked it
	_, _, err := c.run("apply", plan)
	if ExitCode(err) != ExitOldBuild || !strings.Contains(err.Error(), "older") || !strings.Contains(err.Error(), "v1.4.0") {
		t.Fatalf("apply by the old build: exit %d, %v", ExitCode(err), err)
	}
	if c.tool.before.applies != 0 || c.tool.before.checks != checks {
		t.Error("a step ran")
	}
	asBuild(t, "v1.4.0")
	if _, _, err := c.run("apply", plan); ExitCode(err) != ExitParked {
		t.Fatalf("apply by a new enough build: %v", err)
	}
}

// resume-due by an old build refuses the run, with 13 in its result, and leaves
// it parked, so a build that is new enough resumes it later.
func TestMinBuildResumeDue(t *testing.T) {
	c := newDueCtx(t)
	c.cfg = writeConfig(t, dueBuildConfig)
	setClock(t, utcTime("2026-03-02 09:00"), "UTC")
	asBuild(t, "v1.4.0")
	c.park("prod", "soak")
	setClock(t, utcTime("2026-03-03 09:30"), "UTC")

	asBuild(t, "v1.3.0")
	out, code := c.resumeDue("--output", "json")
	if code == 0 || !strings.Contains(out, "refused") || !strings.Contains(out, `"exit_code":13`) || !strings.Contains(out, "older") || c.tool.after.applies != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if list, _, _ := c.run("runs", "due"); !strings.Contains(list, "prod") {
		t.Errorf("the run is no longer parked:\n%s", list)
	}

	asBuild(t, "v1.4.0")
	if out, code := c.resumeDue(); code != 0 || !strings.Contains(out, "1 resumed") || c.tool.after.applies != 1 {
		t.Fatalf("a new enough build: exit %d\n%s", code, out)
	}
}
