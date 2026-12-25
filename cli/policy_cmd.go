package cli

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/PMGCorp/zoidberg/internal/printable"
	"github.com/PMGCorp/zoidberg/store"
)

// policyCmd is `policy export` and `policy diff`: how a team that runs the
// tool with a targets file on each machine moves to a shared policy, without
// writing it by hand and without finding out by refusal what differs.
func policyCmd(g *globals) *cobra.Command {
	pol := group("policy", "Move the targets file's rules to a shared policy, and see how they differ")

	var closed bool
	export := &cobra.Command{
		Use:   "export",
		Short: "Print the shared policy that this targets file means, for whoever keeps the policy to upload",
		Long: `Print, as JSON, the policy that the targets file already means: for each target
(the file's and its inventories'), the members that guard a run (production,
confirm, require_reason, require_change, change_pattern, min_build, webhook,
webhook_format, windows, require_plan, standard, recovery_time,
plan_expires_after and rules),
in the shape the tool reads the policy in. A policy has no settings, secrets,
default target, state or inventories: they stay in each machine's file. A
target with none of the guard members set is left out, since listing it would
govern it for nothing.

Nothing is written anywhere: whoever keeps the policy uploads the output as
policy.json under the policy prefix of the team's bucket. --closed adds
"closed": true, which refuses a run against any target the policy doesn't list.
Run "policy diff" first to see what differs, and the tool's observe mode to see
it in daily use before turning the policy on.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadConfigFile(g)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			if err := cfg.resolve(cmd.Context()); err != nil {
				return withCode(ExitUsage, err)
			}
			out := struct {
				Closed  bool                                 `json:"closed,omitzero"`
				Targets map[string]map[string]jsontext.Value `json:"targets"`
			}{Closed: closed, Targets: map[string]map[string]jsontext.Value{}}
			var left []string
			for _, name := range slices.Sorted(maps.Keys(cfg.Targets)) {
				guard, err := guardOf(cfg.Targets[name])
				if err != nil {
					return withCode(ExitUsage, fmt.Errorf("target %s: %w", name, err))
				}
				if len(guard) == 0 {
					left = append(left, name)
					continue
				}
				out.Targets[name] = guard
			}
			b, err := json.Marshal(out, json.Deterministic(true), jsontext.Multiline(true), jsontext.WithIndent("  "))
			if err != nil {
				return withCode(ExitUsage, err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), string(printable.JSON(b)))
			if len(left) > 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "note: %s left out, having no guard members: %s\n", plural(len(left), "target"), printable.Line(strings.Join(left, ", ")))
			}
			return nil
		},
	}
	export.Flags().BoolVar(&closed, "closed", false, `write "closed": true, so a run against a target the policy doesn't list is refused`)

	var output string
	diff := &cobra.Command{
		Use:   "diff",
		Short: "Say where the targets file's guard differs from the shared policy",
		Long: `Compare, for each target, the members that guard a run in the targets file with
those of the shared policy the tool is built with, and say what differs: the
member, what the file has and what the policy has. A target the policy governs
whose runs this machine would keep anywhere but in the team's store (another
bucket or prefix, no state member, or --state-dir) is a difference too, since
enforcing the policy would refuse them. It also says a target that
only one of them has: a target on this machine that a closed policy doesn't
list would be refused, and one in the policy that this machine doesn't have is
only said.

It only reads, so a job can run it. The exit code is 0 when nothing differs, 5
when something does, 14 when the policy can't be read, and 2 for a tool that
has no shared policy or a targets file that can't be used. --output json prints
one JSON object per difference.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if output != "text" && output != "json" {
				return withCode(ExitUsage, fmt.Errorf("--output must be text or json, not %q", output))
			}
			if SharedPolicy == nil {
				return withCode(ExitUsage, errors.New("this tool has no shared policy, so there is nothing to compare with"))
			}
			p := g.sharedPolicy()
			if p.err != nil {
				return withCode(ExitPolicy, fmt.Errorf("the shared policy at %s can't be used: %v", p.where, p.err))
			}
			cfg, err := loadConfigFile(g)
			if err != nil {
				return withCode(ExitUsage, err)
			}
			if err := cfg.resolve(cmd.Context()); err != nil {
				return withCode(ExitUsage, err)
			}
			diffs, said := policyDiff(cfg, p, g.stateMismatch())
			out := cmd.OutOrStdout()
			for _, d := range diffs {
				if output == "json" {
					writeJSON(out, d)
				} else {
					fmt.Fprintln(out, printable.Line(d.String()))
				}
			}
			if output == "text" {
				for _, s := range said {
					fmt.Fprintln(out, printable.Line(s))
				}
				if len(diffs) == 0 {
					fmt.Fprintf(out, "the targets file and the shared policy (%s, version %s) agree\n", printable.Line(p.where), printable.Line(p.version))
				}
			}
			if len(diffs) > 0 {
				cmd.SilenceErrors = true
				fmt.Fprintf(cmd.ErrOrStderr(), "%s between the targets file and the shared policy\n", plural(len(diffs), "difference"))
				return withCode(ExitWouldChange, errPolicyDiffers)
			}
			return nil
		},
	}
	diff.Flags().StringVar(&output, "output", "text", "text, or json for one JSON object per difference")

	var check bool
	identity := &cobra.Command{
		Use:   "identity",
		Short: "Print who AWS says your credentials are, for whoever writes the policy",
		Long: `Ask AWS (STS GetCallerIdentity) who the credentials of the team's store are, the
way a run does when the shared policy has "identity": "sts", and print the
principal's name, its own identifier (userid) and its account. The identifier is
what AWS assigns, and nobody can retype it; for a role session it is the role's
ID, a colon and the session name. Nothing is changed. It uses the credentials the
state's store uses, and the policy's sts_endpoint when it names one.

It works whether or not the policy asks for identity yet, so whoever keeps the
policy can see what a run would record before turning it on. It exits 1 when AWS
can't say.

With --check it also tries what the bucket policy for answers must stop: writing
and deleting an object under another principal's name in the team's store. Both
must be denied. If either goes through, it removes what it wrote, says so, and
exits 1: answers kept under a name would then be no proof of who wrote them.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if SharedPolicy == nil {
				return withCode(ExitUsage, errors.New("this tool has no shared policy, so its credentials are not the team's to ask about"))
			}
			kind, settings, err := oneStore(SharedPolicy.State)
			if err != nil {
				return withCode(ExitUsage, fmt.Errorf("the tool's built-in state location: %w", err))
			}
			endpoint := ""
			if p := g.sharedPolicy(); p != nil && p.err == nil {
				endpoint = p.stsEndpoint
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), identityTimeout)
			defer cancel()
			id, err := store.FindIdentity(ctx, kind, settings, endpoint)
			if err != nil {
				return withCode(ExitFailed, err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "identity  %s\nuserid    %s\naccount   %s\n", printable.Line(id.ARN), printable.Line(id.UserID), printable.Line(id.Account))
			if !check {
				return nil
			}
			return checkAnswerKeys(cmd, g, id.UserID, out)
		},
	}
	identity.Flags().BoolVar(&check, "check", false, "also check that the store refuses a write and a delete under another principal's name")
	pol.AddCommand(export, diff, identity)
	return pol
}

