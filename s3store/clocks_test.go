//go:build integration

package s3store_test

// Machines whose clocks disagree: what the shared history says happened is
// what happened.

import (
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/s3store"
)

const day = 24 * time.Hour

type summary struct {
	ID         string `json:"run_id"`
	Result     string `json:"result"`
	User       string `json:"user"`
	Reason     string `json:"reason"`
	FailedStep string `json:"failed_step"`
	Error      string `json:"error"`
}

// jsonRun is the first object of out that is a run.
func jsonRun(t *testing.T, out string) summary {
	t.Helper()
	var r summary
	first, _, _ := strings.Cut(out, "\n")
	if err := json.Unmarshal([]byte(first), &r); err != nil || r.ID == "" {
		t.Fatalf("not a run: %v\n%s", err, out)
	}
	return r
}

// says checks that every way of reading the newest run tells the same: runs,
// runs show as text and JSON, and runs export, which has no failed step or
// error. An error is compared by a part.
func says(t *testing.T, m *machine, want summary) {
	t.Helper()
	list := m.mustRun("runs", "--limit", "1")
	shown := m.mustRun("runs", "show", want.ID)
	for how, got := range map[string]summary{
		"runs":      jsonRun(t, m.mustRun("runs", "--output", "json", "--limit", "1")),
		"runs show": jsonRun(t, m.mustRun("runs", "show", want.ID, "--output", "json")),
	} {
		if got.ID != want.ID || got.Result != want.Result || got.User != want.User || got.Reason != want.Reason ||
			got.FailedStep != want.FailedStep || !strings.Contains(got.Error, want.Error) || (want.Error == "") != (got.Error == "") {
			t.Errorf("%s: %+v, want %+v", how, got, want)
		}
	}
	// export lists everyone who ran any of it, and the one who started it is one.
	var exported struct {
		ID     string   `json:"run_id"`
		Result string   `json:"result"`
		Reason string   `json:"reason"`
		RunBy  []string `json:"run_by"`
	}
	out := m.mustRun("runs", "export", "--since", "all", "--output", "json")
	first, _, _ := strings.Cut(out, "\n")
	if err := json.Unmarshal([]byte(first), &exported); err != nil || exported.ID != want.ID || exported.Result != want.Result || exported.Reason != want.Reason || !slices.Contains(exported.RunBy, want.User) {
		t.Errorf("export, want %+v: %v\n%s", want, err, out)
	}
	result := want.Result
	if want.Result == "failed" {
		result += " at " + want.FailedStep
	}
	if !strings.Contains(list, result) || !strings.Contains(list, want.User) || !strings.Contains(shown, want.Error) {
		t.Errorf("runs and runs show, want %+v:\n%s\n%s", want, list, shown)
	}
}

// skewed is a shared history whose machines set their own clocks: each command
// sets skew first.
func skewed(t *testing.T, targets string) (*shared, *atomic.Int64) {
	sh := newShared(t, targets)
	skew := new(atomic.Int64)
	s3store.SetClock(t.Cleanup, skew)
	return sh, skew
}

// lastOK reports whether rot finds a successful run of the action.
func lastOK(t *testing.T, m *machine, action string) bool {
	t.Helper()
	out := m.mustRun("rot", "--action", action, "--all", "--output", "json")
	first, _, _ := strings.Cut(out, "\n")
	var row cli.RotRow
	if err := json.Unmarshal([]byte(first), &row); err != nil || row.Action != action {
		t.Fatalf("rot: %v\n%s", err, out)
	}
	return len(row.LastOK) > 0
}

func TestAResumeFromAClockThatDisagrees(t *testing.T) {
	for name, clocks := range map[string]struct{ alice, bob time.Duration }{
		"clocks agree":                  {0, 0},
		"resumer seconds behind":        {0, -3 * time.Second},
		"resumer over a day behind":     {0, -36 * time.Hour},
		"first runner seconds ahead":    {3 * time.Second, 0},
		"first runner over a day ahead": {36 * time.Hour, 0},
		"resumer over a day ahead":      {0, 36 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			sh, skew := skewed(t, `{"prod": {}}`)
			alice, bob := sh.machine("alice"), sh.machine("bob")
			// A run of another day, which the limit of one must pass over.
			skew.Store(int64(-2 * day))
			alice.mustRun("--target", "prod", "s", "r", "ship", "--reason", "CHG-0 before")
			sh.tool = newTool() // the next run finds nothing done

			skew.Store(int64(clocks.alice))
			sh.tool.b.failMsg = "disk full"
			if _, _, err := alice.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship"); exitCode(err) != cli.ExitFailed {
				t.Fatalf("alice's run: %v", err)
			}
			id := jsonRun(t, alice.mustRun("runs", "--output", "json", "--limit", "1")).ID
			says(t, bob, summary{ID: id, Result: "failed", User: "alice", Reason: "CHG-1 ship", FailedStep: "b", Error: "disk full"})

			skew.Store(int64(clocks.bob))
			sh.tool.b.failMsg = ""
			bob.mustRunWhenFree("--target", "prod", "s", "r", "ship", "--resume")
			skew.Store(0)
			says(t, alice, summary{ID: id, Result: "ok", User: "alice", Reason: "CHG-1 ship"})
			if !lastOK(t, alice, "s r ship") {
				t.Error("rot finds no successful run")
			}
		})
	}
}

