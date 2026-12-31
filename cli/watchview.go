package cli

// The screen of runs watch: what the keys do and what is drawn. Nothing here
// reads the store or the terminal.

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/width"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/printable"
)

// watched is a run with what the screen shows of it, worked out when it was read.
type watched struct {
	r      *runInfo
	now    runNow
	steps  []engine.Step // nil when this tool can't tell which ran
	resume string        // the command that continues it, or ""
}

// parseKeys reads the keys in b. A sequence that isn't complete is left in
// rest, unless final says that no more bytes are coming for it: then a lone
// Esc is the Esc key.
func parseKeys(b []byte, final bool) (keys []string, rest []byte) {
	for len(b) > 0 {
		c := b[0]
		switch {
		case c == 0x1b:
			if len(b) == 1 {
				if !final {
					return keys, b
				}
				return append(keys, "esc"), nil
			}
			if b[1] != '[' && b[1] != 'O' {
				keys, b = append(keys, "esc"), b[1:]
				continue
			}
			// The sequence ends at its first byte from @ to ~.
			end := slices.IndexFunc(b[2:], func(c byte) bool { return c >= 0x40 && c <= 0x7e })
			if end < 0 {
				if !final {
					return keys, b
				}
				return keys, nil // cut short: nothing
			}
			if k := sequenceKeys[string(b[2:3+end])]; k != "" {
				keys = append(keys, k)
			}
			b = b[3+end:]
			continue
		case c < 0x20 || c == 0x7f:
			if k := controlKeys[c]; k != "" {
				keys = append(keys, k)
			}
			b = b[1:]
			continue
		}
		if !utf8.FullRune(b) && !final {
			return keys, b
		}
		r, size := utf8.DecodeRune(b)
		if r != utf8.RuneError {
			keys = append(keys, string(r))
		}
		b = b[size:]
	}
	return keys, nil
}

var (
	sequenceKeys = map[string]string{
		"A": "up", "B": "down", "H": "home", "F": "end",
		"1~": "home", "4~": "end", "5~": "pgup", "6~": "pgdn", "7~": "home", "8~": "end",
	}
	controlKeys = map[byte]string{
		0x03: "ctrl-c", 0x04: "ctrl-d", 0x15: "ctrl-u", 0x1a: "ctrl-z",
		'\r': "enter", '\n': "enter", 0x08: "backspace", 0x7f: "backspace",
	}
)

// view is what the screen shows, and where the person is on it.
type view struct {
	base string // the command and the flags every printed command begins with
	tool string
	w, h int

	runs   []watched
	listed time.Time // when the list was read, or zero before it was
	sel    string    // the selected run's ID
	at     int       // its row, for when it leaves the list
	top    int       // the first run shown
	open   *watched  // the opened run, or nil for the list
	scroll int       // the first line shown of it
	help   bool

	typing        bool // the text to find is being typed
	query, note   string
	read          time.Time // when the opened run was read
	every         time.Duration
	failing       time.Time // since when the store hasn't answered, or zero
	failure       string
	retry         time.Duration
	warning       string
	gone          bool // the opened run is no longer in the history
	found         int  // the row of the opened run found last
	filtered      bool
	pendingG      bool
	listTop, rows int // of the last drawing: what a page is
	// joins is what was between a line of the opened run's body and the one
	// before, where wrap broke a text: "" inside a word, " " at a space.
	joins map[int]string
}

// What a key asks of the program.
const (
	doNothing = iota
	doQuit
	doRead // read again now
	doSuspend
)

// setRuns puts what was read on the screen. The selection stays on its run,
// and on its row when the run is gone.
func (v *view) setRuns(runs []watched, at time.Time) {
	v.runs, v.listed = runs, at
	i := v.index(v.sel)
	if i < 0 {
		i = min(v.at, len(runs)-1)
	}
	v.selectRow(i)
	if v.open != nil {
		if i := v.index(v.open.r.ID); i >= 0 {
			v.open = new(runs[i])
		}
	}
}

// setRun replaces one run with a newer reading of it. The answer can come after
// another run was opened.
func (v *view) setRun(w watched, at time.Time) {
	if i := v.index(w.r.ID); i >= 0 {
		v.runs[i] = w
	}
	if v.open != nil && v.open.r.ID == w.r.ID {
		v.open, v.read = &w, at
	}
}

