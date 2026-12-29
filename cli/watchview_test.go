package cli

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

var watchNow = time.Date(2026, 3, 2, 14, 32, 10, 0, time.Local)

func watchRun(id, target, result string, now runNow) watched {
	return watched{now: now, r: &runInfo{
		ID: id + "00000000", Action: "site release deploy", Target: target, Result: result,
		Started: watchNow.Add(-2 * time.Minute), User: "you", Params: map[string]string{"version": "1.4.0"},
	}}
}

func watchRuns() []watched {
	return []watched{
		watchRun("aaaa", "prod-eu", "unfinished", runNow{state: nowRunning, step: "upload", num: 3, of: 6, since: watchNow.Add(-100 * time.Second)}),
		watchRun("bbbb", "prod-us", "unfinished", runNow{state: nowWaiting, step: "go-live", who: "a member of approvers", since: watchNow.Add(-19 * time.Minute)}),
		watchRun("cccc", "staging", "ok", runNow{}),
	}
}

func listView(w, h int) *view {
	v := &view{tool: "guide", base: "guide", w: w, h: h, every: time.Minute}
	v.setRuns(watchRuns(), watchNow)
	return v
}

// drawn is the frame, checked to fit the terminal.
func drawn(t *testing.T, v *view) string {
	t.Helper()
	lines := v.lines(watchNow)
	if len(lines) > v.h {
		t.Errorf("%d lines on %d rows:\n%s", len(lines), v.h, strings.Join(lines, "\n"))
	}
	for _, l := range lines {
		if textWidth(l) > v.w || strings.ContainsAny(l, "\x1b\r\n\t") {
			t.Errorf("a line of %d columns on %d, or with control characters: %q", textWidth(l), v.w, l)
		}
	}
	return strings.Join(lines, "\n")
}

func has(t *testing.T, frame string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(frame, text) {
			t.Errorf("no %q in:\n%s", text, frame)
		}
	}
}

func TestWatchListFrames(t *testing.T) {
	has(t, drawn(t, listView(80, 24)),
		"guide runs", "as of 14:32:10, every 1m", "STARTED", "ACTION", "TARGET", "WHAT IS HAPPENING", "RUN",
		"> 14:30", "running: upload (step 3 of 6), 1m40s", "waiting for a member of approvers", "aaaa0000",
		`Actions are under "site release".`, "j/k choose")
	has(t, drawn(t, listView(60, 24)), "> 14:30 deploy prod-eu", "\n        running: upload (step 3 of 6), 1m40s")

	v := listView(80, 24)
	v.failing, v.failure, v.retry = watchNow, "s3://acme-ops-state:\nrequest\x1b[2J timed out", 2*time.Minute
	v.warning = "a line\x1b[31m was skipped"
	has(t, drawn(t, v), "THE STORE HAS NOT ANSWERED SINCE 14:32:10", "Trying again in 2m.", "was running: upload", "was waiting for")

	v = listView(60, 24)
	v.runs[0].r.Target = strings.Repeat("本番環境", 20)
	drawn(t, v)
	v.w = 100
	drawn(t, v)

	v = listView(80, 24)
	v.setRuns(nil, watchNow)
	has(t, drawn(t, v), "No runs yet.")
	v.filtered = true
	has(t, drawn(t, v), "No runs match.")
}

func TestWatchHelpAndFootFit(t *testing.T) {
	for _, h := range []int{6, 24} {
		v := listView(60, h)
		v.key("?")
		drawn(t, v)
	}
	v := listView(60, 24)
	for _, open := range []bool{false, true} {
		if open {
			v.key("l")
		}
		for _, l := range v.foot() {
			if textWidth(l) > 60 {
				t.Errorf("foot of %d columns: %q", textWidth(l), l)
			}
		}
	}
	// A narrower terminal cuts the bottom lines too.
	v.w, v.warning = 30, strings.Repeat("unreadable ", 10)
	drawn(t, v)
}

