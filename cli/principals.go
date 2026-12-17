package cli

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/PMGCorp/zoidberg/store"
)

// principals say which AWS principals the shared policy's rules mean. A name
// in a rule's groups is one of the policy's principals groups, and a name in
// its users is a pattern on the principal's own identifier, the UserId that
// AWS answers with: for a role session the role's ID, a colon and the session
// name.
//
//	"principals": {"ops": ["AROAEXAMPLE:*"], "leads": ["AIDAEXAMPLE", "AROAPINNED:carol@acme.example"]},
//	"pinned_roles": ["AROAPINNED"]
//
// The part before the colon is a role's own ID, which AWS assigns and nobody
// can retype, so it is written out. The session name after it is chosen by
// whoever assumes the role, unless the role's trust policy fixes it, so a
// pattern may name a session only of a role listed in pinned_roles; for any
// other role it is "*", and every session of the role counts.
type principals struct {
	groups map[string][]string
	pinned []string
}

// awsID is what a role's or an IAM user's own identifier looks like: capital
// letters and digits. A login name isn't one, and a pattern with one in it
// would match nobody.
var awsID = regexp.MustCompile(`^[A-Z0-9]+$`)

// accountNumber is an AWS account's number, which is not a role's ID.
var accountNumber = regexp.MustCompile(`^[0-9]{12}$`)

// A pattern matches a whole UserId, case-sensitively, with no regular
// expressions. "*" stands for any run of characters, none included, that has
// no ":" and no "/"; every other character stands for itself.
func matchUserID(pattern, id string) bool {
	star := strings.IndexByte(pattern, '*')
	if star < 0 {
		return pattern == id
	}
	head, rest := pattern[:star], pattern[star+1:]
	after, ok := strings.CutPrefix(id, head)
	if !ok {
		return false
	}
	for i := 0; ; i++ {
		if matchUserID(rest, after[i:]) {
			return true
		}
		if i == len(after) || after[i] == ':' || after[i] == '/' {
			return false
		}
	}
}

// roleOf is the part of a UserId that names the role, or the whole of one that
// has no session (an IAM user's).
func roleOf(id string) string {
	role, _, _ := strings.Cut(id, ":")
	return role
}

// check refuses principals that can't mean what they say.
func (p *principals) check() error {
	if len(p.groups) == 0 {
		return errors.New("principals is empty: name the groups the rules mean, or leave it out")
	}
	for _, r := range p.pinned {
		if accountNumber.MatchString(r) {
			return fmt.Errorf("pinned_roles: %q is an account number, not a role's ID", r)
		}
		if !awsID.MatchString(r) {
			return fmt.Errorf("pinned_roles: %q isn't a role's ID (write the part before the colon, such as AROAEXAMPLE)", r)
		}
	}
	for name, patterns := range p.groups {
		if !targetName.MatchString(name) {
			return fmt.Errorf("principals: group %q: use lowercase letters, digits and '-', starting with a letter or digit", name)
		}
		if len(patterns) == 0 {
			return fmt.Errorf("principals: group %s is empty, which would match nobody", name)
		}
		for _, pat := range patterns {
			if err := p.checkPattern(pat); err != nil {
				return fmt.Errorf("principals: group %s: %w", name, err)
			}
		}
	}
	return nil
}

// checkPattern refuses a pattern that doesn't say which role, or that names a
// session of a role whose sessions anyone may name.
func (p *principals) checkPattern(pat string) error {
	if pat == "" || strings.ContainsFunc(pat, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return fmt.Errorf("%q isn't an identifier pattern", pat)
	}
	role, session, hasSession := strings.Cut(pat, ":")
	switch {
	case !awsID.MatchString(role):
		return fmt.Errorf("%q: the part before the colon is a role's own ID or an IAM user's, written out (capital letters and digits, such as AROAEXAMPLE), not a login name", pat)
	case accountNumber.MatchString(role):
		return fmt.Errorf("%q: %s is an account number, which a federated user's ID also starts with and whose name the caller chooses; write a role's or an IAM user's own ID", pat, role)
	case !hasSession || session == "*" || slices.Contains(p.pinned, role):
		return nil
	}
	return fmt.Errorf("%q names a session of role %s, and whoever assumes a role names the session unless its trust policy fixes it: write %s:*, or list %s in pinned_roles if the trust policy does", pat, role, role, role)
}

// in reports whether the principal with this UserId is in the group.
func (p *principals) in(group, id string) bool {
	return slices.ContainsFunc(p.groups[group], func(pat string) bool { return matchUserID(pat, id) })
}

// of lists the groups the principal with this UserId is in.
func (p *principals) of(id string) []string {
	var out []string
	for name := range p.groups {
		if p.in(name, id) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// samePerson reports whether two UserIds are one person for the rules that want
// another: the sessions of a role anyone may assume are one, since whoever holds
// one can open another, and only a pinned role's sessions are told apart. Two
// roles are two people even when one human holds both.
func (p *principals) samePerson(a, b string) bool {
	if roleOf(a) != roleOf(b) {
		return false
	}
	return a == b || !slices.Contains(p.pinned, roleOf(a))
}

// checkRules refuses a rule of a policy with principals that can't mean what it
// says: a group that principals doesn't have, a user that isn't an identifier
// pattern, or nobody where someone is needed; and rules.approve, which waits
// for approvals that are kept under their writer's key. A confirm rule may name nobody,
// which means anyone but the person running the step.
func (p *principals) checkRules(r *rules) error {
	if r == nil {
		return nil
	}
	for i, g := range r.Run {
		if err := p.checkWho(fmt.Sprintf("rules.run[%d]", i+1), g.Users, g.Groups); err != nil {
			return err
		}
	}
	if r.Approve != nil {
		return errors.New("rules.approve can't be decided by identity yet: with principals, a policy has rules.run, rules.confirm and rules.override_window")
	}
	for i, c := range r.Confirm {
		if err := p.checkNames(fmt.Sprintf("rules.confirm[%d]", i+1), c.Users, c.Groups); err != nil {
			return err
		}
	}
	if r.OverrideWindow != nil {
		return p.checkWho("rules.override_window", r.OverrideWindow.Users, r.OverrideWindow.Groups)
	}
	return nil
}

// checkWho is checkNames for a rule that must name someone.
func (p *principals) checkWho(where string, users, groups []string) error {
	if len(users)+len(groups) == 0 {
		return fmt.Errorf("%s: name at least one user or group (an empty list would let nobody)", where)
	}
	return p.checkNames(where, users, groups)
}

// checkNames refuses a group that principals doesn't have and a user that isn't
// an identifier pattern.
func (p *principals) checkNames(where string, users, groups []string) error {
	for _, g := range groups {
		if _, ok := p.groups[g]; !ok {
			return fmt.Errorf("%s: group %q isn't in principals, so it would match nobody", where, g)
		}
	}
	for _, u := range users {
		if err := p.checkPattern(u); err != nil {
			return fmt.Errorf("%s: users: %w", where, err)
		}
	}
	return nil
}

// A principal is who AWS says the tool's credentials belong to, as the rules
// of a target that principals govern see them.
type principal struct {
	id     store.CallerIdentity
	groups []string
}

// allows reports whether the principal is in who, a user pattern or a group.
func (pr *principal) allows(w who) bool {
	return slices.ContainsFunc(w.Users, func(pat string) bool { return matchUserID(pat, pr.id.UserID) }) ||
		slices.ContainsFunc(w.Groups, func(g string) bool { return slices.Contains(pr.groups, g) })
}