// setGone says that the run with id is no longer in the history, if it is still
// the opened one.
func (v *view) setGone(id string) {
	if v.open != nil && v.open.r.ID == id {
		v.gone = true
	}
}

func (v *view) index(id string) int {
	return slices.IndexFunc(v.runs, func(w watched) bool { return w.r.ID == id })
}

func (v *view) selectRow(i int) {
	if len(v.runs) == 0 {
		v.sel, v.at = "", 0
		return
	}
	v.at = max(0, min(i, len(v.runs)-1))
	v.sel = v.runs[v.at].r.ID
}

func (v *view) key(k string) int {
	g := v.pendingG
	v.pendingG = false
	if k == "ctrl-c" {
		return doQuit
	}
	if k == "ctrl-z" {
		return doSuspend
	}
	if v.typing {
		switch k {
		case "enter":
			v.typing = false
			v.find(1, true)
		case "esc":
			v.typing, v.query = false, ""
		case "backspace":
			if _, size := utf8.DecodeLastRuneInString(v.query); size > 0 {
				v.query = v.query[:len(v.query)-size]
			}
		default:
			if utf8.RuneCountInString(k) == 1 {
				v.query += k
			}
		}
		return doNothing
	}
	v.note = ""
	if v.help {
		// Any key leaves the help.
		v.help = false
		if k == "q" {
			return doQuit
		}
		return doNothing
	}
	page := max(1, v.rows/2)
	switch k {
	case "q":
		return doQuit
	case "r":
		return doRead
	case "?":
		v.help = true
	case "/":
		v.typing, v.query = true, ""
	case "n":
		v.find(1, false)
	case "N":
		v.find(-1, false)
	case "j", "down":
		v.move(1)
	case "k", "up":
		v.move(-1)
	case "ctrl-d", "pgdn":
		v.move(page)
	case "ctrl-u", "pgup":
		v.move(-page)
	case "home":
		v.move(-1 << 30)
	case "G", "end":
		v.move(1 << 30)
	case "g":
		if g {
			v.move(-1 << 30)
		} else {
			v.pendingG = true
		}
	case "l", "enter":
		if v.open == nil && len(v.runs) > 0 {
			v.open, v.scroll, v.read = new(v.runs[v.at]), 0, v.listed
			v.found, v.gone = 0, false
		}
	case "h", "esc":
		v.open = nil
	}
	return doNothing
}

// move moves the selection in the list, and scrolls an opened run.
func (v *view) move(by int) {
	if v.open == nil {
		v.selectRow(v.at + by)
		return
	}
	v.scroll = max(0, v.scroll+by) // lines holds it to the last line
}

// find goes to the next run, or line of the opened run, that has the text,
// in the direction by. here lets the place the person is at count.
func (v *view) find(by int, here bool) {
	if v.query == "" {
		return
	}
	var texts []string
	at := v.at
	if v.open == nil {
		for _, w := range v.runs {
			texts = append(texts, strings.Join([]string{w.r.Action, w.r.Target, v.what(w, v.listed), short(w.r.ID)}, " "))
		}
	} else {
		body, _ := v.runLines(v.read)
		rows, cont := v.split(body)
		// A row is searched with as much of the next as could finish the text,
		// when the two are one line or one text that was wrapped.
		line := -1 // the row's line of body
		for i, row := range rows {
			if !cont[i] {
				line++
			}
			if i+1 < len(rows) {
				next, sep, joined := rows[i+1], "", cont[i+1]
				if !joined {
					if sep, joined = v.joins[line+1]; joined {
						next = strings.TrimLeft(next, " ") // the indent
					}
				}
				if joined {
					rest := []rune(sep + next)
					row += string(rest[:min(len(rest), utf8.RuneCountInString(v.query)-1)])
				}
			}
			texts = append(texts, row)
		}
		// From the row found last, when the screen is still where that left it.
		at = v.scroll
		if v.scroll == min(v.found, max(0, len(rows)-v.rows)) {
			at = v.found
		}
	}
	start := 0
	if !here {
		start = 1
	}
	want := strings.ToLower(v.query)
	for i := start; i <= len(texts); i++ {
		j := ((at+by*i)%max(1, len(texts)) + len(texts)) % max(1, len(texts))
		if j < len(texts) && strings.Contains(strings.ToLower(texts[j]), want) {
			switch {
			case v.open == nil:
				v.selectRow(j)
			case len(texts) <= v.rows:
				v.note = "found on this screen: " + printable.Line(v.query) // nothing moves
			default:
				v.found, v.scroll = j, min(j, len(texts)-v.rows)
			}
			return
		}
	}
	v.note = "not found: " + printable.Line(v.query)
}