// The store's answers carry no Date: the names don't need it.
func TestThreeInvocationsFromThreeMachines(t *testing.T) {
	for _, date := range []bool{true, false} {
		sh, skew := skewed(t, `{"prod": {}}`)
		if !date {
			s3store.SetHTTPClient(t.Cleanup, &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
				res, err := http.DefaultTransport.RoundTrip(r)
				if err == nil {
					res.Header.Del("Date")
				}
				return res, err
			})})
		}
		alice, bob, carol := sh.machine("alice"), sh.machine("bob"), sh.machine("carol")
		skew.Store(int64(36 * time.Hour))
		sh.tool.b.failMsg = "disk full"
		alice.run("--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship")
		id := firstRunID(t, alice)
		skew.Store(0)
		sh.tool.b.failMsg = "no route"
		if _, _, err := bob.run("--target", "prod", "s", "r", "ship", "--resume"); exitCode(err) != cli.ExitFailed {
			t.Fatalf("bob's resume: %v", err)
		}
		says(t, alice, summary{ID: id, Result: "failed", User: "alice", Reason: "CHG-1 ship", FailedStep: "b", Error: "no route"})
		skew.Store(int64(-36 * time.Hour))
		sh.tool.b.failMsg = ""
		carol.mustRunWhenFree("--target", "prod", "s", "r", "ship", "--resume")
		says(t, alice, summary{ID: id, Result: "ok", User: "alice", Reason: "CHG-1 ship"})
	}
}

func TestAParkedRunFromAClockThatDisagrees(t *testing.T) {
	for _, what := range []string{"--resume", "--abandon"} {
		t.Run(what, func(t *testing.T) {
			sh, skew := skewed(t, `{"prod": {}}`)
			alice, bob := sh.machine("alice"), sh.machine("bob")
			if _, _, err := alice.run("--target", "prod", "s", "r", "soak"); exitCode(err) != cli.ExitParked {
				t.Fatalf("alice's run: %v", err)
			}
			id := firstRunID(t, alice)
			if what == "--resume" {
				time.Sleep(1300 * time.Millisecond)
			}
			skew.Store(int64(-36 * time.Hour))
			args := []string{"--target", "prod", "s", "r", "soak", what}
			if what == "--abandon" {
				args = append(args, "--reason", "called off")
			}
			bob.mustRunWhenFree(args...)
			want := map[string]string{"--resume": "ok", "--abandon": "abandoned"}[what]
			got := jsonRun(t, alice.mustRun("runs", "--output", "json", "--limit", "1"))
			if got.ID != id || got.Result != want || got.User != "alice" {
				t.Errorf("runs: %+v, want %s", got, want)
			}
			if shown := jsonRun(t, alice.mustRun("runs", "show", id, "--output", "json")); shown.Result != want {
				t.Errorf("runs show: %+v, want %s", shown, want)
			}
		})
	}
}

func TestADeclineFromAClockThatDisagrees(t *testing.T) {
	for name, skewOfBob := range map[string]time.Duration{
		"agree": 0, "seconds behind": -3 * time.Second, "over a day behind": -36 * time.Hour, "over a day ahead": 36 * time.Hour,
	} {
		t.Run("after the run stopped, "+name, func(t *testing.T) {
			sh, skew := skewed(t, confirmTargets)
			roomyTakes(t)
			carol, bob := sh.machine("carol"), sh.machine("bob")
			if _, _, err := carol.run("--target", "prod", "s", "r", "promote", "--confirm-wait", "0"); exitCode(err) != cli.ExitNeedsPerson {
				t.Fatalf("carol: %v", err)
			}
			id := firstRunID(t, bob)
			skew.Store(int64(skewOfBob))
			bob.mustRun("runs", "decline", id, "promote", "--reason", "wrong night")
			skew.Store(0)
			says(t, carol, summary{ID: id, Result: "failed", User: "carol", FailedStep: "promote", Error: "wrong night"})
			// A resume takes the answer, and says who gave it.
			if _, _, err := carol.run("--target", "prod", "s", "r", "promote", "--resume", "--confirm-wait", "0"); exitCode(err) != cli.ExitFailed {
				t.Fatalf("the resume: %v", err)
			}
			says(t, bob, summary{ID: id, Result: "failed", User: "carol", FailedStep: "promote", Error: "declined by bob: wrong night"})
		})
		t.Run("while the run waits, "+name, func(t *testing.T) {
			sh, skew := skewed(t, confirmTargets)
			roomyTakes(t)
			carol, bob := sh.machine("carol"), sh.machine("bob")
			var runErr error
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _, runErr = carol.run("--target", "prod", "s", "r", "promote", "--confirm-wait", "2m")
			}()
			id := awaitedRun(t, carol)
			skew.Store(int64(skewOfBob))
			bob.mustRun("runs", "decline", id, "promote", "--reason", "wrong night")
			<-done
			skew.Store(0)
			if exitCode(runErr) != cli.ExitFailed {
				t.Fatalf("carol: %v", runErr)
			}
			says(t, bob, summary{ID: id, Result: "failed", User: "carol", FailedStep: "promote", Error: "declined by bob: wrong night"})
		})
	}
}
