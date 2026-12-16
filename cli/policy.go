package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/store"
)

// PolicyLocation says where a team keeps its shared policy and its state, for
// a tool built to take the guarding part of its targets from there: the rules,
// windows, require_* settings and min_build that the targets file would
// otherwise set on each machine, where --config could swap them.
//
// A tool's main package sets SharedPolicy next to Version, so the address is in
// the build, not in a file an engineer can edit. Both fields are JSON objects of
// the shape the targets file's "state" member has, one store by kind, and the
// kind's package must be imported, as for state (s3store for "s3"):
//
//	cli.SharedPolicy = &cli.PolicyLocation{
//		State:  `{"s3": {"bucket": "acme-ops-state", "prefix": "pgops"}}`,
//		Policy: `{"s3": {"bucket": "acme-ops-state", "prefix": "pgops-policy"}}`,
//	}
//
// Policy is read but never written by the tool, so the people who run it need
// no right to write there: see docs/guides/teams.md.
type PolicyLocation struct {
	// State is where the runs of the targets the policy governs keep their
	// state, locks and history: a run that changes one is refused if its state
	// would be kept anywhere else.
	State string
	// Policy is where the policy is: the object policy.json in the store.
	Policy string
	// Observe makes the tool read the policy and only say where the targets
	// file's guard differs from it: nothing is governed or refused. It is for
	// the weeks before a team turns the policy on, and it is set here, in the
	// build, so that a targets file can't switch the policy off.
	Observe bool
}

// SharedPolicy is the team's shared policy, or nil for a tool that has none,
// which nothing then changes for.
var SharedPolicy *PolicyLocation

// A sharedPolicy is what was read from the policy location, once per process.
type sharedPolicy struct {
	where   string // where it was read from, for a message
	version string // the store's version of the object and a short hash of its text; "" when not read
	closed  bool   // every target must be in the policy
	observe bool   // read, not enforced
	// identity is set when the policy asks the runs it governs to record who AWS
	// says they are; stsEndpoint is where to ask, or "" for the regional one.
	identity    bool
	stsEndpoint string
	// principals is set when the policy's rules are about who AWS says runs the
	// tool; nil when they are about login names.
	principals *principals
	targets    map[string]*target
	err        error // why it wasn't read, or isn't a policy
}

// policyTimeout is how long reading the policy may take.
const policyTimeout = 30 * time.Second

// sharedPolicy returns the policy, read the first time it is asked for, or nil
// when the tool has none.
func (g *globals) sharedPolicy() *sharedPolicy {
	if SharedPolicy == nil {
		return nil
	}
	g.policy.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), policyTimeout)
		defer cancel()
		g.policy.p = readPolicy(ctx, SharedPolicy.Policy, g.params, g.actions)
	})
	return g.policy.p
}

// policyCache holds the policy once read.
type policyCache struct {
	once sync.Once
	p    *sharedPolicy
}