// The screen's lines, each at most one row of the terminal except one of an
// opened run that the terminal wraps, so that a command is copied whole.
func (v *view) lines(now time.Time) []string {
	if v.help {
		return v.clipped(helpLines[:min(len(helpLines), v.h)])
	}
	var head, body, foot []string
	if v.open != nil {
		body, head = v.runLines(now)
	} else {
		head = v.head(printable.Line(v.tool)+" runs", v.listed, v.every)
	}
	head = append(head, v.banner()...)
	foot = v.foot()
	bottom := max(0, v.h-len(foot))
	head = head[:min(len(head), bottom)]
	room := bottom - len(head)
	if v.open == nil {
		body = v.listLines(now, max(1, room))
	}
	rows, cont := v.split(body)
	if v.open != nil {
		v.rows = max(1, room)
		// No further than shows the last row at the bottom.
		v.scroll = max(0, min(v.scroll, len(rows)-v.rows))
		rows, cont = rows[v.scroll:], cont[v.scroll:]
	}
	out := v.clipped(head)
	shown := min(room, len(rows))
	// The rows of a line are written as one again.
	for i, row := range rows[:shown] {
		if i > 0 && cont[i] {
			out[len(out)-1] += row
		} else {
			out = append(out, row)
		}
	}
	for range room - shown {
		out = append(out, "")
	}
	return append(out, v.clipped(foot)...)
}

// split breaks lines into the terminal's rows. cont says which rows the one
// before runs into.
func (v *view) split(lines []string) (rows []string, cont []bool) {
	for _, l := range lines {
		for first := true; first || l != ""; first = false {
			n := fitting(l, max(1, v.w))
			if n == 0 && l != "" {
				_, n = utf8.DecodeRuneInString(l) // wider than the terminal
				if strings.HasPrefix(l[n:], string(emojiStyle)) {
					n += utf8.RuneLen(emojiStyle)
				}
			}
			rows, cont = append(rows, l[:n]), append(cont, !first)
			l = l[n:]
		}
	}
	return rows, cont
}

var helpLines = []string{
	"Keys",
	"",
	"  j, down          down          k, up           up",
	"  gg, Home         first         G, End          last",
	"  Ctrl-D, PageDown half a page down",
	"  Ctrl-U, PageUp   half a page up",
	"  l, Enter         open          h, Esc          back",
	"  /                find in what is listed",
	"  n                next found    N               previous",
	"  r                read again    q, Ctrl-C       quit",
	"  ?                these keys",
	"",
	"Nothing is changed from here. Any key goes back.",
}

// banner says why what is shown may not be how things are.
func (v *view) banner() []string {
	switch {
	case !v.failing.IsZero():
		return []string{
			"  THE STORE HAS NOT ANSWERED SINCE " + v.failing.Format(time.TimeOnly) + ". What follows may be out of date.",
			"  " + printable.Line(v.failure), "  Trying again in " + shortSpan(v.retry) + ".", "",
		}
	case v.gone && v.open != nil:
		return []string{"  This run is no longer in the history.", "  What follows is what was last read.", ""}
	}
	return nil
}

func (v *view) head(title string, read time.Time, every time.Duration) []string {
	right := ""
	if !read.IsZero() {
		right = "as of " + read.Format(time.TimeOnly)
		if every > 0 {
			right += ", every " + shortSpan(every)
		}
	}
	gap := v.w - textWidth(title) - textWidth(right)
	if gap < 2 {
		return []string{title, right, ""}
	}
	return []string{title + strings.Repeat(" ", gap) + right, ""}
}

func (v *view) foot() []string {
	var lines []string
	if v.warning != "" {
		lines = append(lines, "  "+printable.Line(v.warning))
	}
	switch {
	case v.typing:
		return append(lines, "/"+printable.Line(v.query)+"_")
	case v.note != "":
		lines = append(lines, "  "+v.note)
	}
	if v.open != nil {
		return append(lines, "  j/k scroll  h/Esc back  / find  r read  ? keys  q quit")
	}
	return append(lines, "  j/k choose  l/Enter open  / find  r read  ? keys  q quit")
}