var errPolicyDiffers = errors.New("the targets file and the shared policy differ")

// A guardDiff is one way the targets file's guard differs from the policy's.
type guardDiff struct {
	Target string `json:"target"`
	Member string `json:"member,omitzero"` // empty for a whole target
	File   string `json:"file,omitzero"`
	Policy string `json:"policy,omitzero"`
	Why    string `json:"why,omitzero"`
}

func (d guardDiff) String() string {
	if d.Why != "" {
		return fmt.Sprintf("target %s: %s", d.Target, d.Why)
	}
	return fmt.Sprintf("target %s: %s: the targets file has %s, the shared policy has %s", d.Target, d.Member, d.File, d.Policy)
}

// guardDiffs says, for each guard member, where the local target is not what the
// policy has.
func guardDiffs(name string, local, policy *target) []guardDiff {
	var ds []guardDiff
	for _, f := range guardFields {
		l, p := guardValue(f.get(local)), guardValue(f.get(policy))
		if l != p {
			ds = append(ds, guardDiff{Target: name, Member: f.name, File: l, Policy: p})
		}
	}
	return ds
}

// policyDiff compares the config's targets (which hold the file's own guard)
// with the policy: the differences, which make the exit code 5, and what is only
// said.
func policyDiff(cfg *config, p *sharedPolicy, stateWhy string) (diffs []guardDiff, said []string) {
	for _, name := range slices.Sorted(maps.Keys(cfg.Targets)) {
		pt := p.targets[name]
		switch {
		case pt != nil:
			diffs = append(diffs, guardDiffs(name, cfg.Targets[name], pt)...)
			if pt.Rules != nil && pt.Rules.ids != nil {
				diffs = append(diffs, guardDiff{Target: name, Why: "the shared policy's rules are about who AWS says is asking (principals), and the targets file's are about login names, so who may run it changes when it is enforced"})
			}
			if stateWhy != "" {
				diffs = append(diffs, guardDiff{Target: name, Why: "enforcing the shared policy would refuse its runs: " + stateWhy})
			}
		case p.closed:
			diffs = append(diffs, guardDiff{Target: name, Why: "not in the shared policy, which is closed, so a run against it is refused"})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.targets)) {
		if cfg.Targets[name] == nil {
			said = append(said, fmt.Sprintf("target %s is in the shared policy and not on this machine: nothing here is governed by it", name))
		}
	}
	return diffs, said
}

// guardOf is the members of a target that guard a run, as JSON, and not those
// left at their zero value.
func guardOf(t *target) (map[string]jsontext.Value, error) {
	all, err := json.Marshal(t)
	if err != nil {
		return nil, err
	}
	var m map[string]jsontext.Value
	if err := json.Unmarshal(all, &m); err != nil {
		return nil, err
	}
	guard := map[string]jsontext.Value{}
	for _, f := range guardFields {
		v, ok := m[f.name]
		if !ok || reflect.ValueOf(f.get(t)).IsZero() {
			continue
		}
		var x any
		if err := json.Unmarshal(v, &x); err != nil {
			return nil, err
		}
		b, err := json.Marshal(prune(x), json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		guard[f.name] = b
	}
	return guard, nil
}

// prune drops what says nothing from decoded JSON: null, and an empty list or
// object, which a policy treats as the member not being there.
func prune(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if e = prune(e); e == nil {
				delete(x, k)
			} else {
				x[k] = e
			}
		}
		if len(x) == 0 {
			return nil
		}
	case []any:
		for i, e := range x {
			x[i] = prune(e)
		}
		x = slices.DeleteFunc(x, func(e any) bool { return e == nil })
		if len(x) == 0 {
			return nil
		}
		return x
	}
	return v
}