func readPolicy(ctx context.Context, where string, params map[string]bool, actions map[string][]Param) *sharedPolicy {
	p := &sharedPolicy{where: where, observe: SharedPolicy != nil && SharedPolicy.Observe}
	kind, settings, err := oneStore(where)
	if err != nil {
		p.err = fmt.Errorf("the tool's built-in policy location: %w", err)
		return p
	}
	r, err := store.OpenPolicy(ctx, kind, settings)
	if err != nil {
		p.err = err
		return p
	}
	p.where = r.String()
	data, version, err := r.ReadPolicy(ctx)
	switch {
	case errors.Is(err, store.ErrNotExist):
		p.err = errors.New("there is no policy there")
		return p
	case err != nil:
		p.err = err
		return p
	}
	if len(data) > store.MaxPolicySize {
		p.err = fmt.Errorf("it isn't a policy: %w", store.ErrPolicyTooLarge)
		return p
	}
	var f struct {
		Closed      bool                `json:"closed"`
		Identity    string              `json:"identity"`
		STSEndpoint string              `json:"sts_endpoint"`
		Principals  map[string][]string `json:"principals"`
		PinnedRoles []string            `json:"pinned_roles"`
		Targets     map[string]*target  `json:"targets"`
	}
	if err := json.Unmarshal(data, &f, json.RejectUnknownMembers(true)); err != nil {
		p.err = fmt.Errorf("it isn't a policy: %w", err)
		return p
	}
	if err := checkIdentity(f.Identity, f.STSEndpoint); err != nil {
		p.err = fmt.Errorf("it isn't a policy: %w", err)
		return p
	}
	var pr *principals
	if f.Principals != nil || f.PinnedRoles != nil {
		pr = &principals{groups: f.Principals, pinned: f.PinnedRoles}
		switch {
		case f.Identity != "sts":
			p.err = errors.New("it isn't a policy: principals and pinned_roles are about who AWS says runs the tool, so they need \"identity\": \"sts\"")
		default:
			if err := pr.check(); err != nil {
				p.err = fmt.Errorf("it isn't a policy: %w", err)
			}
		}
		if p.err != nil {
			return p
		}
	}
	for name, t := range f.Targets {
		if t != nil && t.Rules != nil {
			t.Rules.ids = pr
		}
		switch {
		case !targetName.MatchString(name):
			p.err = fmt.Errorf("it isn't a policy: target %q: use lowercase letters, digits and '-', starting with a letter or digit", name)
		case t == nil:
			p.err = fmt.Errorf("it isn't a policy: target %s is null", name)
		case len(t.Settings) > 0 || len(t.Secrets) > 0:
			p.err = fmt.Errorf("it isn't a policy: target %s has settings or secrets, which stay in the targets file of each machine; the policy has only the rules", name)
		case pr != nil && t.RequirePlan:
			p.err = fmt.Errorf("it isn't a policy: target %s has require_plan, and with principals who may approve a plan can't be decided by identity yet", name)
		default:
			if err := checkTarget(name, t, params, withNamed(actions, t)); err != nil {
				p.err = fmt.Errorf("it isn't a policy: %w", err)
			}
		}
		if p.err != nil {
			return p
		}
	}
	sum := sha256.Sum256(data)
	p.version = "sha256:" + hex.EncodeToString(sum[:])[:12]
	if version != "" {
		p.version = version + " " + p.version
	}
	p.closed, p.targets = f.Closed, f.Targets
	p.identity, p.stsEndpoint, p.principals = f.Identity == "sts", f.STSEndpoint, pr
	return p
}

// checkIdentity refuses an identity member that can't mean what it says: only
// "sts" is known, and the endpoint to ask is an address that is asked over TLS,
// since a name given over a plain connection can be made up on the way.
func checkIdentity(identity, endpoint string) error {
	switch {
	case identity != "" && identity != "sts":
		return fmt.Errorf("identity %q: the only way to find who someone is so far is \"sts\"", identity)
	case endpoint != "" && identity == "":
		return errors.New("sts_endpoint is given without \"identity\": \"sts\"")
	case endpoint == "":
		return nil
	}
	u, err := url.Parse(endpoint)
	switch {
	case err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "":
		return fmt.Errorf("sts_endpoint %q: give an https address, such as https://vpce-0abc.sts.eu-west-1.vpce.amazonaws.com; the answer says who someone is, so it is asked over TLS", endpoint)
	}
	return nil
}

// withNamed is actions with each action path the policy names for the target
// added, so that a policy can name an action that a build older than the policy
// doesn't have: one policy is shared by every build in use. Such an entry can
// never apply in that build, so it loosens nothing; what is malformed (spacing,
// a duration, an unknown member) is still refused.
func withNamed(actions map[string][]Param, t *target) map[string][]Param {
	all := maps.Clone(actions)
	if all == nil {
		all = map[string][]Param{}
	}
	add := func(paths ...string) {
		for _, a := range paths {
			if _, ok := all[a]; !ok {
				all[a] = nil
			}
		}
	}
	add(t.Standard...)
	for a := range t.RecoveryTime {
		add(a)
	}
	if t.Rules != nil {
		for _, g := range t.Rules.Run {
			add(g.Actions...)
		}
		for _, c := range t.Rules.Confirm {
			add(c.Actions...)
		}
	}
	return all
}