// what is the column that says what is happening.
func (v *view) what(w watched, now time.Time) string {
	text := w.now.text(now)
	switch {
	case text == "":
		text = w.r.resultText() + w.r.recoveryText() + w.r.revertText()
	case w.now.state == nowRunning && w.now.num > 0:
		text = fmt.Sprintf("running: %s (step %d of %d), %s", w.now.step, w.now.num, w.now.of, timeText(max(now.Sub(w.now.since), 0).Seconds()))
	case w.now.state == nowWaiting && !w.now.unseen:
		text = "waiting for " + dash(w.now.who)
	}
	if !v.failing.IsZero() && w.now.state != "" {
		text = "was " + text
	}
	return printable.Line(text)
}

func (v *view) listLines(now time.Time, room int) []string {
	if v.listed.IsZero() {
		return []string{"  Reading the history..."}
	}
	if len(v.runs) == 0 {
		if v.filtered {
			return []string{"  No runs match.", "", "  They appear here when someone starts one that does."}
		}
		return []string{"  No runs yet.", "", "  They appear here when someone starts an action."}
	}
	prefix := commonPrefix(v.runs)
	action := func(r *runInfo) string {
		return printable.Line(strings.TrimPrefix(r.Action, prefix))
	}
	aw, tw := len("ACTION"), len("TARGET")
	for _, w := range v.runs {
		aw = max(aw, textWidth(action(w.r)))
		tw = max(tw, textWidth(printable.Line(dash(w.r.Target))))
	}
	// The started column is 7 wide, the run's ID 8, and two spaces are
	// between columns, after the selection's two. The rest says what is happening.
	whatWidth := v.w - 2 - 7 - 2 - aw - 2 - tw - 2 - 2 - 8
	narrow := v.w < 70 || whatWidth < 22
	var tail []string
	if prefix != "" {
		tail = []string{"", "  Actions are under " + `"` + printable.Line(strings.TrimSpace(prefix)) + `"` + "."}
	}
	per := 1
	var lines []string
	if narrow {
		per = 2
	} else {
		lines = append(lines, "  "+pad("STARTED", 7)+"  "+pad("ACTION", aw)+"  "+pad("TARGET", tw)+"  "+pad("WHAT IS HAPPENING", whatWidth)+"  RUN")
	}
	shown := max(1, (room-len(lines)-len(tail))/per)
	v.rows = shown
	v.top = max(min(v.top, v.at), v.at-shown+1)
	v.top = max(0, min(v.top, len(v.runs)-shown))
	for i := v.top; i < min(v.top+shown, len(v.runs)); i++ {
		w := v.runs[i]
		mark := "  "
		if i == v.at {
			mark = "> "
		}
		started := w.r.Started.Local().Format("15:04")
		if w.r.Started.Local().Format(time.DateOnly) != now.Local().Format(time.DateOnly) {
			started = w.r.Started.Local().Format("Jan 02")
		}
		id := printable.Line(short(w.r.ID))
		if narrow {
			first := mark + started + " " + action(w.r) + " " + printable.Line(dash(w.r.Target))
			lines = append(lines, fit(pad(first, v.w-10), v.w-10)+"  "+id, fit("        "+v.what(w, now), v.w))
			continue
		}
		lines = append(lines, mark+pad(started, 7)+"  "+pad(action(w.r), aw)+"  "+pad(printable.Line(dash(w.r.Target)), tw)+"  "+pad(fit(v.what(w, now), whatWidth), whatWidth)+"  "+id)
	}
	return v.clipped(append(lines, tail...))
}

