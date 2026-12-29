package cli

import (
	"cmp"
	"strings"
	"unicode/utf8"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/internal/printable"
)

// The values of a target's webhook_format: the service whose own message the webhook gets, in place
// of zoidberg's JSON.
const (
	formatSlack = "slack"
	formatTeams = "teams"
)

// Each string of a chat message has its own limit, in bytes of its JSON form, so that however long a
// value is, the whole message stays far under what Slack and Teams take: it is never refused for its
// size. Teams takes 28 KB.
const (
	chatName    = 200  // the tool, the action, the target, the user, the run undone
	chatStep    = 500  // a step's name, the change ticket
	chatWho     = 1000 // who may confirm
	chatCommand = 2000 // what they type: longer is left out, never cut
	chatReason  = 2000
	chatValues  = 4000
	// slackText is the longest text one Slack element is given.
	slackText = 3000
	// runCost is about what one more TextRun adds to a Teams message: see splitBraces.
	runCost = 60
	chatCut = "… (cut)"
)

// chatLine is one line of a chat message: the first are bold, and the command is in monospace.
type chatLine struct {
	text       string
	bold, mono bool
}

// webhookBody is what is posted for a message to a webhook of a format: zoidberg's own JSON when
// there is none, else the message Slack or Teams shows.
//
// Whatever a person or a script wrote goes only into an element that the service shows as it is,
// never into markup, so it can't mention anyone, make a link that says something else, or format
// itself: a text element of Slack's rich_text blocks, a TextRun of a Teams RichTextBlock.
func webhookBody(format string, m runMessage) ([]byte, error) {
	switch format {
	case formatSlack:
		return json.Marshal(slackMessage(m), json.Deterministic(true))
	case formatTeams:
		return json.Marshal(teamsMessage(m), json.Deterministic(true))
	}
	return json.Marshal(m.forPeople(), json.Deterministic(true))
}

// chatHead is what a message is about. brace is what clip is given.
func chatHead(m runMessage, brace int) string {
	return clip(m.Tool, chatName, brace) + ": " + clip(m.Action, chatName, brace) + " on " + clip(m.Target, chatName, brace)
}

// chatLines is what a message says, in the order a person wants it: what happened, then what they
// have to type, then the rest, long values last. A line with nothing to say is left out. brace is
// what clip is given.
func chatLines(m runMessage, brace int) []chatLine {
	var state string
	switch m.Event {
	case "start":
		state = "Started"
		if m.Resume {
			state = "Resumed"
		}
	case "awaiting":
		state = "Waiting for a person"
		if m.Step != "" {
			state += " at " + clip(m.Step, chatStep, brace)
		}
	default:
		state = "Ended"
		if m.Result != "" {
			state += ": " + m.Result
		}
		if step := cmp.Or(m.FailedStep, m.ParkedStep); step != "" {
			state += " at " + clip(step, chatStep, brace)
		}
		if m.Due != "" {
			state += " until " + m.Due
		}
	}
	lines := []chatLine{{text: chatHead(m, brace), bold: true}, {text: state, bold: true}}
	add := func(label, value string, limit int) {
		if value != "" {
			lines = append(lines, chatLine{text: label + clip(value, limit, brace)})
		}
	}
	if m.Command != "" {
		who := ""
		if m.Who != "" {
			who = clip(m.Who, chatWho, brace) + " may confirm. "
		}
		// A command that is cut would still be copied and run, so it is whole or not there.
		if command := printable.Line(m.Command); clip(command, chatCommand, brace) == command {
			lines = append(lines, chatLine{text: who + "They type:"}, chatLine{text: command, mono: true})
		} else {
			lines = append(lines, chatLine{text: who + "The command is too long to show here: copy it from the output of the run."})
		}
	} else if m.Who != "" {
		lines = append(lines, chatLine{text: clip(m.Who, chatWho, brace) + " may confirm."})
	}
	add("By: ", m.User, chatName)
	add("Reason: ", m.Reason, chatReason)
	add("Change: ", m.Change, chatStep)
	if m.Standard {
		lines = append(lines, chatLine{text: "Standard change"})
	}
	if m.OutsideWindow {
		lines = append(lines, chatLine{text: "Outside the maintenance window"})
	}
	add("Undoes run ", m.Reverts, chatName)
	add("Marked done by hand: ", m.MarkedDone, chatStep)
	if len(m.Values) > 0 {
		add("Values: ", Values(m.Values).String(), chatValues)
	}
	return lines
}

