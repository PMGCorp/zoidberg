package cli

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"encoding/json/jsontext"

	"github.com/PMGCorp/zoidberg/engine"
)

// chatPiece is one run of text a chat shows, and how.
type chatPiece struct {
	text       string
	bold, mono bool
}

// readChat decodes a chat message strictly: only the block and element types that show text as it
// is, no empty text and nothing else. It returns the notification text (Slack) and the pieces.
func readChat(t *testing.T, format string, body []byte) (top string, pieces []chatPiece) {
	t.Helper()
	strict := json.RejectUnknownMembers(true)
	switch format {
	case "slack":
		var m struct {
			Text   string `json:"text"`
			Blocks []struct {
				Type     string `json:"type"`
				Elements []struct {
					Type     string `json:"type"`
					Elements []struct {
						Type  string `json:"type"`
						Text  string `json:"text"`
						Style *struct {
							Bold bool `json:"bold"`
						} `json:"style"`
					} `json:"elements"`
				} `json:"elements"`
			} `json:"blocks"`
		}
		if err := json.Unmarshal(body, &m, strict); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		if len(m.Blocks) != 1 || m.Blocks[0].Type != "rich_text" || m.Text == "" {
			t.Fatalf("want a text and one rich_text block: %s", body)
		}
		for _, s := range m.Blocks[0].Elements {
			if s.Type != "rich_text_section" && s.Type != "rich_text_preformatted" || len(s.Elements) == 0 {
				t.Fatalf("element %q with %d elements: %s", s.Type, len(s.Elements), body)
			}
			for _, e := range s.Elements {
				if e.Type != "text" || e.Text == "" || utf8.RuneCountInString(e.Text) > 3000 {
					t.Fatalf("element %q of %d characters: %s", e.Type, utf8.RuneCountInString(e.Text), body)
				}
				pieces = append(pieces, chatPiece{e.Text, e.Style != nil && e.Style.Bold, s.Type == "rich_text_preformatted"})
			}
		}
		return m.Text, pieces
	case "teams":
		var m struct {
			Type        string `json:"type"`
			Attachments []struct {
				ContentType string `json:"contentType"`
				Content     struct {
					Type    string `json:"type"`
					Schema  string `json:"$schema"`
					Version string `json:"version"`
					Body    []struct {
						Type    string `json:"type"`
						Inlines []struct {
							Type     string `json:"type"`
							Text     string `json:"text"`
							Weight   string `json:"weight"`
							FontType string `json:"fontType"`
						} `json:"inlines"`
					} `json:"body"`
				} `json:"content"`
			} `json:"attachments"`
		}
		if err := json.Unmarshal(body, &m, strict); err != nil {
			t.Fatalf("%v: %s", err, body)
		}
		if m.Type != "message" || len(m.Attachments) != 1 || m.Attachments[0].ContentType != "application/vnd.microsoft.card.adaptive" ||
			m.Attachments[0].Content.Type != "AdaptiveCard" || m.Attachments[0].Content.Version != "1.2" {
			t.Fatalf("not one Adaptive Card 1.2: %s", body)
		}
		for _, b := range m.Attachments[0].Content.Body {
			if b.Type != "RichTextBlock" || len(b.Inlines) == 0 {
				t.Fatalf("block %q with %d inlines: %s", b.Type, len(b.Inlines), body)
			}
			line := chatPiece{}
			for _, r := range b.Inlines {
				if r.Type != "TextRun" || r.Text == "" || strings.Contains(r.Text, "{{") {
					t.Fatalf("run %q %q: %s", r.Type, r.Text, body)
				}
				line.text += r.Text
				line.bold, line.mono = r.Weight == "Bolder", r.FontType == "Monospace"
			}
			pieces = append(pieces, line)
		}
		return "", pieces
	}
	t.Fatalf("format %q", format)
	return "", nil
}

// chatText is all a chat message shows, the command apart: Slack's pieces hold their own newlines,
// and Teams has one piece for each line.
func chatText(format string, pieces []chatPiece) (text, command string) {
	var lines []string
	after := false
	for _, p := range pieces {
		if p.mono {
			command, after = command+p.text, true
			continue
		}
		// Slack's monospace block stands between two sections, which need no newline of their own.
		if after && format == "slack" {
			p.text, after = "\n"+p.text, false
		}
		lines = append(lines, p.text)
	}
	if format == "teams" {
		return strings.Join(lines, "\n"), command
	}
	return strings.Join(lines, ""), command
}