// runLines is the opened run: the lines that scroll, and the head above them.
func (v *view) runLines(now time.Time) (body, head []string) {
	w := *v.open
	r := w.r
	title := printable.Line(r.Action)
	if r.Target != "" {
		title += " on " + printable.Line(r.Target)
	}
	every := v.every
	if ranThrough(r.Result) {
		every = 0 // it isn't read again
	}
	head = v.head(title, v.read, every)
	head = head[:len(head)-1] // the run's lines follow at once
	info := "run " + printable.Line(short(r.ID)) + "   started " + r.Started.Local().Format(time.TimeOnly)
	if r.User != "" {
		info += " by " + printable.Line(r.User)
	}
	v.joins = map[int]string{}
	wrapped := func(indent, text string, n int) {
		lines, seps := wrap(text, n)
		for i, l := range lines {
			if i > 0 {
				v.joins[len(body)] = seps[i]
			}
			body = append(body, indent+l)
		}
	}
	// Long values go at the end, after what there is to do.
	var values string
	if len(r.Params) > 0 {
		all := printable.Line(Values(r.Params).String())
		if textWidth(info)+3+textWidth(all) <= 2*v.w {
			info += "   " + all
		} else {
			info += "   values at the end"
			values = all
		}
	}
	wrapped("", info, v.w)
	body = append(body, "")

	var headline string
	switch text := w.now.text(now); {
	case text != "":
		headline = text
		if state, rest, ok := strings.Cut(text, " "); ok {
			headline = strings.ToUpper(strings.TrimRight(state, ":,")) + " " + rest
		}
	default:
		result, rest, _ := strings.Cut(r.resultText()+r.recoveryText()+r.revertText(), " ")
		headline = strings.TrimSpace(strings.ToUpper(result) + " " + rest)
		if !ranThrough(r.Result) && r.Error != "" {
			headline += ": " + r.Error
		}
	}
	wrapped("  ", printable.Line(headline), v.w-2)
	if took := r.tookWords(w.now.held); took != "" {
		wrapped("  ", "took "+took, v.w-2)
	}
	body = append(body, "")
	body = append(body, v.stepRows(w, now)...)

	// A command is one line, however long, so that it can be copied. It can be
	// longer than the screen: then say what to do about it.
	room := v.h - len(head) - len(v.banner()) - len(v.foot())
	command := func(label, cmd string) {
		body = append(body, "")
		wrapped("", label, v.w)
		if rows, _ := v.split([]string{"  " + cmd}); len(rows) > room {
			wrapped("", "Longer than this screen. Make the window bigger to copy it.", v.w)
		}
		body = append(body, "", "  "+cmd)
	}
	switch {
	case w.now.state == nowWaiting:
		answer := func(verb string) string {
			return v.base + " runs " + verb + " " + shellQuote(short(r.ID)) + " " + shellQuote(w.now.step)
		}
		ask, goOn := "They type, in their own terminal:", "After their answer, continue it with:"
		if w.now.unseen {
			ask, goOn = "If they haven't answered, they type, in their own terminal:", "To go on:"
		}
		command(ask, answer("confirm"))
		command("To say no instead:", answer("decline")+` --reason "why"`)
		if w.now.over && w.resume != "" {
			command(goOn, w.resume)
		}
	case w.resume != "" && w.now.state != nowRunning:
		command("To continue it:", w.resume)
	}
	if values != "" {
		body = append(body, "", "Values:", "")
		wrapped("  ", values, v.w-2)
	}
	return body, head
}

func (v *view) stepRows(w watched, now time.Time) []string {
	last := map[string]auditLine{}
	var order []string
	for _, l := range w.r.Lines {
		if !stepLine(l) {
			continue
		}
		if _, ok := last[l.Step]; !ok {
			order = append(order, l.Step)
		}
		last[l.Step] = l
	}
	names := order
	if w.steps != nil {
		names = nil
		for _, s := range w.steps {
			names = append(names, s.Name())
		}
	} else if w.now.step != "" && !slices.Contains(names, w.now.step) {
		names = append(names, w.now.step)
	}
	times := map[string]time.Duration{} // of the steps that have one
	for i, d := range lineTimes(w.r.Lines) {
		if d != noTime {
			times[w.r.Lines[i].Step] += d
		}
	}
	sw := len("STEP")
	for _, n := range names {
		sw = max(sw, textWidth(printable.Line(n)))
	}
	sw = min(sw, max(8, v.w-2-2-8-2-8-2-14))
	row := func(mark, step, at, took, result string) string {
		return fit(mark+pad(fit(step, sw), sw)+"  "+pad(at, 8)+"  "+pad(took, 8)+"  "+result, v.w)
	}
	rows := []string{row("  ", "STEP", "AT", "TOOK", "RESULT")}
	for _, name := range names {
		l, ran := last[name]
		mark, at, took, result := "  ", "", "", "not started"
		if ran {
			at, result = l.Time.Local().Format(time.TimeOnly), l.Result
			if d, ok := times[name]; ok && engine.FinalResult(engine.Result(l.Result)) {
				took = timeText(d.Seconds())
			}
			if l.ConfirmedBy != "" {
				result += " (" + l.ConfirmedBy + ")"
			}
			if l.Result == string(engine.Failed) {
				mark = "> "
			}
		}
		if name == w.now.step {
			mark, at = "> ", w.now.since.Local().Format(time.TimeOnly)
			took = timeText(max(now.Sub(w.now.since), 0).Seconds())
			switch w.now.state {
			case nowRunning:
				result = "running"
			case nowWaiting:
				result = "waiting"
			default:
				at, took, result = "", "", "unfinished"
			}
		}
		rows = append(rows, row(mark, printable.Line(name), at, took, printable.Line(result)))
	}
	return rows
}

