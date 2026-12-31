package fromscript

import (
	"github.com/PMGCorp/zoidberg/cli"
	"github.com/PMGCorp/zoidberg/engine"
)

// appPoolChange is what the guide says about checks that a real script needs, on a script
// that takes a server out of rotation, changes its connection pool, restarts it, looks at
// its health and puts it back. The commands are lbctl, systemctl and curl.
func appPoolChange() cli.Action {
	return cli.Action{
		Name:  "pool-change",
		Short: "Change the pool size of web1.",
		LintIgnore: []cli.LintIgnore{
			{Rule: engine.RuleCheckIsApply, Name: "check-health", Reason: "it only looks: healthy is skipped, not healthy fails the step"},
		},
		Build: func(cli.Values) ([]engine.Step, error) {
			var values []string // the script has no parameters
			takeOut := appDeployRunStep{
				Name: "take-web1-out",
				Run:  `lbctl remove web1`,
				// Done when there is nothing to take it out for, or it is out already.
				Check: `curl -fsS localhost:8080/config | grep -qx 'pool_size = 40' || lbctl state web1 | grep -qx out`,
			}.Step(values)
			setPool := appDeployRunStep{
				Name:  "set-pool-size",
				Run:   `echo 'pool_size = 40' > pool.conf`,
				Check: `grep -qx 'pool_size = 40' pool.conf`,
			}.Step(values)
			restart := appDeployRunStep{
				Name: "restart-shop-api",
				Run:  `systemctl restart shop-api`,
				// Asks the running service, not the file it was started from.
				Check: `curl -fsS localhost:8080/config | grep -qx 'pool_size = 40'`,
			}.Step(values)
			health := appDeployRunStep{
				Name:  "check-health",
				Run:   `curl -fsS localhost:8080/healthz`,
				Check: `curl -fsS localhost:8080/healthz`,
			}.Step(values)
			putBack := appDeployRunStep{
				Name:  "put-web1-back",
				Run:   `lbctl add web1`,
				Check: `lbctl state web1 | grep -qx in`,
			}.Step(values)

			return []engine.Step{
				engine.Undo(takeOut, appDeployRunStep{
					Name:  "add-web1-again",
					Run:   `lbctl add web1`,
					Check: `lbctl state web1 | grep -qx in`,
				}.Step(values)),
				engine.Undo(setPool, appDeployRunStep{
					Name:  "set-old-pool-size",
					Run:   `echo 'pool_size = 20' > pool.conf`,
					Check: `grep -qx 'pool_size = 20' pool.conf`,
				}.Step(values)),
				// This undo runs before the one that sets the file back, so it sets the file itself.
				engine.Undo(restart, appDeployRunStep{
					Name:  "restart-with-old-pool",
					Run:   `echo 'pool_size = 20' > pool.conf && systemctl restart shop-api`,
					Check: `curl -fsS localhost:8080/config | grep -qx 'pool_size = 20'`,
				}.Step(values)),
				health,
				engine.Undo(putBack, appDeployRunStep{
					Name:  "take-web1-out-again",
					Run:   `lbctl remove web1`,
					Check: `lbctl state web1 | grep -qx out`,
				}.Step(values)),
			}, nil
		},
	}
}