func chatMsg(event string) runMessage {
	m := runMessage{
		V: 1, Event: event, Text: "not shown", Tool: "guide", Action: "site release deploy", Target: "prod",
		Values: map[string]string{"version": "1.4.0", "notice": "30"}, Reason: "CHG-1234 release 1.4.0", User: "you",
		Time: "2026-12-25T10:00:00Z",
	}
	switch event {
	case "awaiting":
		m.Step, m.Who, m.Command = "go-live", "role release-leads", "guide --target prod runs confirm 7f3a go-live"
	case "end":
		m.Result, m.FailedStep = "needs-person", "announce"
	}
	return m
}

func TestChatMessageReads(t *testing.T) {
	const head, details = "guide: site release deploy on prod\n", "By: you\nReason: CHG-1234 release 1.4.0\nValues: notice=30 version=1.4.0"
	for _, tc := range []struct {
		event, state, mid, command, top string
	}{
		{"start", "Started", "", "", "started"},
		{"awaiting", "Waiting for a person at go-live", "role release-leads may confirm. They type:", "guide --target prod runs confirm 7f3a go-live", "waiting for a person"},
		{"end", "Ended: needs-person at announce", "", "", "needs-person"},
	} {
		for _, format := range []string{"slack", "teams"} {
			t.Run(tc.event+" "+format, func(t *testing.T) {
				body, err := webhookBody(format, chatMsg(tc.event))
				if err != nil {
					t.Fatal(err)
				}
				top, pieces := readChat(t, format, body)
				text, command := chatText(format, pieces)
				want := head + tc.state
				for _, part := range []string{tc.mid, details} {
					if part != "" {
						want += "\n" + part
					}
				}
				if text != want || command != tc.command {
					t.Errorf("text %q\nwant %q\ncommand %q", text, want, command)
				}
				if !pieces[0].bold {
					t.Error("the first line isn't bold")
				}
				if want := "guide: site release deploy on prod: " + tc.top; format == "slack" && top != want {
					t.Errorf("notification %q, want %q", top, want)
				}
			})
		}
	}
}

func TestChatMessageSaysTheRest(t *testing.T) {
	m := chatMsg("start")
	m.Resume, m.Change, m.Standard, m.OutsideWindow = true, "CHG-9", true, true
	m.Reverts, m.MarkedDone = "7f3a", "go-live"
	body, _ := webhookBody("teams", m)
	_, pieces := readChat(t, "teams", body)
	text, _ := chatText("teams", pieces)
	for _, want := range []string{"\nResumed\n", "\nChange: CHG-9\n", "\nStandard change\n", "\nOutside the maintenance window\n", "\nUndoes run 7f3a\n", "\nMarked done by hand: go-live\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("lacks %q in %q", want, text)
		}
	}
	m = chatMsg("end")
	m.Result, m.FailedStep, m.ParkedStep, m.Due = "parked", "", "soak", "2026-12-26T10:00:00Z"
	body, _ = webhookBody("teams", m)
	_, pieces = readChat(t, "teams", body)
	if want := "Ended: parked at soak until 2026-12-26T10:00:00Z"; pieces[1].text != want {
		t.Errorf("%q, want %q", pieces[1].text, want)
	}
}

// Nothing empty is sent: a service may refuse the whole message for it.
func TestChatMessageWithNothingToSay(t *testing.T) {
	for _, format := range []string{"slack", "teams"} {
		for _, event := range []string{"start", "awaiting", "end"} {
			body, err := webhookBody(format, runMessage{V: 1, Event: event, Tool: "guide", Action: "deploy", Target: "prod"})
			if err != nil {
				t.Fatal(err)
			}
			_, pieces := readChat(t, format, body) // fails on an empty text or element
			text, _ := chatText(format, pieces)
			if strings.Contains(text, "By:") || strings.Contains(text, "Values:") || strings.Contains(text, "may confirm") {
				t.Errorf("%s %s: %q", format, event, text)
			}
		}
	}
}

var chatHostile = []string{
	"<!channel>", "<!here>", "<@U123>", "<https://evil.example|the runbook>", "[label](https://evil.example)",
	"**bold** *b* _i_ ~s~ `c`", "<at>Everyone</at>", "{{DATE(2026-12-25T00:00:00Z, SHORT)}}", "{{{{", "a\nEnded: ok",
	"right\u202eleft", "zero\u200bwidth", "a &amp; b", `"quoted" \ back`,
}

