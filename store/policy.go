package store

import (
	"context"
	"fmt"
	"sync"
)

// MaxPolicySize is the most a shared policy may be, in bytes. A policy is a few
// lines of rules per target; a reader refuses a bigger object without reading
// it all, so a wrong or hostile object can't be pulled into memory.
const MaxPolicySize = 1 << 20

// ErrPolicyTooLarge is what a PolicyReader fails with for an object over MaxPolicySize.
var ErrPolicyTooLarge = fmt.Errorf("the object is larger than %d bytes, which is more than a policy needs", MaxPolicySize)

// A PolicyReader reads a team's shared policy: one object, which the people who
// run the tool may read and not write. It needs less than a Store: no listing,
// no lock, nothing written.
type PolicyReader interface {
	// ReadPolicy returns the policy and its version: the version the store
	// gives the object, or "" when it keeps none. It fails with ErrNotExist
	// when there is no policy.
	ReadPolicy(ctx context.Context) (data []byte, version string, err error)
	// String says where the policy is, for a message.
	String() string
}

// A PolicyOpener opens a PolicyReader from the settings of a store of its kind,
// a JSON object, as an Opener does.
type PolicyOpener func(ctx context.Context, settings []byte) (PolicyReader, error)

var (
	policyMu      sync.Mutex
	policyOpeners = map[string]PolicyOpener{}
)

// RegisterPolicy makes a kind of store able to hold a shared policy, as Register
// does for state.
func RegisterPolicy(kind string, open PolicyOpener) {
	policyMu.Lock()
	defer policyMu.Unlock()
	if _, dup := policyOpeners[kind]; dup {
		panic("store: the policy of " + kind + " registered twice")
	}
	policyOpeners[kind] = open
}

// OpenPolicy opens a PolicyReader of a registered kind.
func OpenPolicy(ctx context.Context, kind string, settings []byte) (PolicyReader, error) {
	policyMu.Lock()
	open := policyOpeners[kind]
	policyMu.Unlock()
	if open == nil {
		return nil, fmt.Errorf("the shared policy is kept in %q, which this tool wasn't built with: its main package must import github.com/PMGCorp/zoidberg/%sstore (as _ \"...\"), then it is built in", kind, kind)
	}
	return open(ctx, settings)
}
