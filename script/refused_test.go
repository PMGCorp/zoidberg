package script

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/secret"
)

// The apply made its change before its output was refused: another attempt
// would make it again.
func TestAnApplyWhoseOutputIsRefusedIsNotTriedAgain(t *testing.T) {
	for name, line := range map[string]string{
		"a secret":     "k=tok-4f9a2c7e",
		"no KEY=VALUE": "not an output",
		"too long":     "k=" + strings.Repeat("x", maxValue+1),
	} {
		t.Run(name, func(t *testing.T) {
			count := filepath.Join(t.TempDir(), "applies")
			path := writeScript(t, `[ "$1" = check ] && exit 1
echo x >> `+strconv.Quote(count)+`
echo '`+line+`' >> "$ZOIDBERG_OUTPUT_FILE"
`)
			s := &Step{StepName: "s", Path: path,
				Secrets: map[string]string{"KEY": "env:K"}, Resolver: secret.Fake{"env:K": "tok-4f9a2c7e"}}
			if _, err := runKept(t, engine.Limit(s, engine.Limits{Attempts: 3, Wait: time.Millisecond})); err == nil {
				t.Fatal("want the run to fail")
			}
			data, err := os.ReadFile(count)
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(data), "x"); n != 1 {
				t.Errorf("applied %d times, want once", n)
			}
		})
	}
}