func TestWatchRunFrames(t *testing.T) {
	v := listView(80, 24)
	v.runs[1].steps = []engine.Step{&fakeStep{name: "build"}, &engine.Manual{StepName: "go-live"}, &fakeStep{name: "announce"}}
	v.runs[1].r.Lines = []auditLine{{Time: watchNow, Step: "build", Result: "applied"}}
	v.base = "guide --state-dir /srv/a-state-directory-with-a-long-name-that-goes-on"
	v.key("j")
	v.key("l")
	v.read = watchNow
	// Commands are never cut: the terminal wraps them.
	confirm := "  " + v.base + " runs confirm bbbb0000 go-live"
	v.w, v.h = 50, 40
	if lines := v.lines(watchNow); !slices.Contains(lines, confirm) || !slices.Contains(lines, "  "+v.base+` runs decline bbbb0000 go-live --reason "why"`) {
		t.Errorf("no whole command in:\n%s", strings.Join(lines, "\n"))
	}
	v.w, v.h = 80, 24
	v.base = "guide"
	has(t, drawn(t, v), "site release deploy on prod-us", "run bbbb0000", "by you", "version=1.4.0",
		"WAITING for a member of approvers to confirm go-live", "> go-live", "waiting", "announce", "not started", "j/k scroll")

	// A short terminal scrolls, and stops with the last line at the bottom.
	v.h = 10
	v.key("G")
	has(t, drawn(t, v), "guide runs decline bbbb0000 go-live")
	v.key("k")
	drawn(t, v)
	v.key("g")
	v.key("g")
	has(t, drawn(t, v), "WAITING")
}

// Every part of an opened run can be reached by scrolling, at any size and
// with any length of value or command.
func TestWatchRunReachesEverything(t *testing.T) {
	const flags = " --state-dir /srv/a-state-directory-with-a-long-name --config /etc/guide/a-long-name-too.yaml"
	for _, tt := range []struct {
		w, h, value int
		flags       string
	}{
		{80, 24, 700, ""},
		{80, 24, 1700, ""},
		{80, 24, 2500, ""}, // the command is longer than the screen
		{30, 10, 3, flags},
		{30, 10, 60, ""},
		{30, 10, 60, flags},
	} {
		v := listView(tt.w, tt.h)
		v.base = "guide" + tt.flags
		long := strings.Repeat("v", tt.value) + "END"
		resume := v.base + " site release deploy --notes=" + long + " --resume"
		v.runs[1].r.Params = map[string]string{"notes": long}
		v.runs[1].resume, v.runs[1].now.over = resume, true
		v.key("j")
		v.key("l")
		frame := func() string {
			lines := v.lines(watchNow)
			rows := 0
			for _, l := range lines {
				rows += max(1, (textWidth(l)+tt.w-1)/tt.w)
			}
			if rows != tt.h {
				t.Fatalf("%+v: %d rows:\n%s", tt, rows, strings.Join(lines, "\n"))
			}
			return strings.Join(lines, "\n")
		}
		// Row by row, what was on screen adds up to the whole of the run.
		seen := frame()
		whole := false
		for range 500 {
			at := v.scroll
			v.key("j")
			all := frame()
			whole = whole || strings.Contains(all, "  "+resume+"\n")
			seen += "\n" + all
			if v.scroll == at { // j goes no further
				break
			}
		}
		flat := strings.ReplaceAll(seen, "\n", "")
		for _, want := range []string{"WAITING", "go-live", "continue", "END", "--resume", "bbbb0000"} {
			if !strings.Contains(flat, want) {
				t.Errorf("%+v: never saw %q", tt, want)
			}
		}
		// A command that fits the screen is on it as one line, to be copied.
		if fits := textWidth(resume) < tt.w*(tt.h-6); fits != whole && fits {
			t.Errorf("%+v: the command was never whole", tt)
		}
		if textWidth(resume) > tt.w*tt.h {
			has(t, flat, "Make the window bigger")
		}
		v.key("G")
		if all := frame(); strings.TrimSpace(strings.Join(strings.Split(all, "\n")[2:tt.h/2], "")) == "" {
			t.Errorf("%+v: G left an empty screen:\n%s", tt, all)
		}
	}
}