// oneStore reads a JSON object of the shape of the targets file's "state"
// member: one store, by kind, and its settings.
func oneStore(text string) (kind string, settings []byte, err error) {
	var m map[string]jsontext.Value
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		return "", nil, err
	}
	if len(m) != 1 {
		return "", nil, fmt.Errorf("name one store, not %d", len(m))
	}
	for k, v := range m {
		return k, []byte(v), nil
	}
	return "", nil, nil
}

// applyPolicy makes each target of the policy's that the config has the policy's:
// its guard (everything but its settings and secrets) replaces the local one. A
// local value that differs is ignored, and is named, so that explain and config
// show can say so. Targets that are already governed are left as they are.
func (c *config) applyPolicy(p *sharedPolicy) {
	if p == nil || p.err != nil {
		return
	}
	for name, pt := range p.targets {
		local := c.Targets[name]
		if local == nil || local.policy != nil || local.observed != nil {
			continue
		}
		if p.observe {
			local.observed = p
			local.differs = differences(name, local, pt)
			continue
		}
		merged := *pt
		merged.Settings, merged.Secrets = local.Settings, local.Secrets
		merged.name = name
		merged.policy = p
		merged.ignored = ignoredGuard(local, pt)
		c.Targets[name] = &merged
	}
}

// guardFields are the members of a target that the policy sets, with how to
// tell that two targets differ in each.
var guardFields = []struct {
	name string
	get  func(*target) any
}{
	{"production", func(t *target) any { return t.Production }},
	{"confirm", func(t *target) any { return t.Confirm }},
	{"require_reason", func(t *target) any { return t.RequireReason }},
	{"require_change", func(t *target) any { return t.RequireChange }},
	{"change_pattern", func(t *target) any { return t.ChangePattern }},
	{"min_build", func(t *target) any { return t.MinBuild }},
	{"webhook", func(t *target) any { return t.Webhook }},
	{"windows", func(t *target) any { return t.Windows }},
	{"require_plan", func(t *target) any { return t.RequirePlan }},
	{"standard", func(t *target) any { return t.Standard }},
	{"recovery_time", func(t *target) any { return t.RecoveryTime }},
	{"plan_expires_after", func(t *target) any { return t.PlanExpiresAfter }},
	{"rules", func(t *target) any { return t.Rules }},
}

// ignoredGuard names the guard members that the local target sets to something
// other than the policy does.
func ignoredGuard(local, policy *target) []string {
	var names []string
	for _, f := range guardFields {
		l, p := f.get(local), f.get(policy)
		if !reflect.ValueOf(l).IsZero() && !reflect.DeepEqual(l, p) {
			names = append(names, f.name)
		}
	}
	return names
}

// differences says, for each guard member, where the local target is not what the
// policy has: what enforcing the policy would change for it.
func differences(name string, local, policy *target) []string {
	var lines []string
	for _, d := range guardDiffs(name, local, policy) {
		lines = append(lines, d.String())
	}
	return lines
}

