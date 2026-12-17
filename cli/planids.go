package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"encoding/json/v2"

	"github.com/spf13/cobra"

	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/store"
)

// Under a policy with principals a plan is made and approved under the names of
// whoever did it: made.json under the planner's, approved.json under the
// approver's, in the team's store. The plan file says who did it only by its
// writer's word; the names are the proof.
const (
	planMade     = "made.json"
	planApproved = "approved.json"
)

// planNote is what a person keeps for a plan, under their own name.
type planNote struct {
	Digest string `json:"digest"`
	Action string `json:"action"`
	Target string `json:"target"`
}

func planName(writer, digest, file string) string {
	return store.AnswerName(writer, "plans", digest, file)
}

// keepPlanNote writes made.json or approved.json of the plan under writer.
func keepPlanNote(ctx context.Context, a store.Answers, writer, file string, p *planFile) error {
	data, err := json.Marshal(planNote{Digest: p.Digest, Action: p.Action, Target: p.Target}, json.Deterministic(true))
	if err != nil {
		return err
	}
	return a.PutAnswer(ctx, planName(writer, p.Digest, file), data)
}

// planWriters are the names that have kept file for the plan's digest.
func planWriters(ctx context.Context, a store.Answers, digest, file string) ([]string, error) {
	all, err := a.AnswerWriters(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, w := range all {
		got, err := a.GetAnswer(ctx, planName(w, digest, file))
		if errors.Is(err, store.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var n planNote
		if json.Unmarshal(got.Data, &n) == nil && n.Digest == digest {
			out = append(out, w)
		}
	}
	return out, nil
}

// planApprovals is who made and who approved a plan, by the names in the store.
type planApprovals struct {
	makers, approvers []string
	err               error
}

// loadPlanApprovals reads them for the plan about to be applied.
func loadPlanApprovals(ctx context.Context, a store.Answers, p *planFile) *planApprovals {
	out := &planApprovals{}
	if a == nil {
		out.err = errors.New("the state store here can't keep each person's approval")
		return out
	}
	if out.makers, out.err = planWriters(ctx, a, p.Digest, planMade); out.err != nil {
		return out
	}
	out.approvers, out.err = planWriters(ctx, a, p.Digest, planApproved)
	return out
}

// stands says whether the plan has an approval that counts: a writer of
// approved.json whom rules.approve allows (or anyone, without it), and who is
// not the person who made the plan, under any name it was made.
func (pa *planApprovals) stands(t *target) (ok bool, why string) {
	pr := t.byIdentity()
	var allowed *who
	if t.Rules != nil {
		allowed = t.Rules.Approve
	}
	for _, ap := range pa.approvers {
		if allowed != nil && !(&principal{id: store.CallerIdentity{UserID: ap}, groups: pr.of(ap)}).allows(*allowed) {
			why = fmt.Sprintf("plan approved by %s, whom rules.approve of target %s doesn't allow (it allows %s)", ap, t.name, allowed)
			continue
		}
		if slices.ContainsFunc(pa.makers, func(m string) bool { return pr.samePerson(ap, m) }) {
			why = fmt.Sprintf("plan approved by %s, who is the person who made it: a plan is approved by someone else", ap)
			continue
		}
		return true, ""
	}
	return false, why
}

// keepMadePlan puts made.json under the planner's name, for a target decided by
// identity.
func keepMadePlan(ctx context.Context, g *globals, t *target, st store.Store, p *planFile) error {
	answers := answersOf(st)
	if answers == nil {
		return noAnswers(t, "require_plan")
	}
	me := g.whoAmI()
	id, why := me.identityOf(t, "making a plan")
	if why != "" {
		return withCode(ExitNotAllowed, errors.New(why))
	}
	if err := keepPlanNote(ctx, answers, id, planMade, p); err != nil {
		return withCode(ExitFailed, fmt.Errorf("the plan couldn't be recorded in the store: %w", err))
	}
	return nil
}

// approvalStop is what stops the apply of a plan of a target decided by
// identity, or nil: the plan must have been made and approved under names in
// the team's store, as the rules say.
func approvalStop(p *planFile, pa *planApprovals, t *target) *stop {
	switch {
	case pa == nil:
		return &stop{ExitPlanRefused, "approve", fmt.Sprintf("plan %s: its approval wasn't looked for in the team's store", p.id()), false}
	case pa.err != nil:
		return &stop{ExitPlanRefused, "approve", fmt.Sprintf("plan %s: its approval couldn't be read from the team's store: %v", p.id(), pa.err), false}
	case len(pa.makers) == 0:
		return &stop{ExitPlanRefused, "approve", fmt.Sprintf("plan %s was not recorded in the team's store as made by anyone: make it again, and have it approved", p.id()), false}
	case len(pa.approvers) == 0:
		return &stop{ExitPlanRefused, "approve", fmt.Sprintf("plan %s has no approval in the team's store (one in the plan file doesn't count under principals): approve it again", p.id()), false}
	}
	if ok, why := pa.stands(t); !ok {
		return &stop{ExitNotAllowed, "approve", why, true}
	}
	return nil
}

// approveByIdentity approves the plan of a target decided by identity: the
// approval is kept under the approver's name, after rules.approve and the plan's
// makers have been looked at by names, and the plan file notes it for people.
func approveByIdentity(cmd *cobra.Command, g *globals, p *planFile, t *target, path string) error {
	ctx := cmd.Context()
	st, err := g.openStore(ctx)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	answers := answersOf(st)
	if answers == nil {
		return noAnswers(t, "approving a plan")
	}
	me := g.whoAmI()
	id, why := me.identityOf(t, "approving a plan")
	if why == "" && t.Rules != nil && t.Rules.Approve != nil && !me.id.allows(*t.Rules.Approve) {
		why = fmt.Sprintf("rules.approve of target %s doesn't let %s approve plans: it allows %s", t.name, me.label(t), t.Rules.Approve)
	}
	if why != "" {
		recordRefusal(ctx, st.Dir(actionKey(strings.Fields(p.Action), t, nil)), auditLine{
			User: operator(), Target: t.name, Reason: p.Reason, Change: p.Change,
			Error: fmt.Sprintf("%s tried to approve plan %s of %s: %s", me.label(t), p.id(), p.Action, why),
		}, cmd.ErrOrStderr())
		return withCode(ExitNotAllowed, errors.New(why+refusalNotes(t, "approve")))
	}
	switch word, text := p.status(now()); {
	case word == "applied" || word == "expired":
		return refused("plan %s is %s", p.id(), text)
	}
	makers, err := planWriters(ctx, answers, p.Digest, planMade)
	if err != nil {
		return withCode(ExitFailed, fmt.Errorf("looking for who made the plan: %w", err))
	}
	if len(makers) == 0 {
		return refused("plan %s was not recorded in the team's store as made by anyone: make it again", p.id())
	}
	pr := t.byIdentity()
	for _, m := range makers {
		if pr.samePerson(id, m) {
			return refused("plan %s was made by %s, who is the same person as you: a plan is approved by someone else", p.id(), m)
		}
	}
	if err := keepPlanNote(ctx, answers, id, planApproved, p); err != nil {
		return withCode(ExitFailed, fmt.Errorf("the approval couldn't be written to the store: %w", err))
	}
	p.Approved = &planApproval{By: operator(), At: now().UTC().Truncate(time.Second)}
	p.Approved.Sum = p.Approved.sum(p.Digest)
	if err := p.write(path, true); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "approved plan %s as %s; apply it with: %s apply %s\n", p.id(), printable.Line(me.label(t)), g.tool, shellQuote(path))
	return nil
}

// checkAnswerKeys writes, then deletes, an object under another principal's
// name in the team's store, and expects the store to refuse both.
func checkAnswerKeys(cmd *cobra.Command, g *globals, mine string, out io.Writer) error {
	ctx := cmd.Context()
	st, err := g.openStore(ctx)
	if err != nil {
		return withCode(ExitUsage, err)
	}
	answers := answersOf(st)
	if answers == nil {
		return withCode(ExitUsage, errors.New("the state store here keeps no answers under names, so there is nothing to check"))
	}
	other := "AROACHECK:not-" + strings.NewReplacer(":", "-", "/", "-").Replace(mine)
	name := store.AnswerName(other, "check", rand.Text()+".json")
	putErr := answers.PutAnswer(ctx, name, []byte(`{"check":true}`))
	delErr := answers.DeleteAnswer(ctx, name)
	if putErr != nil && delErr != nil {
		fmt.Fprintf(out, "answers   a write and a delete under another principal's name were both refused: the bucket keeps names apart\n")
		return nil
	}
	var said []string
	if putErr == nil {
		said = append(said, "a write under another principal's name was accepted")
		if delErr == nil {
			said = append(said, "and removed again by this check")
		} else {
			said = append(said, "and could not be removed by this check: remove "+printable.Line(name)+" from the store by hand")
		}
	}
	if delErr == nil && putErr != nil {
		said = append(said, "a delete under another principal's name was accepted (there was nothing to delete)")
	}
	return withCode(ExitFailed, fmt.Errorf("the store doesn't keep names apart: %s; answers kept under a name are then no proof of who wrote them (see the bucket policy in the teams guide)", strings.Join(said, ", ")))
}