func TestWatchListKeys(t *testing.T) {
	v := listView(80, 24)
	v.key("j")
	// A new run pushes the selected one down, and the selection stays on it.
	v.setRuns(append([]watched{watchRun("dddd", "prod-eu", "ok", runNow{})}, watchRuns()...), watchNow)
	if v.sel != "bbbb00000000" || v.at != 2 {
		t.Errorf("selected %s at %d", v.sel, v.at)
	}
	// It stays on its row when the run is gone.
	v.setRuns(watchRuns()[2:], watchNow)
	if v.sel != "cccc00000000" || v.at != 0 {
		t.Errorf("selected %s at %d", v.sel, v.at)
	}

	v = listView(80, 24)
	press := func(keys ...string) {
		for _, k := range keys {
			v.key(k)
		}
	}
	at := func(want int) {
		t.Helper()
		if v.at != want {
			t.Errorf("at row %d, want %d", v.at, want)
		}
	}
	press("G")
	at(2)
	press("g", "g")
	at(0)
	press("end")
	at(2)
	press("home")
	at(0)
	press("g", "j", "g") // two g's with a key between are not gg
	at(1)
	press("/", "s", "t", "a", "g", "enter")
	at(2)
	press("/", "p", "r", "o", "d", "enter")
	at(0)
	press("n")
	at(1)
	press("N")
	at(0)
	press("/", "q", "j", "backspace")
	if v.query != "q" || !v.typing {
		t.Errorf("typed %q", v.query)
	}
	press("esc")
	if v.typing || v.query != "" {
		t.Error("Esc didn't cancel")
	}
	v.h = 8
	v.lines(watchNow) // sets what a page is: half of two runs
	press("ctrl-d")
	at(1)
	press("ctrl-u")
	at(0)
}

func TestWatchRunBeforeTheList(t *testing.T) {
	v := &view{tool: "guide", w: 80, h: 24, open: new(watchRuns()[2]), read: watchNow}
	has(t, drawn(t, v), "as of 14:32:10")
	v.key("h")
	if frame := drawn(t, v); !strings.Contains(frame, "Reading the history...") || strings.Contains(frame, "as of") {
		t.Errorf("the list before it is read:\n%s", frame)
	}
}

func TestWatchParseKeys(t *testing.T) {
	keys, rest := parseKeys([]byte("j\x1b[A\x1bOB\x1b[5~\x1b[99zé\r\x1b"), false)
	if want := []string{"j", "up", "down", "pgup", "é", "enter"}; !slices.Equal(keys, want) || string(rest) != "\x1b" {
		t.Errorf("keys %q, rest %q", keys, rest)
	}
	for in, want := range map[string]string{"\x1b": "esc", "\x1bj": "esc j", "\x1b[": "", "\x03\x1a\x04\x15\x7f\x01": "ctrl-c ctrl-z ctrl-d ctrl-u backspace"} {
		keys, rest := parseKeys([]byte(in), true)
		if got := strings.Join(keys, " "); got != want || len(rest) > 0 {
			t.Errorf("%q: keys %q, rest %q", in, got, rest)
		}
	}
	// Half an arrow key, or half a letter, waits for the rest.
	for _, in := range []string{"\x1b[", "\x1b[5", "\xc3"} {
		if keys, rest := parseKeys([]byte(in), false); len(keys) > 0 || string(rest) != in {
			t.Errorf("%q: keys %q, rest %q", in, keys, rest)
		}
	}
}