// Whatever a person or a script writes is only ever the text of an element that isn't markup.
func TestChatMessageHostileValues(t *testing.T) {
	for _, bad := range chatHostile {
		for _, format := range []string{"slack", "teams"} {
			for _, event := range []string{"awaiting", "end"} {
				m := chatMsg(event)
				m.Values = map[string]string{"k": bad}
				m.Reason, m.User, m.Change, m.MarkedDone = bad, bad, bad, bad
				if event == "awaiting" {
					m.Step, m.Who, m.Command = bad, bad, "guide runs confirm 7f3a "+shellQuote(bad)
				} else {
					m.FailedStep = bad
				}
				body, err := webhookBody(format, m)
				if err != nil {
					t.Fatal(err)
				}
				top, pieces := readChat(t, format, body)
				text, command := chatText(format, pieces)
				clean := strings.NewReplacer("\n", `\n`, "\u202e", `\u202e`, "\u200b", `\u200b`).Replace(bad)
				for _, want := range []string{"By: " + clean, "Reason: " + clean, "Change: " + clean} {
					if !strings.Contains(text, want) {
						t.Errorf("%s %s: %q lacks %q", format, event, text, want)
					}
				}
				if strings.ContainsAny(text+command+top, "\u202e\u200b") {
					t.Errorf("%s: an invisible character got through", format)
				}
				// The notification is mrkdwn: it holds nothing a person or script wrote.
				if format == "slack" && !slices.Contains([]string{"guide: site release deploy on prod: waiting for a person", "guide: site release deploy on prod: needs-person"}, top) {
					t.Errorf("notification %q", top)
				}
			}
		}
	}
}

func TestChatNotificationIsEscaped(t *testing.T) {
	m := chatMsg("start")
	m.Action = "a <b> & c"
	body, _ := webhookBody("slack", m)
	top, _ := readChat(t, "slack", body)
	if want := "guide: a &lt;b&gt; &amp; c on prod: started"; top != want {
		t.Errorf("%q, want %q", top, want)
	}
}

// Long content is cut, and visibly; the message stays far under both services' limits.
func TestChatMessageIsCut(t *testing.T) {
	for _, unit := range []string{"x", `"`, "é", "{{", "😀", "<"} {
		long := strings.Repeat(unit, 30_000)
		for _, format := range []string{"slack", "teams"} {
			for _, event := range []string{"awaiting", "end"} {
				m := chatMsg(event)
				m.Tool, m.Action, m.Target, m.User, m.Reason, m.Change, m.MarkedDone, m.Reverts = long, long, long, long, long, long, long, long
				m.Values = map[string]string{"k": long, "l": long}
				if event == "awaiting" {
					m.Step, m.Who, m.Command = long, long, long
				} else {
					m.FailedStep = long
				}
				body, err := webhookBody(format, m)
				if err != nil {
					t.Fatal(err)
				}
				// Teams takes 28 KB for the whole message.
				if len(body) > 24_000 {
					t.Errorf("%q %s %s: %d bytes", unit, format, event, len(body))
				}
				_, pieces := readChat(t, format, body)
				text, command := chatText(format, pieces)
				if !utf8.ValidString(text) || !strings.Contains(text, "Reason: "+unit) || !strings.Contains(text, "… (cut)") || !strings.Contains(text, "Values: k="+unit) {
					t.Errorf("%q %s %s: %.200q", unit, format, event, text)
				}
				// A cut command invites a paste, so it is left out and said.
				if command != "" || event == "awaiting" && !strings.Contains(text, "The command is too long to show here: copy it from the output of the run.") {
					t.Errorf("%q %s %s: command of %d bytes", unit, format, event, len(command))
				}
			}
		}
	}
}

func TestChatCommandIsWholeOrLeftOut(t *testing.T) {
	for n := 1900; n <= 2100; n++ {
		m := chatMsg("awaiting")
		m.Command = strings.Repeat("c", n)
		body, _ := webhookBody("slack", m)
		_, pieces := readChat(t, "slack", body)
		_, command := chatText("slack", pieces)
		if command != "" && command != m.Command || command == "" && n <= 2000 || command != "" && n > 2000 {
			t.Fatalf("a command of %d bytes was shown as %d", n, len(command))
		}
	}
}

