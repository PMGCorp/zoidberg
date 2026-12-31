package sshexec

import (
	"context"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/engine"
)

func TestLint(t *testing.T) {
	for _, tc := range []struct {
		name string
		step *Step
		want string // the rule, or "" for none
	}{
		{"a check and an apply", &Step{CheckCommand: "test -f /x", ApplyCommand: "touch /x"}, ""},
		{"no check", &Step{ApplyCommand: "touch /x"}, engine.RuleNoCheck},
		{"a blank check", &Step{CheckCommand: "  ", ApplyCommand: "touch /x"}, engine.RuleNoCheck},
		{"the check is the apply", &Step{CheckCommand: "touch /x", ApplyCommand: "touch /x "}, engine.RuleCheckIsApply},
	} {
		tc.step.StepName = "s"
		got := engine.LintOf(tc.step)
		switch {
		case tc.want == "" && len(got) != 0, tc.want != "" && (len(got) != 1 || got[0].Rule != tc.want):
			t.Errorf("%s: %v, want %q", tc.name, got, tc.want)
		}
	}
}

type embeds struct{ *Step }

func (embeds) Check(context.Context, *engine.Env) (bool, error) { return false, nil }
func (embeds) Apply(context.Context, *engine.Env) error         { return nil }

// A step of your own that embeds this one, with its own Check and Apply, isn't
// judged by the fields it no longer uses.
func TestLintLeavesAnEmbeddingStepAlone(t *testing.T) {
	if got := engine.LintOf(embeds{&Step{StepName: "mine"}}); len(got) != 0 {
		t.Errorf("an embedding step: %v", got)
	}
}

// A step that only looks has its command for a check too, so the finding says
// what to do then as well as when the command changes something.
func TestLintCheckIsApplyCoversALookingStep(t *testing.T) {
	found := engine.LintOf(&Step{CheckCommand: "true", ApplyCommand: "true"})
	if len(found) != 1 || !strings.Contains(found[0].Message, "where that changes something") || !strings.Contains(found[0].Message, "only looks") {
		t.Errorf("found %v", found)
	}
}
