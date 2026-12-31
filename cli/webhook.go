package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/httpexec"
	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/internal/redact"
	"github.com/PMGCorp/zoidberg/secret"
)

// webhookTimeout bounds sending one webhook message, so a slow receiver
// delays a run by at most this much at its start and at its end.
var webhookTimeout = 5 * time.Second

// runMessage is what a target's webhook gets when a run starts and when it
// ends, as it is or, with webhook_format, as webhookBody writes it for a chat.
// It holds no secrets: values are the action's parameters, with a target's
// secrets as their references, and the error of a failed run is left out,
// since it can quote what a step printed.
type runMessage struct {
	V     int    `json:"v"`
	Event string `json:"event"` // start, awaiting or end
	// Text says it in one line, for a person.
	Text   string            `json:"text"`
	Tool   string            `json:"tool"`
	Action string            `json:"action"`
	Target string            `json:"target"`
	Values map[string]string `json:"values,omitempty"`
	Reason string            `json:"reason,omitempty"`
	// Change is the change ticket the run is made under, apart from the reason.
	Change string `json:"change,omitempty"`
	// Standard is set when the run is a standard change of the target, made without a plan.
	Standard bool   `json:"standard,omitzero"`
	User     string `json:"user"`
	Resume   bool   `json:"resume,omitzero"`
	// OutsideWindow is set when the run was started outside the target's
	// maintenance window, with --outside-window.
	OutsideWindow bool `json:"outside_window,omitzero"`
	// Reverts is the run this run undoes, for a revert.
	Reverts string `json:"reverts,omitempty"`
	// Result is on an end message, as the JSON output's end event says it:
	// ok, failed, needs-person, interrupted, ...
	Result     string `json:"result,omitempty"`
	FailedStep string `json:"failed_step,omitempty"`
	// ParkedStep and Due are on the end message of a run that parked: the step
	// it waits at, and when it can be resumed (RFC3339, UTC, to the second, rounded up: a resume
	// before the real due time is refused, so due is never before it).
	ParkedStep string `json:"parked_step,omitempty"`
	Due        string `json:"due,omitempty"`
	// MarkedDone is on the start and end messages of a resume that marked a step done
	// by hand: the step. Reason says why.
	MarkedDone string `json:"marked_done,omitempty"`
	// Step, Who and Command are on an awaiting message: the step another person
	// must confirm, who may, and what they type.
	Step    string `json:"step,omitempty"`
	Who     string `json:"who,omitempty"`
	Command string `json:"command,omitempty"`
	Time    string `json:"time"`
}

// forPeople is the message with the fields a person reads in a chat shown the way the text output shows
// them: a character that prints as nothing or reorders the text around it (a zero-width space, a
// right-to-left override), or a control character, is written as an escape such as \u202e, so what the
// chat shows is what is there. The chat service decodes the JSON, so escaping it there would not help.
// The text, the reason, the user, the step a run failed at, parked at, waits at or was told is done by hand, and who may confirm it and what
// they type are for people; the tool, the action, the target, the values (which a receiver may match
// on, and which the text already shows in the form above), the run it reverts, the result and the time
// are for programs, and stay exact (the time a parked run is due among them).
func (m runMessage) forPeople() runMessage {
	m.Text, m.Reason, m.User = printable.Line(m.Text), printable.Line(m.Reason), printable.Line(m.User)
	m.FailedStep, m.ParkedStep, m.Step = printable.Line(m.FailedStep), printable.Line(m.ParkedStep), printable.Line(m.Step)
	m.MarkedDone = printable.Line(m.MarkedDone)
	m.Who, m.Command = printable.Line(m.Who), printable.Line(m.Command)
	return m
}

// webhook posts a run's start and end to a target's webhook. Nothing it
// does fails the run: a problem is a warning.
type webhook struct {
	ref    string
	format string // the target's webhook_format
	warn   io.Writer
	msg    runMessage
	url    string // resolved at the start; empty when it couldn't be
}

func newWebhook(tool, action string, tgt *target, values Values, reason, change, reverts string, resume, outsideWindow, standard bool, warn io.Writer) *webhook {
	if tgt == nil || tgt.Webhook == "" {
		return nil
	}
	return &webhook{ref: tgt.Webhook, format: tgt.WebhookFormat, warn: warn, msg: runMessage{
		V: 1, Tool: tool, Action: action, Target: tgt.name, Values: values,
		Reason: reason, Change: change, Standard: standard, Reverts: reverts, User: engine.Operator(), Resume: resume, OutsideWindow: outsideWindow,
	}}
}

// start sends the start message.
func (w *webhook) start(ctx context.Context) {
	if w == nil || !w.resolve(ctx) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, webhookTimeout)
	defer cancel()
	verb := "started"
	if w.msg.Resume {
		verb = "resumed"
	}
	what := verb + " by " + w.msg.User
	if w.msg.OutsideWindow {
		what += " outside the maintenance window"
	}
	if w.msg.Reverts != "" {
		what += ", undoing run " + w.msg.Reverts
	}
	if w.msg.MarkedDone != "" {
		what += ", marking step " + w.msg.MarkedDone + " done by hand"
	}
	w.send(ctx, "start", what)
	if context.Cause(ctx) != nil && !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		// A signal stopped it: the receiver may be hung, and the person
		// asked to stop now, so don't wait for it again at the end.
		w.url = ""
	}
}

