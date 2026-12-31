package cli

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/PMGCorp/zoidberg/internal/lockleft"
	"github.com/PMGCorp/zoidberg/store"
)

// releaseRefused is a Dir whose locks say on Close that they may be left.
type releaseRefused struct{ store.Dir }

func (d releaseRefused) Lock(ctx context.Context) (store.Lease, error) {
	l, err := d.Dir.Lock(ctx)
	if err != nil {
		return nil, err
	}
	return refusedLease{l}, nil
}

type refusedLease struct{ store.Lease }

func (l refusedLease) Close() error {
	l.Lease.Close()
	return lockleft.Add(errors.New("refused"), "; its lock may be left")
}

// A revert that is refused under the lock, or stopped there, keeps what letting
// the lock go said.
func TestARefusedRevertSaysItsLockMayBeLeft(t *testing.T) {
	stopped, stop := context.WithCancel(t.Context())
	stop()
	for name, ctx := range map[string]context.Context{"refused": t.Context(), "stopped": stopped} {
		at := filepath.Join(t.TempDir(), "state.json")
		// The history has no such run, so what is read under the lock refuses.
		d := &revertDir{Dir: releaseRefused{store.Files(at, filepath.Join(filepath.Dir(at), "audit.log"))}, rv: &revert{id: "0f9a2c7e"}}
		_, err := d.Lock(ctx)
		if lockleft.Note(err) == "" {
			t.Errorf("%s: %v, want the note", name, err)
		}
		if name == "refused" && lockleft.Note(d.refused) == "" {
			t.Errorf("what is kept of the refusal, %v, has lost the note", d.refused)
		}
	}
}
