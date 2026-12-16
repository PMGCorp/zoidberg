package store

import (
	"context"
	"fmt"
	"sync"
)

// A CallerIdentity is who a store's credentials belong to, as the service that
// issued them says.
type CallerIdentity struct {
	// ARN names the principal, for people to read.
	ARN string
	// UserID is the service's own identifier of it, which nobody can retype:
	// for a role session, the role's ID, a colon and the session name.
	UserID string
	// Account is the account it belongs to.
	Account string
}

// An IdentityFinder asks the service behind a store of its kind who the
// credentials its settings use belong to. endpoint is the address to ask at,
// or "" for the service's own.
type IdentityFinder func(ctx context.Context, settings []byte, endpoint string) (CallerIdentity, error)

var (
	identityMu      sync.Mutex
	identityFinders = map[string]IdentityFinder{}
)

// RegisterIdentity makes a kind of store able to say who its credentials are,
// as Register does for state.
func RegisterIdentity(kind string, find IdentityFinder) {
	identityMu.Lock()
	defer identityMu.Unlock()
	if _, dup := identityFinders[kind]; dup {
		panic("store: the identity of " + kind + " registered twice")
	}
	identityFinders[kind] = find
}

// FindIdentity asks who the credentials of a store of a registered kind are.
func FindIdentity(ctx context.Context, kind string, settings []byte, endpoint string) (CallerIdentity, error) {
	identityMu.Lock()
	find := identityFinders[kind]
	identityMu.Unlock()
	if find == nil {
		return CallerIdentity{}, fmt.Errorf("a store of kind %q can't say who its credentials are: only s3, whose main package must import github.com/PMGCorp/zoidberg/s3store", kind)
	}
	return find(ctx, settings, endpoint)
}