// guardValue is a guard member's value for a message.
func guardValue(v any) string {
	if reflect.ValueOf(v).IsZero() {
		return "nothing"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	var x any
	if json.Unmarshal(b, &x) != nil {
		return string(b)
	}
	if x = prune(x); x == nil {
		return "nothing"
	}
	b, err = json.Marshal(x, json.Deterministic(true))
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// observeNotes are the lines a command says about a target when the tool only
// observes its shared policy: where enforcing would change the target's guard,
// and that the target is not in a closed policy.
func (g *globals) observeNotes(t *target) []string {
	p := g.sharedPolicy()
	if p == nil || !p.observe {
		return nil
	}
	if p.err != nil {
		return []string{policyUnreadable(p)}
	}
	switch {
	case t == nil:
		return nil
	case t.observed != nil:
		notes := slices.Clone(t.differs)
		if why := g.stateMismatch(); why != "" {
			notes = append(notes, stateWould(t.name, why))
		}
		return notes
	case p.closed:
		return []string{fmt.Sprintf("target %s is not in the shared policy (%s), which is closed: enforcing it would refuse runs against it", t.name, p.where)}
	}
	return nil
}

// identityNotes say, for a run of an action on a target the tool only observes,
// when enforcing a policy with principals would decide differently from the
// targets file's rules about login names: the rules of the target in the policy
// are asked as the identity AWS gave, and the file's as the login name.
func (g *globals) identityNotes(t *target, action string, outsideWindow bool) []string {
	p := g.sharedPolicy()
	if p == nil || !p.observe || p.err != nil || p.principals == nil || t == nil || t.observed == nil {
		return nil
	}
	pt := p.targets[t.name]
	if pt == nil || pt.Rules == nil {
		return nil
	}
	ids, names := g.whoAmI(), whoAmI()
	checks := []struct{ what, would, now string }{{"this run", ids.run(pt, action), names.run(t, action)}}
	if outsideWindow {
		checks = append(checks, struct{ what, would, now string }{"this run outside the window", ids.override(pt), names.override(t)})
	}
	var notes []string
	for _, c := range checks {
		switch {
		case (c.would == "") == (c.now == ""):
		case c.would != "":
			notes = append(notes, fmt.Sprintf("target %s: enforcing the shared policy would refuse %s: %s", t.name, c.what, c.would))
		default:
			notes = append(notes, fmt.Sprintf("target %s: enforcing the shared policy would allow %s, which the targets file's rules refuse: %s", t.name, c.what, c.now))
		}
	}
	return notes
}

// stateWould says that enforcing the policy would refuse a target's runs for where
// this machine keeps its state.
func stateWould(name, why string) string {
	return fmt.Sprintf("target %s: enforcing the shared policy would refuse its runs: %s", name, why)
}

// policyUnreadable says the policy could not be read, and what that means.
func policyUnreadable(p *sharedPolicy) string {
	s := fmt.Sprintf("the shared policy at %s could not be read (%s)", p.where, p.err)
	if p.observe {
		return s + "; the tool only observes it, so the targets file is used"
	}
	return s + "; a run that changes something is refused until it can be read"
}

// policyNote says, for config show and rules explain, that the target's guard is
// the shared policy's.
func (t *target) policyNote() string {
	if t == nil || t.policy == nil {
		return ""
	}
	s := fmt.Sprintf("the rules of target %s come from the shared policy (%s, version %s)", t.name, t.policy.where, t.policy.version)
	if len(t.ignored) > 0 {
		s += "; the targets file's own " + strings.Join(t.ignored, ", ") + " is ignored"
	}
	return s
}

// policyVersion is the version of the shared policy that governs the target, "" if none does.
func (t *target) policyVersion() string {
	switch {
	case t == nil:
		return ""
	case t.policy != nil:
		return t.policy.version
	case t.observed != nil:
		return "observed " + t.observed.version
	}
	return ""
}

// policyGate is what the policy says about a run, for runStops.
type policyGate struct {
	p *sharedPolicy
	// idErr is why AWS could not say who the run's credentials are, when the
	// policy asks for it.
	idErr error
	// stateWhy is why the run's state wouldn't be kept in the team's store, "" when it would.
	stateWhy string
}

// policyGateOf is what runStops needs to know of the policy, nil for a tool
// without one.
func (g *globals) policyGate() *policyGate {
	if SharedPolicy == nil {
		return nil
	}
	pg := &policyGate{p: g.sharedPolicy(), stateWhy: g.stateMismatch()}
	_, pg.idErr = g.caller()
	return pg
}

// policyStops are what the shared policy keeps a run that changes something from.
func policyStops(in *policyGate, t *target) []stop {
	if in == nil {
		return nil
	}
	p := in.p
	if p.observe {
		return nil
	}
	switch {
	case p.err != nil:
		return []stop{{ExitPolicy, "policy", fmt.Sprintf("the shared policy at %s can't be used: %v; runs that change something are refused until it can be read (a dry run, check and the commands that only read are not)", p.where, p.err), false}}
	case t == nil && p.closed:
		return []stop{{ExitPolicy, "policy", fmt.Sprintf("the shared policy (%s) is closed, so a run must be against a target it lists: give --target", p.where), false}}
	case t != nil && t.policy == nil && p.closed:
		return []stop{{ExitPolicy, "policy", fmt.Sprintf("target %s is not in the shared policy (%s), which is closed: every target must be in it, so ask whoever keeps the policy to add it", t.name, p.where), false}}
	case t != nil && t.policy != nil && in.stateWhy != "":
		return []stop{{ExitPolicy, "policy", fmt.Sprintf("target %s is governed by the shared policy, which needs its runs kept in the team's store: %s", t.name, in.stateWhy), false}}
	case t != nil && t.policy != nil && in.idErr != nil:
		return []stop{{ExitPolicy, "policy", fmt.Sprintf("target %s is governed by the shared policy, which records who runs it, and AWS could not say who this is: %v; runs that change something are refused until it can (a dry run, check and the commands that only read are not)", t.name, in.idErr), false}}
	}
	return nil
}

// callerCache holds who AWS says the tool's credentials are, asked once.
type callerCache struct {
	once sync.Once
	id   *store.CallerIdentity
	err  error
}

// identityTimeout is how long asking AWS who this is may take.
const identityTimeout = 30 * time.Second

// caller is who AWS says the credentials of the team's store are, when the
// shared policy asks for it and could be read; nil with no error when it
// doesn't. It asks once. The credentials are the ones the state's store uses,
// from the address the tool was built with, not from the targets file.
func (g *globals) caller() (*store.CallerIdentity, error) {
	p := g.sharedPolicy()
	if p == nil || p.err != nil || !p.identity {
		return nil, nil
	}
	c := g.callers
	c.once.Do(func() {
		kind, settings, err := oneStore(SharedPolicy.State)
		if err != nil {
			c.err = fmt.Errorf("the tool's built-in state location: %w", err)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), identityTimeout)
		defer cancel()
		id, err := store.FindIdentity(ctx, kind, settings, p.stsEndpoint)
		if err != nil {
			c.err = err
			return
		}
		c.id = &id
	})
	if c.err == nil && c.id != nil {
		engine.SetCaller(engine.Caller{Identity: c.id.ARN, UserID: c.id.UserID, Account: c.id.Account})
	}
	return c.id, c.err
}

// identityNote says that the policy asks who runs the tool and AWS could not
// say, for the commands that carry on without it: a run that changes something
// of a governed target is refused for it, and the others are told.
func (g *globals) identityNote() string {
	if _, err := g.caller(); err != nil {
		return fmt.Sprintf("the shared policy records who runs the tool, and AWS could not say who this is: %v; a run that changes something of a target it governs is refused until it can", err)
	}
	return ""
}

// stateMismatch says why a run's state wouldn't be kept in the store the tool
// was built with, or "" when it would.
func (g *globals) stateMismatch() string {
	if SharedPolicy == nil {
		return ""
	}
	want, wantSettings, err := oneStore(SharedPolicy.State)
	if err != nil {
		return "the tool's built-in state location is wrong: " + err.Error()
	}
	if *g.stateDir != "" {
		return "--state-dir is given, so the state, lock and history would be kept in a directory, not in the team's store"
	}
	kind, settings, err := g.stateSetting()
	switch {
	case err != nil:
		return err.Error()
	case kind == "":
		return "the targets file has no state member, so the state, lock and history would be kept in a directory, not in the team's store"
	}
	if kind != want || bucketPrefix(settings) != bucketPrefix(wantSettings) {
		return fmt.Sprintf("the targets file keeps state in %s, not in the team's store, %s", describeStore(kind, settings), describeStore(want, wantSettings))
	}
	return ""
}

// bucketPrefix is the bucket and prefix of a store's settings.
func bucketPrefix(settings []byte) [2]string {
	var s struct {
		Bucket string `json:"bucket"`
		Prefix string `json:"prefix"`
	}
	_ = json.Unmarshal(settings, &s, json.RejectUnknownMembers(false))
	return [2]string{s.Bucket, strings.Trim(s.Prefix, "/")}
}

func describeStore(kind string, settings []byte) string {
	bp := bucketPrefix(settings)
	return fmt.Sprintf("%s bucket %q prefix %q", kind, bp[0], bp[1])
}

// useBuiltInState uses the state settings the tool was built with, when the
// file's name the same bucket and prefix: the file's endpoint is not trusted.
func (g *globals) builtInState() (kind string, settings []byte, ok bool) {
	if SharedPolicy == nil || *g.stateDir != "" || g.stateMismatch() != "" {
		return "", nil, false
	}
	kind, settings, err := oneStore(SharedPolicy.State)
	return kind, settings, err == nil
}