func TestWatchNextRead(t *testing.T) {
	s := time.Second
	for _, tt := range []struct {
		every, took, last time.Duration
		failed            bool
		want              time.Duration
	}{
		{10 * s, s / 10, 0, false, 10 * s},
		{10 * s, 3 * s, 0, false, 30 * s},
		{10 * s, s, 10 * s, true, 20 * s},
		{10 * s, s, 4 * time.Minute, true, watchSlowest},
		{time.Minute, s, time.Minute, true, 2 * time.Minute},
		{10 * s, s, 4 * time.Minute, false, 10 * s},
		// After a failure, never longer than the longest wait, however long it took.
		{10 * s, 2 * time.Minute, 0, true, watchSlowest},
		{10 * s, 40 * s, 0, true, watchSlowest},
	} {
		if got := nextRead(tt.every, tt.took, tt.last, tt.failed); got != tt.want {
			t.Errorf("nextRead(%s, %s, %s, %v) = %s, want %s", tt.every, tt.took, tt.last, tt.failed, got, tt.want)
		}
	}
}

// Nothing from the history, or typed, reaches the terminal as a control character.
func TestWatchFramesAreClean(t *testing.T) {
	const bad = "x\x1b[2J\u009b\u202e"
	v := listView(100, 30)
	w := &v.runs[1]
	w.r.Action, w.r.Target, w.r.User = "site "+bad, bad, bad
	w.r.Params = map[string]string{bad: bad}
	w.now.step, w.now.who = bad, bad
	w.r.Lines = []auditLine{{Time: watchNow, Step: bad, Result: bad, ConfirmedBy: bad}}
	v.filtered, v.warning = true, bad
	check := func() {
		t.Helper()
		if frame := drawn(t, v); strings.ContainsAny(frame, "\x1b\u009b\u202e") {
			t.Errorf("a control character in:\n%q", frame)
		}
	}
	check()
	v.key("j")
	v.key("l")
	check()
	w = v.open
	w.now = runNow{}
	w.r.Result, w.r.Error = "failed", bad
	check()
	v.failing, v.failure = watchNow, bad
	check()
	v.key("/")
	v.key("\u009b")
	v.key("\u202e")
	check()
	v.key("enter")
	check()
}

func TestWatchOpenedRunKeys(t *testing.T) {
	v := listView(80, 8)
	v.listed = watchNow.Add(-5 * time.Minute)
	v.read = watchNow // another run was read since the list was
	v.key("j")
	v.key("l")
	has(t, drawn(t, v), "as of 14:27:10")

	// n goes through what is found and round to the first again, also with
	// finds on the last screen: the run's id is above it and twice on it.
	for _, k := range []string{"/", "b", "b", "b", "b", "enter"} {
		v.key(k)
	}
	seen := []int{v.scroll}
	for range 10 {
		drawn(t, v)
		v.key("n")
		drawn(t, v)
		seen = append(seen, v.scroll)
	}
	if !slices.Contains(seen[1:], seen[0]) || len(slices.Compact(slices.Clone(seen))) < 2 {
		t.Errorf("n doesn't go round: %v", seen)
	}

	v.h = 40 // the run fits the screen
	drawn(t, v)
	for _, tt := range []struct{ text, want string }{{"wait", "found on this screen: wait"}, {"zebra", "not found: zebra"}} {
		v.key("/")
		for _, r := range tt.text {
			v.key(string(r))
		}
		v.key("enter")
		has(t, drawn(t, v), tt.want)
	}
}

// A run that ended waiting for an answer this screen can't see is not said to be
// without one.
func TestWatchOpenedRunUnseenAnswer(t *testing.T) {
	v := listView(100, 40)
	v.runs[1].now.over, v.runs[1].now.unseen = true, true
	v.runs[1].resume = "guide site release deploy --resume"
	has(t, drawn(t, v), "ended while waiting for")
	v.key("j")
	v.key("l")
	frame := drawn(t, v)
	has(t, frame, "ENDED while waiting for", "their answer, if given,", "If they haven't answered, they type", "runs confirm bbbb0000", "To go on:", "--resume")
	if strings.Contains(frame, "After their answer") {
		t.Errorf("says there is no answer:\n%s", frame)
	}
}

