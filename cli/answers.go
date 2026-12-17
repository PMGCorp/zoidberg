package cli

import (
	"context"
	"errors"
	"fmt"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

// byIdentity is the principals that decide who may do what on the target, which
// are those of the shared policy that governs it, or nil: its rules are then
// about who AWS says someone is, and an answer or an approval is kept under the
// name of whoever wrote it.
func (t *target) byIdentity() *principals {
	if t == nil || t.policy == nil {
		return nil
	}
	return t.policy.principals
}

// answersOf is the part of the store that keeps answers under their writers'
// names, or nil.
func answersOf(st store.Store) store.Answers {
	a, _ := st.(store.Answers)
	return a
}

// noAnswers is why a policy with principals can't hand a step or approve a plan
// in a store that has nowhere to keep each person's answers.
func noAnswers(t *target, what string) error {
	return withCode(ExitUsage, fmt.Errorf("%s of target %s is decided by who AWS says answers, and each answer is kept under that person's name: the state store here can't keep them (use the team's s3 store)", what, t.name))
}

// identityOf is who AWS says the asker is, for a rule that is about it, with
// the reason if it could not say.
func (a access) identityOf(t *target, rule string) (userID string, why string) {
	if a.id == nil {
		return "", fmt.Sprintf("%s of target %s is decided by who AWS says you are, and it could not say", rule, t.name)
	}
	return a.id.id.UserID, ""
}

// satisfiedByID is satisfiedBy for the principal the rules are about.
func (c confirmRule) satisfiedByID(pr *principals, userID string) bool {
	return !c.Other && (len(c.Users)+len(c.Groups) == 0 || c.allowsID(pr, userID))
}

func (c confirmRule) allowsID(pr *principals, userID string) bool {
	p := principal{id: store.CallerIdentity{UserID: userID}, groups: pr.of(userID)}
	return p.allows(who{c.Users, c.Groups})
}

// refusesID is refuses for the principals of a policy: why the writer, by the
// UserId an answer is kept under, may not answer a step the person who runs it,
// by their UserId, hands off, or "". Two sessions of a role anyone may assume
// are one person (see principals.samePerson).
func (c confirmRule) refusesID(t *target, pr *principals, writer, runner string) string {
	if c.Other {
		switch {
		case runner == "":
			return "the run doesn't say who runs it, and rules.confirm of target " + t.name + " wants another"
		case pr.samePerson(writer, runner):
			return "that is the person running it, and rules.confirm of target " + t.name + " wants another"
		}
	}
	if len(c.Users)+len(c.Groups) == 0 || c.allowsID(pr, writer) {
		return ""
	}
	return fmt.Sprintf("rules.confirm of target %s allows %s", t.name, who{c.Users, c.Groups})
}

// putAnswer keeps an answer under the name of whoever writes it.
func putAnswer(ctx context.Context, a store.Answers, writer string, ans engine.Answer) error {
	data, err := json.Marshal(ans, json.Deterministic(true))
	if err != nil {
		return err
	}
	return a.PutAnswer(ctx, engine.AnswerName(writer, ans.RunID, ans.Step, ans.Ask), data)
}

// storedAnswer reports whether someone the rule allows has answered the ask of
// the step of the run already.
func storedAnswer(ctx context.Context, a store.Answers, runID, step, ask string, accepted func(writer string) bool) (bool, error) {
	writers, err := a.AnswerWriters(ctx)
	if err != nil {
		return false, err
	}
	for _, w := range writers {
		if !accepted(w) {
			continue
		}
		switch _, err := a.GetAnswer(ctx, engine.AnswerName(w, runID, step, ask)); {
		case err == nil:
			return true, nil
		case !errors.Is(err, store.ErrNotExist):
			return false, err
		}
	}
	return false, nil
}

// handsOffAnswers stands for the store's Answers where rules explain only asks
// which steps are handed off, and nothing is read or written.
func handsOffAnswers() store.Answers { return store.Local("").(store.Answers) }
