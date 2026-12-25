//go:build unix

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/testchild"
)

// blockStep says it is running and then waits to be killed or told to end.
type blockStep struct{ done bool }

func (*blockStep) Name() string                                       { return "block" }
func (s *blockStep) Check(context.Context, *engine.Env) (bool, error) { return s.done, nil }
func (s *blockStep) Apply(context.Context, *engine.Env) error {
	fmt.Println("holding")
	io.Copy(io.Discard, os.Stdin) // until the parent closes it
	s.done = true
	return nil
}

func raceSystems() []System {
	return touchTool(
		act("failover", new(blockStep), database),
		act("switch", new(blockStep), database),
		act("upgrade", &fakeStep{name: "upgrade"}, database))
}

type holder struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	out   *bufio.Scanner
	err   *strings.Builder
}

// startHolder runs action in another process.
func startHolder(t *testing.T, state, action string) holder {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestAThingAcrossProcesses$")
	cmd.Env = append(os.Environ(), "ZOIDBERG_TOUCH_CHILD="+action, "ZOIDBERG_STATE_DIR="+state)
	h := holder{cmd: cmd, err: &strings.Builder{}}
	cmd.Stderr = h.err
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if h.stdin, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	h.out = bufio.NewScanner(stdout)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill() })
	return h
}

// holding reports whether the process got as far as its step.
func (h holder) holding() bool {
	for h.out.Scan() {
		if h.out.Text() == "holding" {
			return true
		}
	}
	return false
}

func (h holder) end() int {
	h.stdin.Close()
	for h.out.Scan() {
	}
	err := h.cmd.Wait()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		return ee.ExitCode()
	}
	return 0
}

func TestAThingAcrossProcesses(t *testing.T) {
	if action := os.Getenv("ZOIDBERG_TOUCH_CHILD"); action != "" {
		testchild.ExitWithParent()
		root := New("tool", raceSystems()...)
		root.SetArgs([]string{"--state-dir", os.Getenv("ZOIDBERG_STATE_DIR"), "postgres", "cluster", action})
		os.Exit(ExitCode(root.Execute()))
	}
	t.Run("two at once: one holds, the other is refused", func(t *testing.T) {
		for range 10 {
			state := t.TempDir()
			a, b := startHolder(t, state, "failover"), startHolder(t, state, "switch")
			got := make(chan bool, 2)
			go func() { got <- a.holding() }()
			go func() { got <- b.holding() }()
			var first bool
			select {
			case first = <-got:
			case <-time.After(30 * time.Second):
				t.Fatal("neither said anything")
			}
			// The first answer is the refused one's end, or the holder's line.
			// Give a second holder the time to show itself before letting go.
			second, answered := false, false
			select {
			case second = <-got:
				answered = true
			case <-time.After(200 * time.Millisecond):
			}
			codes := make(chan int, 2)
			a.stdin.Close()
			b.stdin.Close()
			if !answered {
				second = <-got
			}
			for _, h := range []holder{a, b} {
				go func() { codes <- h.end() }()
			}
			x, y := <-codes, <-codes
			if first == second || min(x, y) != 0 || max(x, y) != ExitLocked {
				t.Fatalf("holding %v and %v, exits %d and %d\n%s\n%s", first, second, x, y, a.err, b.err)
			}
		}
	})
	t.Run("a killed holder lets go and is remembered", func(t *testing.T) {
		state := t.TempDir()
		h := startHolder(t, state, "failover")
		if !h.holding() {
			t.Fatalf("not holding: %s", h.err)
		}
		out, err := run(t, state, raceSystems(), "postgres", "cluster", "upgrade")
		refusedFor(t, out, err, "database is held by another run: postgres cluster failover")
		h.cmd.Process.Kill()
		h.cmd.Wait()
		out, err = run(t, state, raceSystems(), "postgres", "cluster", "upgrade")
		if err != nil || !strings.Contains(out, "note: postgres cluster failover (by ") {
			t.Errorf("%v\n%s", err, out)
		}
	})
}
