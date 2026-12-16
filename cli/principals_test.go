package cli

import "testing"

func TestMatchUserID(t *testing.T) {
	for _, c := range []struct {
		pattern, id string
		want        bool
	}{
		{"AROAEXAMPLE:*", "AROAEXAMPLE:alice", true},
		{"AROAEXAMPLE:*", "AROAEXAMPLE:", true},
		{"AROAEXAMPLE:*", "AROAEXAMPLEX:alice", false}, // a longer role ID
		{"AROAEXAMPLE:*", "AROAOTHER:alice", false},    // another role
		{"AROAEXAMPLE:*", "aroaexample:alice", false},  // case
		{"AROAEXAMPLE:*", "AROAEXAMPLE", false},
		{"AROAEXAMPLE:*", "AROAEXAMPLE:a:b", false},   // * doesn't cross :
		{"AROAEXAMPLE:*", "AROAEXAMPLE:a/b", false},   // or /
		{"AROAEXAMPLE:*", "AROAEXAMPLE:alice ", true}, // anything else, for an unpinned role's session
		{"AROAPIN:carol@acme.example", "AROAPIN:carol@acme.example", true},
		{"AROAPIN:carol@acme.example", "AROAPIN:carol@acme.example.evil", false},
		{"AROAPIN:carol@acme.example", "AROAPIN:CAROL@acme.example", false},
		{"AROAPIN:*@acme.example", "AROAPIN:carol@acme.example", true},
		{"AROAPIN:*@acme.example", "AROAPIN:carol@evil.example", false},
		{"AROAPIN:*@acme.example", "AROAPIN:a:b@acme.example", false},
		{"AIDAEXAMPLE", "AIDAEXAMPLE", true},
		{"AIDAEXAMPLE", "AIDAEXAMPLE2", false},
		{"A*b", "A:b", false}, // a * does not cross the colon
		{"A*b", "AXb", true},
		{"*", "x", true},
		{"*", "x:y", false},
		{"a*b*c", "aXbYc", true},
		{"a*b*c", "aXbYd", false},
	} {
		if got := matchUserID(c.pattern, c.id); got != c.want {
			t.Errorf("matchUserID(%q, %q) = %v, want %v", c.pattern, c.id, got, c.want)
		}
	}
}

func TestPrincipalsCheck(t *testing.T) {
	ok := func(p *principals) {
		t.Helper()
		if err := p.check(); err != nil {
			t.Errorf("%+v: %v", p, err)
		}
	}
	bad := func(why string, p *principals) {
		t.Helper()
		if err := p.check(); err == nil {
			t.Errorf("%s: accepted %+v", why, p)
		}
	}
	ok(&principals{groups: map[string][]string{"ops": {"AROAEXAMPLE:*"}, "leads": {"AIDAEXAMPLE", "AROAPIN:carol@acme.example"}}, pinned: []string{"AROAPIN"}})
	bad("none", &principals{})
	bad("empty group", &principals{groups: map[string][]string{"ops": {}}})
	bad("a session of a role anyone may assume", &principals{groups: map[string][]string{"ops": {"AROAEXAMPLE:alice"}}})
	bad("a wildcard in the session of an unpinned role", &principals{groups: map[string][]string{"ops": {"AROAEXAMPLE:a*"}}})
	bad("a login name", &principals{groups: map[string][]string{"ops": {"alice"}}})
	bad("a wildcard role", &principals{groups: map[string][]string{"ops": {"AROA*:*"}}})
	bad("no role", &principals{groups: map[string][]string{"ops": {":alice"}}})
	bad("a space", &principals{groups: map[string][]string{"ops": {"AROAEXAMPLE:a b"}}})
	bad("a group name that is not one", &principals{groups: map[string][]string{"Ops": {"AROAEXAMPLE:*"}}})
	bad("a pinned role with a colon", &principals{groups: map[string][]string{"ops": {"AROAEXAMPLE:*"}}, pinned: []string{"AROAEXAMPLE:x"}})
	bad("an account number as the role", &principals{groups: map[string][]string{"ops": {"123456789012:*"}}})
	bad("an account number as an IAM user", &principals{groups: map[string][]string{"ops": {"123456789012"}}})
	bad("an account number pinned", &principals{groups: map[string][]string{"ops": {"AROAEXAMPLE:*"}}, pinned: []string{"123456789012"}})
	bad("a pinned login name", &principals{groups: map[string][]string{"ops": {"AROAEXAMPLE:*"}}, pinned: []string{"alice"}})
}

func TestSamePerson(t *testing.T) {
	p := &principals{pinned: []string{"AROAPIN"}}
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"AROAX:a", "AROAX:a", true},
		{"AROAX:a", "AROAX:b", true},  // two sessions of a role anyone may assume: one person
		{"AROAX:a", "AROAY:a", false}, // two roles: two people, even for one human
		{"AROAPIN:carol", "AROAPIN:carol", true},
		{"AROAPIN:carol", "AROAPIN:dave", false}, // a pinned role's sessions are people
		{"AIDAX", "AIDAX", true},
		{"AIDAX", "AIDAY", false},
		{"AROAX:a", "AROAXY:a", false}, // a longer role ID
	} {
		if got := p.samePerson(c.a, c.b); got != c.want {
			t.Errorf("samePerson(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
