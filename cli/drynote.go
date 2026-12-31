package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/printable"
)

// earlySkips are the steps a dry run said would be skipped after it said that
// a step above them would apply: each was checked against the system as it was
// before that change, so the run may find it not done. A fleet's runs share one.
type earlySkips struct {
	mu    sync.Mutex
	names []string
}

// add takes the events of one dry run.
func (s *earlySkips) add(events []engine.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changes := false
	for _, e := range events {
		switch {
		case e.Event != "step":
		case e.Result == engine.WouldApply:
			changes = true
		case e.Result == engine.WouldSkip && changes && !slices.Contains(s.names, e.Step):
			s.names = append(s.names, e.Step)
		}
	}
}

// note says so on w, when there is such a step.
func (s *earlySkips) note(w io.Writer) {
	if len(s.names) == 0 {
		return
	}
	shown := make([]string, len(s.names))
	for i, n := range s.names {
		shown[i] = printable.Line(n)
	}
	was, them := "was", "it"
	if len(shown) > 1 {
		was, them = "were", "them"
	}
	fmt.Fprintf(w, "note: %s (would-skip) %s judged before the steps above ran, so the run may do %s\n", strings.Join(shown, ", "), was, them)
}
