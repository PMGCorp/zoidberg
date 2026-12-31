// Package standing is how the command line asks which runs in an audit log have
// changes that are still there, by the rules the engine reverts by.
package standing

import "time"

// A Tracker follows one audit log, line by line.
type Tracker interface {
	Line(data []byte)
	// First is when the run made its first change, or zero when it made none.
	First(run string) time.Time
	// Standing gives, for each run with a change that no revert has undone,
	// when the last of those was made.
	Standing() map[string]time.Time
}

// New gives a Tracker. The engine sets it.
var New func() Tracker
