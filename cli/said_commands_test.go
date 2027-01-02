package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
)

// --abandon needs --reason, so no parked message names it without one.
func TestAParkedMessageNamesAbandonWithItsReason(t *testing.T) {
	yes := []bool{false, true}
	for _, reverts := range []string{"", "0f3a9c21-run"} {
		for _, fresh := range yes {
			for _, undoing := range yes {
				for _, planned := range yes {
					for _, fromPlan := range yes {
						p := &engine.ParkedError{RunID: "7b1d44e0-run", Step: "soak", Due: time.Unix(0, 0), Fresh: fresh}
						msg := parkedMessage("tool", "s r soak", p, reverts, undoing, planned, fromPlan)
						if strings.Count(msg, "--abandon") != strings.Count(msg, "--abandon --reason WHY") {
							t.Errorf("reverts %q, fresh %t, undoing %t, planned %t: %s", reverts, fresh, undoing, planned, msg)
						}
					}
				}
			}
		}
	}
}
