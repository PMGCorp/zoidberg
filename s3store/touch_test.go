//go:build integration

package s3store_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/engine"
)

// touching runs, from this machine, a tool of two actions that both change the
// database: failover and upgrade.
func (m *machine) touching(failover, upgrade *step, args ...string) (string, error) {
	m.sh.t.Helper()
	database := []cli.Touch{{What: "database"}}
	root := cli.New("tool", cli.System{Name: "s", Resources: []cli.Resource{{Name: "r", Actions: []cli.Action{
		{Name: "failover", Steps: []engine.Step{failover}, Touches: database},
		{Name: "upgrade", Steps: []engine.Step{upgrade}, Touches: database},
	}}}})
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(append([]string{"--config", m.sh.cfg, "--target", "prod"}, args...))
	whoMu.Lock()
	m.sh.t.Setenv("XDG_STATE_HOME", m.state)
	whoNow = m.user
	whoMu.Unlock()
	err := root.ExecuteContext(m.sh.t.Context())
	return out.String(), err
}

func TestAThingIsHeldAcrossMachines(t *testing.T) {
	sh := newShared(t, `{"prod": {}}`)
	roomyTakes(t)
	alice, bob, carol := sh.machine("alice"), sh.machine("bob"), sh.machine("carol")
	failover, upgrade := &step{name: "failover"}, &step{name: "upgrade", always: true}
	started := make(chan struct{})
	failover.block = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	var aliceErr error
	var aliceOut string
	done := make(chan struct{})
	go func() {
		defer close(done)
		aliceOut, aliceErr = alice.touching(failover, upgrade, "s", "r", "failover")
	}()
	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("alice's run never reached its step")
	}

	out, err := bob.touching(failover, upgrade, "s", "r", "upgrade")
	if exitCode(err) != cli.ExitLocked || !strings.Contains(err.Error(), "database on prod is held by another run: s r failover, started by alice@") ||
		!strings.Contains(err.Error(), "within 3 minutes, or: tool --config "+sh.cfg+" --target prod s r failover --unlock --reason 'why'") {
		t.Errorf("bob: exit %d, %v\n%s", exitCode(err), err, out)
	}
	if upgrade.count() != 0 {
		t.Error("bob's step ran")
	}
	// Unlocking the action that was refused breaks nothing of alice's.
	out, err = bob.touching(failover, upgrade, "s", "r", "upgrade", "--unlock", "--reason", "wrong one")
	if err != nil || !strings.Contains(out, "database on prod was not unlocked: s r failover holds it") {
		t.Errorf("bob's unlock: %v\n%s", err, out)
	}
	select {
	case <-done:
		t.Fatalf("alice's run stopped: %v\n%s", aliceErr, aliceOut)
	case <-time.After(time.Second):
	}
	// Unlocking alice's action breaks both of its locks.
	out, err = carol.touching(failover, upgrade, "s", "r", "failover", "--unlock", "--reason", "alice's laptop died")
	if err != nil || !strings.Contains(out, "unlocked s r failover on prod: it was held by alice@") || !strings.Contains(out, "; unlocked database on prod too") {
		t.Errorf("carol's unlock: %v\n%s", err, out)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("alice's run didn't stop")
	}
	if !errors.Is(aliceErr, engine.ErrLockLost) {
		t.Errorf("alice: %v\n%s", aliceErr, aliceOut)
	}
	// The next run is told of the one that did not finish.
	out, err = bob.touching(failover, upgrade, "s", "r", "upgrade")
	if err != nil || !strings.Contains(out, "note: s r failover (by alice@") {
		t.Errorf("bob again: %v\n%s", err, out)
	}
	// A thing keeps no history, so nothing lists one or cleans one.
	for _, args := range [][]string{{"runs"}, {"runs", "clean", "--keep", "0", "--include-resumable"}} {
		out, err = bob.touching(failover, upgrade, args...)
		if err != nil || strings.Contains(out, "_touch") {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	// The run that did not finish has been cleaned away, so nothing is said.
	out, err = bob.touching(failover, upgrade, "s", "r", "upgrade")
	if err != nil || strings.Contains(out, "note:") {
		t.Errorf("after clean: %v\n%s", err, out)
	}
	alice.noLocalState()
	bob.noLocalState()
}