// Nothing to continue while the run is going; and a run that is gone says so,
// with what was last read of it.
func TestWatchOpenedRunSaysWhatIsTrue(t *testing.T) {
	v := listView(80, 30)
	v.runs[0].resume = "guide site release deploy --resume"
	v.key("l")
	if frame := drawn(t, v); strings.Contains(frame, "--resume") {
		t.Errorf("a running run can be continued:\n%s", frame)
	}
	v.gone = true
	frame := drawn(t, v)
	has(t, frame, "no longer in the history", "upload")
	if strings.Contains(frame, "STORE") {
		t.Errorf("says the store didn't answer:\n%s", frame)
	}
}

// A read that answers about a run other than the opened one changes neither
// the time the opened run is "as of" nor its banner.
func TestWatchLateAnswerAboutAnotherRun(t *testing.T) {
	v := listView(80, 30)
	v.key("j")
	v.key("l")
	late := watchRuns()[0]
	v.setRun(late, watchNow.Add(9*time.Second))
	has(t, drawn(t, v), "as of 14:32:10")
	v.setGone(late.r.ID)
	if frame := drawn(t, v); strings.Contains(frame, "no longer in the history") {
		t.Errorf("says the opened run is gone:\n%s", frame)
	}
	v.setGone(v.open.r.ID)
	has(t, drawn(t, v), "no longer in the history")
}

// What is on the screen is found, also where a long value is broken over two
// rows, inside a word or at a space.
func TestWatchFindAcrossRows(t *testing.T) {
	for before := 50; before <= 90; before++ {
		for _, long := range []string{
			strings.Repeat("x", before) + "needle" + strings.Repeat("y", 100),
			strings.Repeat("x", before) + " two needle " + strings.Repeat("y", 100),
		} {
			want := "needle"
			if strings.Contains(long, " ") {
				want = "two needle"
			}
			v := listView(80, 40)
			v.runs[0].r.Params = map[string]string{"msg": long}
			v.key("l")
			drawn(t, v)
			v.key("/")
			for _, r := range want {
				v.key(string(r))
			}
			v.key("enter")
			if frame := drawn(t, v); !strings.Contains(frame, "found on this screen: "+want) {
				t.Fatalf("%q %d characters in: not found:\n%s", want, before, frame)
			}
		}
	}
}

// A character written as an emoji, with U+FE0F, takes two columns.
func TestWatchEmojiWidth(t *testing.T) {
	// The last two are wide without it.
	for _, s := range []string{"\u26a0\ufe0f", "\u2764\ufe0f", "1\ufe0f\u20e3", "\u26a1\ufe0f", "\u2b50\ufe0f"} {
		if got := textWidth(s); got != 2 {
			t.Errorf("%q: %d columns", s, got)
		}
	}
}

// A row is never cut or broken between a character and its U+FE0F.
func TestWatchKeepsAnEmojiWhole(t *testing.T) {
	const sign = "\u26a0\ufe0f"
	if got := fit("a"+sign+"bcdef", 5); got != "a..." {
		t.Errorf("cut: %q", got)
	}
	for _, tc := range []struct {
		w    int
		line string
		want []string
	}{
		{2, "a" + sign + "b", []string{"a", sign, "b"}},
		{3, "a" + sign + "b", []string{"a" + sign, "b"}},
		{1, sign + "b", []string{sign, "b"}}, // wider than the terminal
	} {
		if rows, _ := (&view{w: tc.w}).split([]string{tc.line}); !slices.Equal(rows, tc.want) {
			t.Errorf("%q in %d columns: %q, want %q", tc.line, tc.w, rows, tc.want)
		}
	}
}