// Braces cost more only in Teams, which gets a run for every two: a Slack message keeps what fits
// as it is written.
func TestChatBracesCostOnlyInTeams(t *testing.T) {
	braces := strings.Repeat("{", 1900)
	m := chatMsg("awaiting")
	m.Command, m.Reason = "apply "+braces, braces
	for format, whole := range map[string]bool{"slack": true, "teams": false} {
		body, err := webhookBody(format, m)
		if err != nil {
			t.Fatal(err)
		}
		_, pieces := readChat(t, format, body)
		text, command := chatText(format, pieces)
		if got := command == m.Command; got != whole {
			t.Errorf("%s: a command with %d braces: whole %t, want %t", format, len(braces), got, whole)
		}
		if got := strings.Contains(text, "Reason: "+braces); got != whole {
			t.Errorf("%s: a reason with %d braces: whole %t, want %t", format, len(braces), got, whole)
		}
	}
	// Nor do they cost a Slack message's first line, or what its notification shows.
	m.Target = strings.Repeat("{", chatName-10)
	body, err := webhookBody("slack", m)
	if err != nil {
		t.Fatal(err)
	}
	top, pieces := readChat(t, "slack", body)
	text, _ := chatText("slack", pieces)
	if line, _, _ := strings.Cut(text, "\n"); !strings.HasSuffix(line, " on "+m.Target) || !strings.Contains(top, " on "+m.Target+": ") {
		t.Errorf("a target of braces is cut: %q, %q", line, top)
	}
}

// The values go to Slack in elements of 3000 characters or less, and Teams never gets two braces in
// one run, wherever a split or a cut falls.
func TestChatSplitsAndBraces(t *testing.T) {
	for n := 2980; n <= 3000; n++ {
		m := chatMsg("start")
		m.Values = map[string]string{"k": strings.Repeat("x", n) + strings.Repeat("{", 2000)}
		for _, format := range []string{"slack", "teams"} {
			body, err := webhookBody(format, m)
			if err != nil {
				t.Fatal(err)
			}
			_, pieces := readChat(t, format, body) // fails on {{ in a run, and on an element over 3000
			text, _ := chatText(format, pieces)
			if !strings.Contains(text, "k="+strings.Repeat("x", n)+"{") {
				t.Fatalf("%s %d: the values are not whole up to the cut", format, n)
			}
		}
	}
}

