//go:build unix

package cli

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// escWait is how long after an Esc byte the rest of an arrow key may still come.
const escWait = 50 * time.Millisecond

// screen is the terminal while the screen is on it: raw, on the alternate
// screen, with no cursor.
type screen struct {
	mu      sync.Mutex
	in, out *os.File
	saved   *term.State // how the terminal was
	on      bool
	drawn   string
}

func (s *screen) enter() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	was, err := term.MakeRaw(int(s.in.Fd()))
	for errors.Is(err, syscall.EINTR) { // what fg after bg gives
		was, err = term.MakeRaw(int(s.in.Fd()))
	}
	if err != nil {
		return err
	}
	if s.saved == nil {
		s.saved = was
	}
	s.on, s.drawn = true, ""
	_, err = s.out.WriteString("\x1b[?1049h\x1b[?25l")
	return err
}

// leave gives the terminal back. It does nothing when it already has.
func (s *screen) leave() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return
	}
	s.on = false
	_, _ = s.out.WriteString("\x1b[?25h\x1b[?1049l")
	_ = term.Restore(int(s.in.Fd()), s.saved)
}

func (s *screen) draw(lines []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	frame := "\x1b[H\x1b[2J" + strings.Join(lines, "\r\n")
	if s.on && frame != s.drawn {
		s.drawn = frame
		_, _ = s.out.WriteString(frame)
	}
}