// resolve reads the webhook's URL, and says whether it could.
func (w *webhook) resolve(ctx context.Context) bool {
	// Resolving can wait for a person, as when a password manager asks
	// to be unlocked: the timeout is for sending only.
	resolved, err := (&secret.Local{}).Resolve(ctx, w.ref)
	if err != nil {
		w.warnf("resolve %s: %v", w.ref, err)
		return false
	}
	w.url = resolved
	return true
}

// awaiting tells the webhook that the run waits for another person to confirm
// a step, so that whoever may can be told. It is sent when the run starts to
// wait; the run's other messages are start and end.
func (w *webhook) awaiting(ctx context.Context, step, who, command string) {
	if w == nil || w.url == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, webhookTimeout)
	defer cancel()
	w.msg.Step, w.msg.Who, w.msg.Command = step, who, command
	defer func() { w.msg.Step, w.msg.Who, w.msg.Command = "", "", "" }()
	w.send(ctx, "awaiting", "waiting for "+who+" to confirm step "+step+": they type "+command)
}

// end sends the end message, for a run that ended with err, if start
// resolved the URL: a run that never started sends nothing.
func (w *webhook) end(ctx context.Context, err error) {
	if w == nil || w.url == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), webhookTimeout)
	defer cancel()
	w.msg.Result = endResults[ExitCode(err)]
	text := w.msg.Result
	if p, ok := errors.AsType[*engine.ParkedError](err); ok && !p.Fresh {
		text += " at " + p.Step + " until " + p.Due.UTC().Format("Mon 2006-01-02 15:04 UTC")
		w.msg.ParkedStep, w.msg.Due = p.Step, parkedDue(p.Due)
	}
	if stepErr, ok := errors.AsType[*engine.StepError](err); ok {
		w.msg.FailedStep = stepErr.Step
		text += " at " + stepErr.Step
	}
	w.send(ctx, "end", text)
}

// notStarted says an undo that was to start didn't, and why.
func (w *webhook) notStarted(ctx context.Context, why error) {
	if w == nil || !w.resolve(ctx) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), webhookTimeout)
	defer cancel()
	w.msg.Result = endResults[ExitFailed]
	w.send(ctx, "end", "not started: "+printable.Line(why.Error()))
}

// parkedDue is a park's due time as the webhook says it: UTC, to the second, and
// never before the real time, since a resume before that is refused.
func parkedDue(due time.Time) string {
	due = due.UTC()
	if due.Nanosecond() != 0 {
		due = due.Truncate(time.Second).Add(time.Second)
	}
	return due.Format(time.RFC3339)
}

func (w *webhook) send(ctx context.Context, event, what string) {
	w.msg.Event, w.msg.Time = event, time.Now().UTC().Format(time.RFC3339)
	w.msg.Text = w.msg.Tool + ": " + w.msg.Action + " on " + w.msg.Target
	if len(w.msg.Values) > 0 {
		w.msg.Text += " (" + Values(w.msg.Values).String() + ")"
	}
	w.msg.Text += ": " + what
	if w.msg.Change != "" {
		w.msg.Text += " (change " + w.msg.Change + ")"
	}
	if w.msg.Standard {
		w.msg.Text += " (standard change)"
	}
	if w.msg.Reason != "" {
		w.msg.Text += ": " + w.msg.Reason
	}
	body, err := webhookBody(w.format, w.msg)
	if err != nil {
		w.warnf("%v", err)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
	if err != nil {
		w.warnf("the webhook's URL is not valid")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := webhookClient().Do(req)
	if ue, ok := errors.AsType[*url.Error](err); ok {
		// It quotes the URL, in Go's form of it: say only what went wrong.
		err = ue.Err
	}
	// This one quotes what the receiver sent as the address, which can hold the URL's own secret.
	if err != nil && strings.HasPrefix(err.Error(), "failed to parse Location header") {
		err = errors.New("it answered with a redirect to an address that is not valid")
	}
	if err != nil {
		w.warnf("%v", err)
		return
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	switch code := resp.StatusCode; {
	case code/100 == 2:
	case slices.Contains(redirects, code):
		w.warnf("%s, a redirect that isn't followed", resp.Status)
	default:
		w.warnf("%s", resp.Status)
	}
}

// redirects are the statuses that send a request to another address. A 300 or a
// 304 doesn't.
var redirects = []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect}

// webhookClient follows a redirect only when the message goes with it: a 307 or 308, on the same
// host. A 301, 302 or 303 would be followed as a GET without the message, and its answer would
// pass for the message's. A redirect that isn't followed is the answer, so no error names an
// address.
func webhookClient() *http.Client {
	client := httpexec.NewClient()
	sameHost := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.Method != http.MethodPost || sameHost(req, via) != nil {
			return http.ErrUseLastResponse
		}
		return nil
	}
	return client
}

// warnf warns that a message wasn't delivered. The warnings never quote
// the URL; should an error do it anyway, it is redacted as written and as
// Go writes it.
func (w *webhook) warnf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if w.url != "" {
		secrets := []string{w.url}
		if u, err := url.Parse(w.url); err == nil {
			secrets = append(secrets, u.String(), u.Redacted())
		}
		msg = redact.Text(msg, redact.Forms(secrets))
	}
	fmt.Fprintf(w.warn, "warning: target %s's webhook didn't get the %s message: %s; the run goes on\n",
		w.msg.Target, cmp.Or(w.msg.Event, "start"), strings.TrimSpace(msg))
}
