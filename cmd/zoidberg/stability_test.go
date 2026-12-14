package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// packageLists reads the two lists of Go packages in docs/stability.md: the
// bullets of the form "- `name`" under "Stable packages:" and under
// "Experimental packages:".
func packageLists(t *testing.T) (stable, experimental []string) {
	t.Helper()
	b, err := os.ReadFile("../../docs/stability.md")
	if err != nil {
		t.Fatal(err)
	}
	item := regexp.MustCompile("^- `([a-z0-9]+)`")
	var into *[]string
	for _, line := range strings.Split(string(b), "\n") {
		switch {
		case line == "Stable packages:":
			into = &stable
		case line == "Experimental packages:":
			into = &experimental
		case strings.HasPrefix(line, "#"):
			into = nil
		default:
			if m := item.FindStringSubmatch(line); m != nil && into != nil {
				*into = append(*into, m[1])
			}
		}
	}
	return stable, experimental
}

// The stable packages are listed twice: on the page that promises them, and in
// the file the api-compat job reads. They must be the same list.
func TestStabilityPageListsTheStablePackagesTheCheckReads(t *testing.T) {
	stable, _ := packageLists(t)
	b, err := os.ReadFile("../../.github/api-stable.txt")
	if err != nil {
		t.Fatal(err)
	}
	checked := strings.Fields(string(b))
	slices.Sort(stable)
	slices.Sort(checked)
	if !slices.Equal(stable, checked) {
		t.Errorf("docs/stability.md lists the stable packages %v but .github/api-stable.txt, which api-compat checks, lists %v: make them the same", stable, checked)
	}
}

// A package someone adds is either promised or experimental, said on purpose.
func TestEveryPackageIsStableOrExperimental(t *testing.T) {
	stable, experimental := packageLists(t)
	if len(stable) == 0 || len(experimental) == 0 {
		t.Fatalf("docs/stability.md: found %d stable and %d experimental packages; expected both lists, as bullets like - `engine`", len(stable), len(experimental))
	}
	entries, err := os.ReadDir("../..")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "cmd" || e.Name() == "examples" || e.Name() == "internal" || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		files, _ := filepath.Glob(filepath.Join("../..", e.Name(), "*.go"))
		for _, f := range files {
			if !strings.HasSuffix(f, "_test.go") {
				found = append(found, e.Name())
				break
			}
		}
	}
	for _, p := range found {
		in := 0
		if slices.Contains(stable, p) {
			in++
		}
		if slices.Contains(experimental, p) {
			in++
		}
		if in != 1 {
			t.Errorf("package %s is on %d of the lists in docs/stability.md, want exactly one (Stable packages or Experimental packages). A new package starts experimental unless it is promised on purpose", p, in)
		}
	}
	for _, p := range slices.Concat(stable, experimental) {
		if !slices.Contains(found, p) {
			t.Errorf("docs/stability.md lists %s, which is not a package of this repository", p)
		}
	}
}