// clip is s as people are shown it (printable.Line, so an invisible character or a newline is
// written as an escape), cut with a mark when its JSON form is longer than limit bytes. brace is
// what a brace after a brace adds to the message beyond its own byte: runCost in Teams, which gets
// a new run there, and nothing in Slack.
func clip(s string, limit, brace int) string {
	s = printable.Line(s)
	size, end := 0, 0
	var last rune
	for i, r := range s {
		n := utf8.RuneLen(r)
		switch {
		case r == '"' || r == '\\':
			n = 2
		case r == '{' && last == '{':
			n += brace
		}
		size, last = size+n, r
		if size <= limit-len(chatCut)-1 {
			end = i + utf8.RuneLen(r)
		}
		if size > limit {
			return s[:end] + " " + chatCut
		}
	}
	return s
}

type slackStyle struct {
	Bold bool `json:"bold"`
}

type slackElement struct {
	Type  string      `json:"type"`
	Text  string      `json:"text"`
	Style *slackStyle `json:"style,omitempty"`
}

type slackSection struct {
	Type     string         `json:"type"`
	Elements []slackElement `json:"elements"`
}

type slackBlock struct {
	Type     string         `json:"type"`
	Elements []slackSection `json:"elements"`
}

type slackBody struct {
	// Text is what a notification shows, and Slack reads markup in it.
	Text   string       `json:"text"`
	Blocks []slackBlock `json:"blocks"`
}

// slackEscape writes the three characters that Slack's markup starts from.
var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func slackMessage(m runMessage) slackBody {
	// The notification holds nothing a person or a script wrote: only the tool's names, the target
	// and a fixed word or result.
	word := map[string]string{"start": "started", "awaiting": "waiting for a person"}[m.Event]
	if m.Event == "start" && m.Resume {
		word = "resumed"
	}
	top := chatHead(m, 0) + ": " + cmp.Or(word, m.Result, "ended")

	var sections []slackSection
	for _, l := range chatLines(m, 0) {
		kind := "rich_text_section"
		if l.mono {
			kind = "rich_text_preformatted"
		}
		text := l.text
		if n := len(sections); n == 0 || sections[n-1].Type != kind || l.mono {
			sections = append(sections, slackSection{Type: kind})
		} else {
			text = "\n" + text
		}
		var style *slackStyle
		if l.bold {
			style = &slackStyle{Bold: true}
		}
		s := &sections[len(sections)-1]
		for text != "" {
			end := min(len(text), slackText)
			for end < len(text) && !utf8.RuneStart(text[end]) {
				end--
			}
			s.Elements = append(s.Elements, slackElement{Type: "text", Text: text[:end], Style: style})
			text = text[end:]
		}
	}
	return slackBody{Text: slackEscape.Replace(top), Blocks: []slackBlock{{Type: "rich_text", Elements: sections}}}
}

type teamsRun struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Weight   string `json:"weight,omitempty"`
	FontType string `json:"fontType,omitempty"`
}

type teamsBlock struct {
	Type    string     `json:"type"`
	Inlines []teamsRun `json:"inlines"`
}

type teamsCard struct {
	Type    string       `json:"type"`
	Schema  string       `json:"$schema"`
	Version string       `json:"version"`
	Body    []teamsBlock `json:"body"`
}

type teamsAttachment struct {
	ContentType string    `json:"contentType"`
	Content     teamsCard `json:"content"`
}

type teamsBody struct {
	Type        string            `json:"type"`
	Attachments []teamsAttachment `json:"attachments"`
}

func teamsMessage(m runMessage) teamsBody {
	card := teamsCard{Type: "AdaptiveCard", Schema: "http://adaptivecards.io/schemas/adaptive-card.json", Version: "1.2"}
	// One block for each line: what a newline does inside a TextRun isn't documented.
	for _, l := range chatLines(m, runCost) {
		block := teamsBlock{Type: "RichTextBlock"}
		for _, text := range splitBraces(l.text) {
			run := teamsRun{Type: "TextRun", Text: text}
			if l.bold {
				run.Weight = "Bolder"
			}
			if l.mono {
				run.FontType = "Monospace"
			}
			block.Inlines = append(block.Inlines, run)
		}
		card.Body = append(card.Body, block)
	}
	return teamsBody{Type: "message", Attachments: []teamsAttachment{{ContentType: "application/vnd.microsoft.card.adaptive", Content: card}}}
}

// splitBraces splits s between every two opening braces, so no part holds "{{". Teams documents
// {{DATE(...)}} and {{TIME(...)}} for a TextBlock only, and says nothing for a TextRun: this is a
// precaution. The parts read and copy as s does.
func splitBraces(s string) []string {
	var parts []string
	start := 0
	for i := 1; i < len(s); i++ {
		if s[i-1] == '{' && s[i] == '{' {
			parts = append(parts, s[start:i])
			start = i
		}
	}
	return append(parts, s[start:])
}
