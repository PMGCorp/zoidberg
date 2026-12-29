//go:build unix

package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

// A signal during the wait, or during the look that ends it, stops the fleet
// with the signal's code, never as a canary that is no longer done.
func TestCanaryWaitStoppedByASignal(t *testing.T) {
	for _, tt := range []struct {
		name   string
		inLook bool
		done   bool // what the check answers after the signal
		fails  bool
		sig    syscall.Signal
		code   int
	}{
		{name: "in the wait", sig: syscall.SIGINT, code: ExitInterrupted},
		{name: "in the wait, SIGTERM", sig: syscall.SIGTERM, code: ExitTerminated},
		{name: "in the wait, SIGHUP", sig: syscall.SIGHUP, code: ExitHangup},
		{name: "in the look, a failed check", inLook: true, fails: true, sig: syscall.SIGINT, code: ExitInterrupted},
		{name: "in the look, not done", inLook: true, sig: syscall.SIGINT, code: ExitInterrupted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// kill signals this process once and waits until ctx, the one the
			// fleet reads here, has ended. A second signal would find no handler
			// and kill the test program.
			sent := false
			kill := func(ctx context.Context) {
				if sent {
					return
				}
				sent = true
				if err := syscall.Kill(os.Getpid(), tt.sig); err != nil {
					t.Error(err)
				}
				select {
				case <-ctx.Done():
				case <-time.After(10 * time.Second):
					t.Error("the signal never arrived")
				}
			}
			w := newWaitTool()
			looking := false
			w.says = func(ctx context.Context, _ *engine.Env) (bool, error) {
				if !looking || !tt.inLook {
					return true, nil
				}
				kill(ctx)
				if tt.fails {
					return false, errors.New("signal: interrupt")
				}
				return false, nil
			}
			var p *pauses
			p = fakePauses(t, func(n int) {
				if !tt.inLook {
					kill(p.ctx)
					return
				}
				looking = true
			})
			out, _, err := w.run(t, t.Context(), writeConfig(t, threeTargets), t.TempDir(), canaryFlags...)
			if ExitCode(err) != tt.code || w.applied("b") {
				t.Fatalf("exit %d (%v)\n%s", ExitCode(err), err, out)
			}
			if !strings.Contains(out, "the rest weren't started: stopped during the canary wait\n") || strings.Contains(out, "no longer done") {
				t.Errorf("out:\n%s", out)
			}
			if !tt.inLook && len(p.took) != 1 {
				t.Errorf("paused %v after the signal", p.took)
			}
		})
	}
}