// readKeys sends the keys typed until stop is closed, or the terminal is gone,
// which closes keys.
func (s *screen) readKeys(stop <-chan struct{}, keys chan<- string) {
	var held []byte
	buf := make([]byte, 256)
	send := func(typed []string) bool {
		for _, k := range typed {
			select {
			case keys <- k:
			case <-stop:
				return false
			}
		}
		return true
	}
	for {
		select {
		case <-stop:
			return
		default:
		}
		watchHook("keys")
		wait := 100 * time.Millisecond
		if len(held) > 0 {
			wait = escWait
		}
		fds := []unix.PollFd{{Fd: int32(s.in.Fd()), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, int(wait.Milliseconds()))
		switch {
		case err == unix.EINTR:
			continue
		case err != nil:
			close(keys)
			return
		case n == 0:
			if len(held) > 0 {
				typed, _ := parseKeys(held, true)
				held = nil
				if !send(typed) {
					return
				}
			}
			continue
		}
		n, err = s.in.Read(buf)
		if n == 0 || err != nil {
			close(keys)
			return
		}
		var typed []string
		typed, held = parseKeys(append(held, buf[:n]...), false)
		if !send(typed) {
			return
		}
	}
}

// watchScreen shows v on the terminal and keeps it read until the person
// leaves. Reading is beside the keys, which never wait for it.
func watchScreen(ctx context.Context, in, out *os.File, v *view, rd *runReader, every time.Duration) error {
	s := &screen{in: in, out: out}

	sigs := make(chan os.Signal, 8)
	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGTSTP} {
		// One the tool started with ignored stays ignored (see cancelOnSignal).
		if !signal.Ignored(sig) {
			signal.Notify(sigs, sig)
		}
	}
	signal.Notify(sigs, syscall.SIGWINCH, syscall.SIGCONT)
	defer signal.Stop(sigs)

	if err := s.enter(); err != nil {
		s.leave()
		return err
	}
	defer s.leave() // also when this goroutine panics

	ctx, cancel := context.WithCancel(context.WithValue(ctx, panicKey{}, s.leave))
	defer cancel()

	stop, stopped := make(chan struct{}), make(chan struct{})
	keys := make(chan string)
	go func() {
		defer close(stopped)
		defer restoringOnPanic(ctx)()
		s.readKeys(stop, keys)
	}()
	defer func() { close(stop); <-stopped }()

	asks := make(chan *runInfo)
	answers := make(chan reading)
	go func() {
		defer restoringOnPanic(ctx)()
		for {
			select {
			case of := <-asks:
				watchHook("read")
				select {
				case answers <- rd.read(ctx, of):
				case <-ctx.Done():
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	var (
		busy, again bool
		due         <-chan time.Time
		last        time.Duration // the last wait
	)
	ask := func() {
		if busy {
			again = true
			return
		}
		var of *runInfo
		if v.open != nil {
			of = v.open.r
		}
		busy, again, due = true, false, nil
		asks <- of
	}
	ask()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		watchHook("draw")
		v.every = every
		if v.open != nil {
			v.every = watchEvery
		}
		v.w, v.h = 80, 24
		if w, h, err := term.GetSize(int(s.out.Fd())); err == nil && w > 0 && h > 0 {
			v.w, v.h = w, h
		}
		s.draw(v.lines(time.Now()))
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-tick.C:
		case <-due:
			ask()
		case got := <-answers:
			busy = false
			switch {
			case errors.Is(got.err, errGone):
				v.failing, v.failure = time.Time{}, ""
				v.setGone(got.of)
			case got.err != nil:
				if v.failing.IsZero() {
					v.failing = got.at
				}
				v.failure = got.err.Error()
			default:
				v.failing, v.failure = time.Time{}, ""
				v.warning, v.gone = got.warning, false
				if got.isList {
					v.setRuns(got.list, got.at)
				} else {
					v.setRun(*got.one, got.at)
				}
			}
			failed := got.err != nil && !errors.Is(got.err, errGone)
			last = nextRead(v.every, got.took, last, failed)
			v.retry = last
			switch {
			case again || got.isList != (v.open == nil):
				ask() // what is shown changed while it was read
			case got.err == nil && v.open != nil && ranThrough(v.open.r.Result):
				// A run that ran through changes no more.
			default:
				due = time.After(last)
			}
		case k, ok := <-keys:
			if !ok {
				return nil // the terminal is gone
			}
			wasList := v.open == nil
			switch v.key(k) {
			case doQuit:
				return nil
			case doRead:
				ask()
			case doSuspend:
				if err := s.suspend(sigs); err != nil {
					return err
				}
			}
			if isList := v.open == nil; isList != wasList && (!isList || time.Since(v.listed) >= every) {
				ask()
			} else if isList && !wasList && !busy {
				due = time.After(every - time.Since(v.listed))
			}
		case sig := <-sigs:
			switch sig {
			case syscall.SIGWINCH:
			case syscall.SIGTSTP:
				if err := s.suspend(sigs); err != nil {
					return err
				}
			case syscall.SIGCONT:
				// Stopped by another's signal and continued: the shell may
				// have set the terminal back.
				if err := s.enter(); err != nil {
					return err
				}
			default:
				return stoppedBy(sig)
			}
		}
	}
}

// suspend gives the terminal back, stops the tool as Ctrl-Z stops a command,
// and takes the terminal again when it is continued. With no shell to continue
// it, it does nothing.
func (s *screen) suspend(sigs <-chan os.Signal) error {
	if sid, err := unix.Getsid(0); err != nil || sid == syscall.Getpgrp() {
		return nil
	}
	s.leave()
	// SIGSTOP and not SIGTSTP, which is caught here.
	if err := syscall.Kill(0, syscall.SIGSTOP); err != nil {
		return s.enter()
	}
	timeout := time.After(time.Second)
	for {
		select {
		case sig := <-sigs:
			switch sig {
			case syscall.SIGCONT:
				return s.enter()
			case syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT:
				return stoppedBy(sig)
			}
		case <-timeout:
			return s.enter()
		}
	}
}

// stoppedBy is the error of a screen that a signal ended, with the exit code
// the same signal gives a run.
func stoppedBy(sig os.Signal) error {
	code := ExitInterrupted
	switch sig {
	case syscall.SIGTERM:
		code = ExitTerminated
	case syscall.SIGHUP:
		code = ExitHangup
	}
	return withCode(code, signalError{sig})
}