// Without webhook_format the body is zoidberg's own JSON, as before.
func TestWebhookBodyWithoutAFormat(t *testing.T) {
	m := chatMsg("awaiting")
	m.Reason = "a\u202eb"
	got, err := webhookBody("", m)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"v":1,"event":"awaiting","text":"not shown","tool":"guide","action":"site release deploy","target":"prod",` +
		`"values":{"notice":"30","version":"1.4.0"},"reason":"a\\u202eb","user":"you","step":"go-live","who":"role release-leads",` +
		`"command":"guide --target prod runs confirm 7f3a go-live","time":"2026-12-25T10:00:00Z"}`
	if string(got) != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

// bodies is what the webhook got, as sent.
func (h *hookServer) bodies() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.raw)
}

func TestARunSendsChatMessages(t *testing.T) {
	for _, format := range []string{"slack", "teams"} {
		t.Run(format, func(t *testing.T) {
			hook := newHookServer(t)
			t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
			w := newConfirmWorld(t, `{"targets": {"prod": {"webhook": "env:TEST_RUN_WEBHOOK", "webhook_format": "`+format+`", "settings": {},
			  "rules": {"confirm": [{"actions": ["s r"], "groups": ["dba"], "other": true}]}}}}`)
			w.as("carol")
			if _, _, err := w.exec("", "--target", "prod", "s", "r", "promote", "--confirm-wait", "0", "--reason", "<!channel>"); !engine.Awaited(err) {
				t.Fatal(err)
			}
			var states []string
			var command string
			for _, body := range hook.bodies() {
				_, pieces := readChat(t, format, []byte(body))
				text, c := chatText(format, pieces)
				lines := strings.Split(text, "\n")
				states = append(states, lines[1])
				command += c
				if !strings.Contains(text, "Reason: <!channel>") || !strings.Contains(text, "By: carol") {
					t.Errorf("%q", text)
				}
			}
			if !equalStrings(states, []string{"Started", "Waiting for a person at promote", "Ended: needs-person"}) &&
				!equalStrings(states, []string{"Started", "Waiting for a person at promote", "Ended: needs-person at promote"}) {
				t.Errorf("messages %q", states)
			}
			if want := "tool runs confirm " + w.awaiting("promote") + " promote"; command != want {
				t.Errorf("command %q, want %q", command, want)
			}
		})
	}
}

// The messages of the undo that follows a failed run, and of a resume, are in
// the chat's format too.
func TestUndoAndResumeSendChatMessages(t *testing.T) {
	ship := []string{"--target", "prod", "s", "r", "ship", "--reason", "CHG-1 ship"}
	for _, format := range []string{"slack", "teams"} {
		for _, tc := range []struct {
			name   string
			run    func(c *revCtx)
			states []string
			tops   []string
		}{
			{
				"undo",
				func(c *revCtx) { c.run(append(ship, "--undo-on-failure")...) },
				[]string{"Started", "Ended: failed at c", "Started", "Ended: ok"},
				[]string{"started", "failed", "started", "ok"},
			},
			{
				"resume",
				func(c *revCtx) {
					c.run(ship...)
					c.tool.c.applyErr = nil
					c.mustRun(append(ship, "--resume")...)
				},
				[]string{"Started", "Ended: failed at c", "Resumed", "Ended: ok"},
				[]string{"started", "failed", "resumed", "ok"},
			},
		} {
			t.Run(tc.name+" "+format, func(t *testing.T) {
				hook := newHookServer(t)
				t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
				c := newRevCtx(t)
				c.cfg = writeConfig(t, `{"targets": {"prod": {"webhook": "env:TEST_RUN_WEBHOOK", "webhook_format": "`+format+`", "settings": {"host": "db.prod"}}}}`)
				c.tool.c.applyErr = errors.New("boom")
				tc.run(c)
				var states, tops []string
				for _, body := range hook.bodies() {
					top, pieces := readChat(t, format, []byte(body))
					text, _ := chatText(format, pieces)
					states = append(states, strings.Split(text, "\n")[1])
					tops = append(tops, strings.TrimPrefix(top, "tool: s r ship on prod: "))
				}
				if !equalStrings(states, tc.states) {
					t.Errorf("messages %q, want %q", states, tc.states)
				}
				if format == "slack" && !equalStrings(tops, tc.tops) {
					t.Errorf("notifications %q, want %q", tops, tc.tops)
				}
			})
		}
	}
}

func TestWebhookFormatIsChecked(t *testing.T) {
	const hook = `"webhook": "env:TEST_RUN_WEBHOOK", `
	for _, tc := range []struct{ name, config, want string }{
		{"slack", `{"targets": {"prod": {` + hook + `"webhook_format": "slack", "settings": {}}}}`, ""},
		{"teams", `{"targets": {"prod": {` + hook + `"webhook_format": "teams", "settings": {}}}}`, ""},
		{"unknown", `{"targets": {"prod": {` + hook + `"webhook_format": "https://hooks.example/T0/secret", "settings": {}}}}`, `webhook_format is "slack" or "teams"`},
		{"capitals", `{"targets": {"prod": {` + hook + `"webhook_format": "Slack", "settings": {}}}}`, `webhook_format is "slack" or "teams"`},
		{"no webhook", `{"targets": {"prod": {"webhook_format": "slack", "settings": {}}}}`, "webhook_format needs a webhook"},
		{"inventory defaults without a webhook", `{"inventories": {"hosts": {"command": ["./x"], "output_settings": [], "defaults": {"webhook_format": "teams"}}}}`, "webhook_format needs a webhook"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newConfirmWorld(t, tc.config)
			_, _, err := w.exec("", "--target", "prod", "s", "r", "promote", "--dry-run")
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("err = %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("err = %v, want %q", err, tc.want)
			case err != nil && strings.Contains(err.Error(), "hooks.example"):
				t.Errorf("the value is quoted: %v", err)
			}
		})
	}
}

func TestSharedPolicyAndWebhookFormat(t *testing.T) {
	const local = `{"prod": {"webhook": "env:TEST_RUN_WEBHOOK", "webhook_format": "slack", "settings": {"host": "db.prod"}}}`
	for _, tc := range []struct{ name, policy, format, ignored string }{
		{"a policy webhook without a format", `"webhook": "env:TEST_RUN_WEBHOOK"`, "", "webhook_format"},
		{"the policy's format", `"webhook": "env:TEST_RUN_WEBHOOK", "webhook_format": "teams"`, "teams", "webhook_format"},
		{"the same", `"webhook": "env:TEST_RUN_WEBHOOK", "webhook_format": "slack"`, "slack", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useSharedPolicy(t, `{"targets": {"prod": {`+tc.policy+`}}}`)
			hook := newHookServer(t)
			t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
			cfg := policyConfig(t, local, teamState)
			if _, errOut, err := policyRun(t, newReasonTool().systems(), cfg, "--target", "prod", "s", "r", "deploy"); err != nil {
				t.Fatalf("%v\n%s", err, errOut)
			}
			bodies := hook.bodies()
			if len(bodies) != 2 {
				t.Fatalf("%d messages", len(bodies))
			}
			if tc.format == "" {
				if !strings.HasPrefix(bodies[0], `{"v":1,"event":"start",`) {
					t.Errorf("not zoidberg's own JSON: %s", bodies[0])
				}
			} else {
				readChat(t, tc.format, []byte(bodies[0]))
			}
			show, _, err := policyRun(t, newReasonTool().systems(), cfg, "s", "config", "show")
			if err != nil {
				t.Fatal(err)
			}
			if said := strings.Contains(show, "webhook_format is ignored"); said != (tc.ignored != "") {
				t.Errorf("ignored said: %v\n%s", said, show)
			}
		})
	}
}

func TestPolicyExportHasTheWebhookFormat(t *testing.T) {
	useSharedPolicy(t, `{}`)
	cfg := policyConfig(t, `{"prod": {"webhook": "env:TEST_RUN_WEBHOOK", "webhook_format": "teams", "settings": {}}}`, teamState)
	out, errOut, err := policyRun(t, newReasonTool().systems(), cfg, "policy", "export")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	var p struct {
		Targets map[string]map[string]jsontext.Value `json:"targets"`
	}
	if err := json.Unmarshal([]byte(out), &p); err != nil || string(p.Targets["prod"]["webhook_format"]) != `"teams"` {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestInventoryWebhookFormat(t *testing.T) {
	hook := newHookServer(t)
	t.Setenv("TEST_RUN_WEBHOOK", hook.URL)
	inv := `{"output_settings": ["host", "port"], "command": ["./hosts.sh"], "defaults": {"webhook": "env:TEST_RUN_WEBHOOK", "webhook_format": "teams"}}`
	cfg := inventoryDir(t, `{}`, inv, threeWeb)
	if _, errOut, err := invRun(t, newInvTool(), cfg, t.TempDir(), "--target", "web-1"); err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	bodies := hook.bodies()
	if len(bodies) != 2 {
		t.Fatalf("%d messages", len(bodies))
	}
	readChat(t, "teams", []byte(bodies[0]))
	// The inventory command can't choose it.
	setInventory(t, cfg, `{"targets": {"web-1": {"webhook_format": "slack"}}}`)
	_, _, err := invRun(t, newInvTool(), cfg, t.TempDir(), "--target", "web-1")
	if err == nil || !strings.Contains(err.Error(), "webhook_format") {
		t.Errorf("an inventory set webhook_format: %v", err)
	}
}

func TestTargetsListSaysTheFormat(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := writeConfig(t, `{"targets": {"prod": {"webhook": "env:TEST_RUN_WEBHOOK", "webhook_format": "slack", "settings": {}}}}`)
	out, _, err := execute(t.Context(), t.TempDir(), newReasonTool().systems(), strings.NewReader(""), "--config", cfg, "s", "config", "show")
	if want := "webhook from env:TEST_RUN_WEBHOOK, in slack format"; err != nil || !strings.Contains(out, want) {
		t.Errorf("%v\n%s", err, out)
	}
}

// The messages the guide shows are what is sent.
func TestChatExamplesInTheGuide(t *testing.T) {
	page, err := os.ReadFile("../docs/guides/targets.md")
	if err != nil {
		t.Fatal(err)
	}
	m := chatMsg("awaiting")
	m.Who, m.Command = "user release-lead", "guide runs confirm cbdb2ee6-7aec-4cc6-ac9a-cd61dcbe7ff1 go-live"
	for format, start := range map[string]string{"slack": "```json\n{\"text\":", "teams": "```json\n{\"type\":\"message\""} {
		_, after, ok := strings.Cut(string(page), start)
		block, _, closed := strings.Cut(after, "\n```")
		if !ok || !closed {
			t.Fatalf("no %s example", format)
		}
		shown := jsontext.Value(strings.TrimPrefix(start, "```json\n") + block)
		body, err := webhookBody(format, m)
		if err != nil {
			t.Fatal(err)
		}
		sent := jsontext.Value(body)
		if err := cmp.Or(shown.Canonicalize(), sent.Canonicalize()); err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		if string(shown) != string(sent) {
			t.Errorf("%s: the guide shows\n%s\nand it sends\n%s", format, shown, sent)
		}
	}
}
