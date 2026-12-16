package cli

import (
	"fmt"
	"strconv"
	"strings"
)

// A semver is a version such as v1.4.0 or v1.4.1-0.20261216-abc, the form
// --version has for a release or for a build go install made.
type semver struct {
	nums [3]int
	pre  []string // the dot-separated parts after the first "-", none for a release
}

// parseSemver reads v1.2.3, with an optional -pre-release and +build part. The
// leading v is needed: it is what --version prints and what go install records.
func parseSemver(s string) (semver, bool) {
	var v semver
	rest, ok := strings.CutPrefix(s, "v")
	if !ok {
		return v, false
	}
	rest, _, _ = strings.Cut(rest, "+")
	core, pre, hasPre := strings.Cut(rest, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || p != strconv.Itoa(n) {
			return v, false
		}
		v.nums[i] = n
	}
	if hasPre {
		if pre == "" {
			return v, false
		}
		v.pre = strings.Split(pre, ".")
	}
	return v, true
}

// less says v is an older version than w. A pre-release is older than the
// release it leads to, and the parts of one are compared as semver says:
// numbers by value and before words.
func (v semver) less(w semver) bool {
	for i := range v.nums {
		if v.nums[i] != w.nums[i] {
			return v.nums[i] < w.nums[i]
		}
	}
	switch {
	case len(v.pre) == 0:
		return false
	case len(w.pre) == 0:
		return true
	}
	for i := 0; i < len(v.pre) && i < len(w.pre); i++ {
		a, b := v.pre[i], w.pre[i]
		an, aerr := strconv.Atoi(a)
		bn, berr := strconv.Atoi(b)
		switch {
		case aerr == nil && berr == nil && an != bn:
			return an < bn
		case aerr == nil && berr != nil:
			return true
		case aerr != nil && berr == nil:
			return false
		case a != b:
			return a < b
		}
	}
	return len(v.pre) < len(w.pre)
}

// oldBuild says why a run by the build whose --version is build is not allowed
// on a target that needs min or later, "" when it is. A build can't show it is
// new enough when it has no version, was made from a checkout with changes, or
// has a version that isn't a number such as v1.4.0: those are refused too.
func oldBuild(tool, target, build, min string) string {
	have := fmt.Sprintf("%s is build %s", tool, printableBuild(build))
	need := fmt.Sprintf("target %s needs build %s or later (min_build in the targets file)", target, min)
	v, ok := parseSemver(build)
	switch {
	case strings.HasPrefix(build, "("):
		return fmt.Sprintf("%s, which has no version, so it can't show it is new enough; %s: install a release, or build the tool from a commit or with its version set", have, need)
	case strings.Contains(build, "+dirty"):
		return fmt.Sprintf("%s, made from a checkout with local changes, so it can't show it is the code its version names; %s: install a release, or build from a clean checkout", have, need)
	case !ok:
		return fmt.Sprintf("%s, which isn't a version such as v1.4.0 that can be compared; %s: set the version the tool is built with to one", have, need)
	}
	m, _ := parseSemver(min)
	if v.less(m) {
		return fmt.Sprintf("%s, which is older; %s: update the tool (install the latest release, or rebuild it from the current source) and run it again", have, need)
	}
	return ""
}

func printableBuild(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}
