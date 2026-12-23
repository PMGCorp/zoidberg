package engine

import (
	"context"
	"errors"
	"strings"
)

// LiveText is text a Gate reads when it asks, such as a number measured just
// then. Make one with TextFrom.
type LiveText struct {
	read func(ctx context.Context, env *Env) (string, error)
}

// TextFrom returns the LiveText that read gives, for Gate.Measured. read must
// only read: a dry run calls it too.
//
// read is called each time the gate is asked or dry-run, and its text is never
// kept for a later one. It isn't called when the gate passes without a
// question (Env.Yes, or a resumed run that passed it) or when the run can't
// ask. When read fails, the gate says so in place of the text and still asks,
// so a system that can't be measured doesn't stop the run that would fix it:
// what a number must be belongs in a step's Check. A gate has no time limit, so
// give a read that may hang one, with context.WithTimeout.
//
// The text is shown and written to events and plan files. Only the values of
// credentials made for the run, such as a vault-lease: one, are redacted from
// it: any other secret it holds is shown as it is.
func TextFrom(read func(ctx context.Context, env *Env) (string, error)) *LiveText {
	return &LiveText{read: read}
}

// measured is the text of g.Measured, cut as a step's changes are, or a line
// that says it couldn't be read. It is "" for a gate without one. An error
// means the run was cancelled meanwhile.
func (g *Gate) measured(ctx context.Context, env *Env) (string, error) {
	if g.Measured == nil {
		return "", nil
	}
	var text string
	err := errors.New("the gate's LiveText has no function: make it with engine.TextFrom")
	if g.Measured.read != nil {
		text, err = g.Measured.read(ctx, env)
	}
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if err != nil {
		text = "couldn't read the text to show here: " + err.Error()
	} else if strings.TrimSpace(text) == "" {
		// Said, so a gate never asks with nothing where a number was expected.
		text = "the text read to show here is empty"
	}
	return cutText(env.redacted(text)), nil
}

// asked is the question's text: text, then the gate's measured text.
func asked(ctx context.Context, env *Env, q question, text string) (string, error) {
	g, ok := q.(*Gate)
	if !ok {
		return text, nil
	}
	m, err := g.measured(ctx, env)
	switch {
	case m == "":
		return text, err
	case text == "":
		return m, err
	}
	return text + "\n" + m, err
}
