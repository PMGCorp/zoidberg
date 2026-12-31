package fromscript

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/processtest"
)

// The guide's example, run for real in bash, with lbctl, systemctl and curl
// that only read and write files: web1 is in or out of rotation (lb), its file
// holds the pool size (pool.conf), and the service has the one it was last
// started with (running).
func TestPoolChange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the commands are shell scripts")
	}
	dir, bin := t.TempDir(), t.TempDir()
	for name, script := range map[string]string{
		"lbctl":     `case $1 in state) cat lb ;; remove) echo out > lb ;; add) echo in > lb ;; esac; echo "lbctl $*" >> calls`,
		"systemctl": `cp pool.conf running; echo "systemctl $*" >> calls`,
		"curl":      `case $2 in */config) cat running ;; */healthz) test -f healthy ;; esac`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(dir)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// changed is what the last run did to the load balancer and the service.
	changed := func() string {
		t.Helper()
		b, err := os.ReadFile("calls")
		if err != nil {
			return ""
		}
		if err := os.Remove("calls"); err != nil {
			t.Fatal(err)
		}
		var acted []string
		for line := range strings.Lines(string(b)) {
			if !strings.HasPrefix(line, "lbctl state") {
				acted = append(acted, strings.TrimSpace(line))
			}
		}
		return strings.Join(acted, ", ")
	}
	holds := func(name, want string) {
		t.Helper()
		if b, err := os.ReadFile(name); err != nil || string(b) != want+"\n" {
			t.Errorf("%s is %q (%v), want %q", name, b, err, want)
		}
	}
	write("lb", "in\n")
	write("pool.conf", "pool_size = 20\n")
	write("running", "pool_size = 20\n")
	write("healthy", "")
	tool := processtest.New(t, appPoolChange())

	first := tool.Run(nil)
	first.AssertSteps("take-web1-out applied", "set-pool-size applied", "restart-shop-api applied", "check-health skipped", "put-web1-back applied")
	if got, want := changed(), "lbctl remove web1, systemctl restart shop-api, lbctl add web1"; got != want {
		t.Errorf("the first run did %q, want %q", got, want)
	}

	// A healthy server is left alone the second time.
	tool.Run(nil).AssertSteps("take-web1-out skipped", "set-pool-size skipped", "restart-shop-api skipped", "check-health skipped", "put-web1-back skipped")
	if got := changed(); got != "" {
		t.Errorf("the second run did %q, want nothing", got)
	}

	// The restart's undo runs first of the two, sets the file back and restarts.
	back := tool.Revert(nil, first.RunID())
	back.AssertSteps("undo put-web1-back applied", "undo restart-shop-api applied", "undo set-pool-size skipped", "undo take-web1-out applied")
	if got, want := changed(), "lbctl remove web1, systemctl restart shop-api, lbctl add web1"; got != want {
		t.Errorf("the revert did %q, want %q", got, want)
	}
	holds("lb", "in")
	holds("running", "pool_size = 20")

	// Not healthy: the step that only looks fails, and web1 stays out.
	if err := os.Remove("healthy"); err != nil {
		t.Fatal(err)
	}
	tool.Run(nil).AssertFailed("check-health", "")
	holds("lb", "out")
}

// The health step's check is its command, and the action says why.
func TestPoolChangeLint(t *testing.T) {
	root := cli.New("ops", cli.System{Name: "shop", Resources: []cli.Resource{{Name: "server", Actions: []cli.Action{appPoolChange()}}}})
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"lint"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Errorf("lint: %v\n%s", err, out.String())
	}
}
