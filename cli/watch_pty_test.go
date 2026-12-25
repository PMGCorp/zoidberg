//go:build darwin || linux

package cli

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"

	"github.com/PMGCorp/zoidberg/internal/ptytest"
)

// watchListed is on the list of watchHistory's runs, whose actions share a prefix.
const watchListed = `Actions are under "s r"`

// watchSession is a runs watch in a child process, on a pseudo-terminal the
// test types into.
type watchSession struct {
	t          *testing.T
	controller *os.File
	tty        *os.File
	cmd        *exec.Cmd
	before     *term.State
	mu         sync.Mutex
	out        bytes.Buffer
}

// TestWatchChild is the child: the tool itself, on its stdin and stdout.
func TestWatchChild(t *testing.T) {
	dir := os.Getenv("WATCH_DIR")
	if dir == "" {
		t.Skip("run by the other tests")
	}
	where, how, _ := strings.Cut(os.Getenv("WATCH_HOOK"), " ")
	var reads int
	watchHook = func(at string) {
		if at != where {
			return
		}
		reads++
		switch {
		case how == "panic":
			panic("panic at " + at)
		case how == "hang" && reads > 1:
			time.Sleep(time.Minute)
		}
	}
	root := New("tool", stateTool(&fakeStep{name: "two"}, "")...)
	root.SetArgs(append([]string{"--state-dir", dir, "runs", "watch"}, strings.Fields(os.Getenv("WATCH_ARGS"))...))
	err := root.ExecuteContext(t.Context())
	if err != nil {
		os.Stderr.WriteString("Error: " + err.Error() + "\n")
	}
	os.Exit(ExitCode(err))
}

func startWatch(t *testing.T, env ...string) *watchSession {
	t.Helper()
	controller, tty := ptytest.Open(t)
	s := &watchSession{t: t, controller: controller, tty: tty}
	if err := unix.IoctlSetWinsize(int(tty.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: 100}); err != nil {
		t.Fatal(err)
	}
	var err error
	if s.before, err = term.GetState(int(tty.Fd())); err != nil {
		t.Fatal(err)
	}
	s.cmd = exec.Command(os.Args[0], "-test.run=^TestWatchChild$")
	s.cmd.Env = append(os.Environ(), "TERM=xterm")
	s.cmd.Env = append(s.cmd.Env, env...)
	s.cmd.Stdin, s.cmd.Stdout, s.cmd.Stderr = tty, tty, tty
	// A group of its own in the test's session, as a shell gives a command.
	s.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.cmd.Process.Kill() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := controller.Read(buf)
			s.mu.Lock()
			s.out.Write(buf[:n])
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return s
}

func (s *watchSession) output() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.String()
}

// frame is the last screen drawn.
func (s *watchSession) frame() string {
	out := s.output()
	if i := strings.LastIndex(out, "\x1b[H\x1b[2J"); i >= 0 {
		return out[i:]
	}
	return ""
}

func (s *watchSession) until(what string, ok func() bool) {
	s.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			s.t.Fatalf("no %s; the terminal shows %q", what, s.output())
		}
	}
}

func (s *watchSession) shows(text string) {
	s.t.Helper()
	s.until("screen with "+text, func() bool { return strings.Contains(s.frame(), text) })
}

func (s *watchSession) types(keys string) {
	s.t.Helper()
	if _, err := s.controller.WriteString(keys); err != nil {
		s.t.Fatal(err)
	}
}

func (s *watchSession) exit() int {
	s.t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()
	select {
	case err := <-done:
		if e, ok := errors.AsType[*exec.ExitError](err); ok {
			return e.ExitCode()
		}
		if err != nil {
			s.t.Fatal(err)
		}
		return 0
	case <-time.After(20 * time.Second):
		s.t.Fatalf("the tool did not end; the terminal shows %q", s.output())
		return 0
	}
}

// asItWas checks the terminal is as before the screen, and on the screen it was.
func (s *watchSession) asItWas() {
	s.t.Helper()
	now, err := term.GetState(int(s.tty.Fd()))
	if err != nil {
		s.t.Fatal(err)
	}
	if *now != *s.before {
		s.t.Errorf("the terminal is not as it was: %+v, was %+v", *now, *s.before)
	}
	s.until("return to the first screen", func() bool {
		out := s.output()
		return strings.LastIndex(out, "\x1b[?1049l") > strings.LastIndex(out, "\x1b[?1049h") &&
			strings.LastIndex(out, "\x1b[?25h") > strings.LastIndex(out, "\x1b[?25l")
	})
}

func watchHistory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, host := range []string{"a", "b"} {
		if out, err := run(t, dir, stateTool(&fakeStep{name: "two"}, ""), "s", "r", "ship", "--host="+host); err != nil {
			t.Fatal(err, out)
		}
	}
	return dir
}

