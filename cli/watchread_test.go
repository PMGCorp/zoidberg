package cli

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/store"
)

// A read of an opened run that the history no longer has says which run that is,
// which is how the screen knows it is the one it shows.
func TestWatchReadSaysWhichRunIsGone(t *testing.T) {
	rd := &runReader{st: store.Local(t.TempDir())}
	got := rd.read(t.Context(), &runInfo{ID: "gone", log: "s/r/ship", path: []string{"s", "r", "ship"}})
	if got.err != errGone || got.of != "gone" {
		t.Errorf("err %v, of %q", got.err, got.of)
	}
}

// A run that wrote no end and holds no lock has stopped, also when it wrote more
// between the two reads of it. Only a new start makes "no lock" old news.
func TestProbeCountsStartsNotLines(t *testing.T) {
	for _, tc := range []struct {
		name string
		mark string // the line the run wrote since it was first read is a copy of the one with this
		want lockState
	}{
		{"a step", `"step":"one"`, lockFree},
		{"a start", `"run":"start"`, lockUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if out, err := run(t, dir, stateTool(&fakeStep{name: "two"}, ""), "s", "r", "ship", "--host=a"); err != nil {
				t.Fatal(err, out)
			}
			log := cutLog(t, dir, `"step":"one","result":"applied"`)
			st := store.Local(dir)
			runs, err := readRuns(t.Context(), st, runQuery{lines: true}, io.Discard)
			if err != nil || len(runs) != 1 {
				t.Fatal(runs, err)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			for line := range strings.Lines(string(data)) {
				if strings.Contains(line, tc.mark) {
					data = append(data, line...)
					break
				}
			}
			if err := os.WriteFile(log, data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, lock := probe(t.Context(), st, runs[0]); lock != tc.want {
				t.Errorf("lock = %d, want %d", lock, tc.want)
			}
		})
	}
}