// clipped cuts each line to the terminal's width.
func (v *view) clipped(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = fit(l, v.w)
	}
	return out
}

// commonPrefix is the words that begin every run's action, with the space
// after them, and never the whole of one.
func commonPrefix(runs []watched) string {
	words := strings.Fields(runs[0].r.Action)
	n := len(words) - 1
	for _, w := range runs[1:] {
		f := strings.Fields(w.r.Action)
		n = min(n, len(f)-1)
		for i := range max(0, n) {
			if f[i] != words[i] {
				n = i
				break
			}
		}
	}
	if n <= 0 {
		return ""
	}
	return strings.Join(words[:n], " ") + " "
}

// runeWidth is the columns a terminal gives r.
func runeWidth(r rune) int {
	if unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf) {
		return 0
	}
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	}
	return 1
}

// emojiStyle, U+FE0F, shows the character before it as an emoji, two columns
// wide.
const emojiStyle = '\ufe0f'

// widthAfter is the columns r adds behind a character that takes before:
// emojiStyle adds what that one lacks of two.
func widthAfter(r rune, before int) int {
	if r == emojiStyle && before == 1 {
		return 1
	}
	return runeWidth(r)
}

func textWidth(s string) int {
	n, before := 0, 0
	for _, r := range s {
		n += widthAfter(r, before)
		before = runeWidth(r)
	}
	return n
}

// fitting is how many bytes of s fit in n columns, never ending between a
// character and its emojiStyle.
func fitting(s string, n int) int {
	used, before, last := 0, 0, 0
	for i, r := range s {
		if used += widthAfter(r, before); used > n {
			if r == emojiStyle {
				return last
			}
			return i
		}
		before, last = runeWidth(r), i
	}
	return len(s)
}

// fit is s cut to n columns, with ... where it was cut.
func fit(s string, n int) string {
	if textWidth(s) <= n {
		return s
	}
	return s[:fitting(s, n-3)] + "..."[:max(0, min(3, n))]
}

func pad(s string, n int) string { return s + strings.Repeat(" ", max(0, n-textWidth(s))) }

// wrap breaks s into lines of at most n columns, at spaces where it can. seps[i]
// is what was between lines[i-1] and lines[i].
func wrap(s string, n int) (lines, seps []string) {
	n = max(n, 10)
	sep := ""
	for textWidth(s) > n {
		at := fitting(s, n)
		if space := strings.LastIndexByte(s[:at], ' '); space > 0 {
			at = space
		}
		lines, seps = append(lines, s[:at]), append(seps, sep)
		sep = ""
		if s[at] == ' ' {
			sep = " "
		}
		s = strings.TrimLeft(s[at:], " ")
	}
	return append(lines, s), append(seps, sep)
}

// shortSpan is a length of time in whole seconds, as 10s, 2m, 1h30m or 3d.
func shortSpan(d time.Duration) string {
	const day = 24 * time.Hour
	switch {
	case d >= day && d%day == 0:
		return fmt.Sprintf("%dd", d/day)
	case d >= time.Hour:
		s := d.Round(time.Second).String() // as 1h0m0s
		if rest, ok := strings.CutSuffix(s, "m0s"); ok {
			s = rest + "m"
		}
		if rest, ok := strings.CutSuffix(s, "h0m"); ok {
			s = rest + "h"
		}
		return s
	}
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds()))
}