func TestWatchGivesTheTerminalBack(t *testing.T) {
	dir := watchHistory(t)
	tests := []struct {
		name string
		do   func(*watchSession)
		code int
	}{
		{"q", func(s *watchSession) { s.types("q") }, 0},
		{"Ctrl-C", func(s *watchSession) { s.types("\x03") }, 0},
		{"SIGINT", func(s *watchSession) { _ = s.cmd.Process.Signal(syscall.SIGINT) }, ExitInterrupted},
		{"SIGTERM", func(s *watchSession) { _ = s.cmd.Process.Signal(syscall.SIGTERM) }, ExitTerminated},
		{"SIGHUP", func(s *watchSession) { _ = s.cmd.Process.Signal(syscall.SIGHUP) }, ExitHangup},
		{"SIGQUIT", func(s *watchSession) { _ = s.cmd.Process.Signal(syscall.SIGQUIT) }, ExitInterrupted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := startWatch(t, "WATCH_DIR="+dir)
			s.shows(watchListed)
			if now, _ := term.GetState(int(s.tty.Fd())); now == nil || *now == *s.before {
				t.Fatal("the screen didn't take the terminal")
			}
			tt.do(s)
			if code := s.exit(); code != tt.code {
				t.Errorf("exit code %d, want %d: %q", code, tt.code, s.output())
			}
			s.asItWas()
		})
	}
	for _, where := range []string{"draw", "keys", "read", "log"} {
		t.Run("panic at "+where, func(t *testing.T) {
			s := startWatch(t, "WATCH_DIR="+dir, "WATCH_HOOK="+where+" panic")
			if code := s.exit(); code != 2 {
				t.Errorf("exit code %d, want a panic's 2", code)
			}
			s.asItWas()
			out := s.output()
			if at := strings.Index(out, "panic: panic at "+where); at < 0 || at < strings.LastIndex(out, "\x1b[?1049l") {
				t.Errorf("the panic isn't shown after the screen is gone: %q", out)
			}
		})
	}
}

func TestWatchStopsAndContinues(t *testing.T) {
	s := startWatch(t, "WATCH_DIR="+watchHistory(t))
	s.shows(watchListed)
	for range 2 {
		s.types("\x1a")
		var ws syscall.WaitStatus
		s.until("stopped tool", func() bool {
			pid, err := syscall.Wait4(s.cmd.Process.Pid, &ws, syscall.WUNTRACED|syscall.WNOHANG, nil)
			// The low bits say stopped on Linux and macOS. ws.Stopped() is false
			// on macOS for SIGSTOP.
			return err == nil && pid == s.cmd.Process.Pid && ws&0x7f == 0x7f
		})
		s.asItWas()
		entered := strings.Count(s.output(), "\x1b[?1049h")
		if err := syscall.Kill(-s.cmd.Process.Pid, syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		s.until("screen taken again", func() bool {
			now, err := term.GetState(int(s.tty.Fd()))
			return err == nil && *now != *s.before && strings.Count(s.output(), "\x1b[?1049h") > entered &&
				strings.Contains(s.output()[strings.LastIndex(s.output(), "\x1b[?1049h"):], watchListed)
		})
	}
	s.types("q")
	if code := s.exit(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	s.asItWas()
}

func TestWatchKeys(t *testing.T) {
	s := startWatch(t, "WATCH_DIR="+watchHistory(t))
	s.shows("> ")
	for _, step := range []struct{ keys, want string }{
		{"j", "host=a"},
		{"\x1b[A", "host=b"},
		{"\x1b[B", "host=a"},
		{"k", "host=b"},
		{"G", "host=a"},
		{"gg", "host=b"},
	} {
		s.types(step.keys)
		s.types("l")
		s.shows(step.want)
		s.types("\x1b") // Esc alone
		s.shows("j/k choose")
	}
	s.types("?")
	s.shows("Nothing is changed from here")
	s.types("x/nothing-like-it\r")
	s.shows("not found: nothing-like-it")
	s.types("q")
	s.exit()
	s.asItWas()
}

func TestWatchKeysDoNotWaitForTheStore(t *testing.T) {
	s := startWatch(t, "WATCH_DIR="+watchHistory(t), "WATCH_HOOK=read hang")
	s.shows(watchListed)
	s.types("r") // the read that hangs
	s.types("l")
	s.shows("h/Esc back")
	start := time.Now()
	s.types("q")
	s.exit()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("q took %s while a read hung", d)
	}
	s.asItWas()
}

func TestWatchOpensARunAndRefuses(t *testing.T) {
	dir := watchHistory(t)
	s := startWatch(t, "WATCH_DIR="+dir, "WATCH_ARGS="+latestRun(t, dir, stateTool(&fakeStep{name: "two"}, ""))[:8])
	s.shows("host=b")
	s.shows("h/Esc back")
	s.types("h")
	s.shows("j/k choose")
	s.shows(watchListed)
	s.types("q")
	s.exit()

	for _, tt := range []struct {
		env  string
		want string
	}{
		{"TERM=dumb", "use 'tool runs' and 'tool runs show <run>'"},
		{"WATCH_ARGS=nosuchrun", `no run "nosuchrun"`},
	} {
		s := startWatch(t, "WATCH_DIR="+dir, tt.env)
		if code := s.exit(); code != ExitUsage {
			t.Errorf("%s: exit code %d", tt.env, code)
		}
		s.until("message", func() bool { return strings.Contains(s.output(), tt.want) })
		if strings.Contains(s.output(), "\x1b[?1049h") {
			t.Errorf("%s: the screen was entered", tt.env)
		}
	}
	out, err := run(t, dir, stateTool(&fakeStep{name: "two"}, ""), "runs", "watch")
	if ExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "needs a terminal") {
		t.Errorf("without a terminal: %v\n%s", err, out)
	}
}
