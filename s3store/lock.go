package s3store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"encoding/json/v2"

	"github.com/PMGCorp/zoidberg/internal/lockleft"
	"github.com/PMGCorp/zoidberg/store"
)

// How a lease keeps two runs apart, in numbers (TTL 2 minutes, Renew 30 s, Grace 30 s):
//
//   - The holder renews every Renew, by writing the lock object again, so the
//     server stamps it with its own time. A renewal's request ends, at the
//     latest, TTL/2 after the last one that succeeded began.
//   - The holder stops, with store.ErrLost, when its last successful renewal
//     began more than TTL/2 ago, whatever its renewals are doing, and nothing
//     it writes after that lands. It measures that on both its monotonic
//     clock and its wall clock, so a machine that slept notices too.
//   - Another run takes the lease over only when the lock object is older
//     than TTL+Grace by the server's clock (the Date of the answer, minus
//     the object's Last-Modified), so a wrong clock on any machine changes
//     nothing. The holder has stopped TTL/2+Grace before that, and Last-Modified
//     counts whole seconds, which is under a second of that.
//   - A holder that is suspended and wakes up after another took over, before
//     it notices, is refused by the state's version (see wrapState).

// dir is one action's objects, under base ("prefix/key/").
type dir struct {
	s    *s3Store
	key  string
	base string
}

func (d *dir) String() string { return "s3://" + d.s.bucket + "/" + d.base }

// lockRecord is what the lock object says. Seq changes with each renewal, so
// that the object's version does: a renewal that arrives late can't pass for
// the version a taker saw, nor a taker for the version a renewal saw.
type lockRecord struct {
	Who   string    `json:"who"`
	Token string    `json:"token"`
	Since time.Time `json:"since"`
	Seq   int       `json:"seq"`
}

func (r lockRecord) String() string {
	return fmt.Sprintf("%s, since %s", r.Who, r.Since.Local().Format(time.DateTime))
}

func token() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (d *dir) lockKey() string  { return d.base + "lock" }
func (d *dir) stateKey() string { return d.base + "state.json" }

// errUnreadable is a lock object that isn't a lock record: someone's edit, or
// a different tool's.
var errUnreadable = errors.New("the lock is unreadable")

// readLock reads the lock object: who holds it, its version, and how old it
// is by the server's clock.
func (d *dir) readLock(ctx context.Context) (rec lockRecord, o object, err error) {
	o, err = d.s.getObject(ctx, d.lockKey())
	if err != nil {
		return rec, o, err
	}
	if err := json.Unmarshal(o.data, &rec); err != nil {
		return rec, o, fmt.Errorf("%w: %s (%v); unlock it if nobody holds it", errUnreadable, d, err)
	}
	return rec, o, nil
}

func (d *dir) heldBy(rec lockRecord, o object) error {
	return fmt.Errorf("%w: %s holds %s, renewed %s ago", store.ErrLocked, rec, d, o.age().Round(time.Second))
}

// lapsed says whether a lock object is old enough to take over.
func (s *s3Store) lapsed(o object) bool { return o.age() > s.ttl+s.grace }

// Lock takes the lease: it creates the lock object, or takes over one that
// lapsed. Only one of any number of runs can win either write.
//
// No request of it goes on past TTL/2, since a lease isn't trusted for longer:
// a store that hasn't answered by then is store.ErrNotAnswering.
//
// When it fails it leaves no lock of its own, as far as the store answers in a
// short while, and says so when one may be left. A write that was sent when ctx
// ended may still land, so it isn't cut off there: it is waited for, and the
// lock then let go.
func (d *dir) Lock(ctx context.Context) (store.Lease, error) {
	s := d.s
	rec := lockRecord{Who: s.who, Token: token(), Since: localNow().UTC()}
	body := func() []byte { b, _ := json.Marshal(rec); return b }
	// Taken before the first write, so no later than the start of the one that
	// landed, in whichever round that is found out: the lease is timed from it.
	start := time.Now()
	deadline := start.Add(s.ttl / 2)
	wctx, done := s.outlive(ctx, deadline)
	defer done()
	rctx, cancel := context.WithDeadline(ctx, deadline) // for the reads
	defer cancel()
	wrote := false
	// letGo is for the ways out after a write whose condition failed, where an
	// earlier try of it may have been what took the lock.
	letGo := func() string {
		if !wrote {
			return ""
		}
		return d.letGo(ctx, rec.Token, http.StatusPreconditionFailed)
	}
	for range 5 {
		if err := rctx.Err(); err != nil {
			err = d.cause(ctx, rctx, err) // first: it shortens the wait below
			return nil, lockleft.Add(fmt.Errorf("lock %s: %w", d, err), letGo())
		}
		wrote = true
		etag, err := s.putOwn(wctx, d.lockKey(), body(), "", true)
		if err == nil {
			return d.acquired(ctx, wctx, rec, etag, start)
		}
		if !isConflict(err) {
			return nil, d.writeFailed(ctx, wctx, rec.Token, err)
		}
		cur, o, err := d.readLock(rctx)
		if errors.Is(err, store.ErrNotExist) {
			continue // let go just now
		}
		if errors.Is(err, errUnreadable) {
			return nil, err
		}
		if err != nil {
			err = d.cause(ctx, rctx, err)
			return nil, lockleft.Add(fmt.Errorf("lock %s: %w", d, err), letGo())
		}
		if cur.Token == rec.Token { // ours landed, and the answer didn't say
			return d.acquired(ctx, wctx, rec, o.etag, start)
		}
		if !s.lapsed(o) {
			return nil, d.heldBy(cur, o)
		}
		// The holder stopped renewing: take over, if no one else just did.
		etag, err = s.putOwn(wctx, d.lockKey(), body(), o.etag, false)
		if err == nil {
			return d.acquired(ctx, wctx, rec, etag, start)
		}
		if isNotFound(err) {
			continue // the lapsed lock is gone, as when the read finds none
		}
		if !isConflict(err) {
			return nil, d.writeFailed(ctx, wctx, rec.Token, err)
		}
	}
	return nil, lockleft.Add(fmt.Errorf("%w: %s is being taken by others at this moment", store.ErrLocked, d), letGo())
}

// outlive gives a context for the writes that take a lock: the end of ctx ends
// it only a short while later, so that a write that was sent is answered. It
// takes half of a stopped run's short wait; the rest is for letting go. It
// ends at deadline in any case. The function returned leaves nothing running.
func (s *s3Store) outlive(ctx context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
	out, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		t := time.NewTimer(s.shortWait() / 2)
		defer t.Stop()
		select {
		case <-t.C:
			cancel()
		case <-out.Done():
		}
	})
	return out, sync.OnceFunc(func() {
		cancel()
		if !stop() { // it has started
			<-done
		}
	})
}

// letGoContext is the context that lets go of a lock that won't be used, which
// ctx, already over when the run was stopped, can't be.
func (s *s3Store) letGoContext(ctx context.Context) (context.Context, context.CancelFunc) {
	wait := failedTimeout
	if ctx.Err() != nil || s.failing.Load() {
		wait = s.shortWait()
	}
	return context.WithTimeout(context.WithoutCancel(ctx), wait)
}

// cause is what to say of a request for the lock that failed with err: ctx's
// own end, or that the store didn't answer, when bounded, which the request was
// made with, ran out of time.
func (d *dir) cause(ctx, bounded context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(bounded.Err(), context.DeadlineExceeded):
		d.s.failing.Store(true) // what is left to say waits only briefly
		return fmt.Errorf("%w within %v", store.ErrNotAnswering, d.s.ttl/2)
	}
	return err
}

// writeFailed is the error of a write of the lock that failed, other than on
// its condition. The store may have done it all the same, also when it then
// refused a retry.
func (d *dir) writeFailed(ctx, wctx context.Context, token string, err error) error {
	answer := status(err)
	err = d.cause(ctx, wctx, err) // first: it shortens the wait of letGo
	return lockleft.Add(fmt.Errorf("lock %s: %w", d, err), d.letGo(ctx, token, answer))
}

// letGo deletes the lock with this attempt's token, if there is one, on the
// version read. answer is the status of the last write, 0 for none. It gives
// what to add to the error when the lock may be left all the same.
func (d *dir) letGo(ctx context.Context, token string, answer int) string {
	lctx, cancel := d.s.letGoContext(ctx)
	defer cancel()
	cur, o, err := d.readLock(lctx)
	switch {
	case err == nil && cur.Token == token:
		return d.drop(ctx, o.etag)
	case err == nil && !d.s.lapsed(o):
		return "" // another's, and held: a write on its way to take over one that lapsed can't replace it
	case err != nil && !errors.Is(err, store.ErrNotExist) && !errors.Is(err, errUnreadable):
		// Both refused: there is no right to the lock at all, and saying it may
		// be left would send everyone with a wrong key to look for one. A write
		// that landed just before the credentials ended is missed.
		if denied(answer) && denied(status(err)) {
			return ""
		}
	case answer != 0:
		return ""
	}
	// The read failed, or there was no answer and the write may be on its way:
	// no lock is seen, or one that lapsed, which it may yet take over.
	return d.mayBeLeft()
}

// letGoTaken is letGo for a lock that was taken, whose renewal then failed. The
// renewal may still land, but only on the version it was made for, so a lock
// that is gone or another's stays so.
func (d *dir) letGoTaken(ctx context.Context, token string) string {
	lctx, cancel := d.s.letGoContext(ctx)
	defer cancel()
	cur, o, err := d.readLock(lctx)
	switch {
	case errors.Is(err, store.ErrNotExist), errors.Is(err, errUnreadable), err == nil && cur.Token != token:
		return ""
	case err != nil:
		return d.mayBeLeft()
	}
	// A conflict is most likely the renewal, landed since the read.
	if err := d.s.del(lctx, d.lockKey(), o.etag); err != nil && !isNotFound(err) {
		return d.mayBeLeft()
	}
	d.s.cutoff.Store(0)
	return ""
}

// denied says whether a status is what wrong or ended credentials get.
func denied(code int) bool {
	return code == http.StatusBadRequest || code == http.StatusUnauthorized || code == http.StatusForbidden
}

// drop deletes the lock object this attempt wrote, on the version it has. It
// gives what to add to the error when the lock may be left all the same.
func (d *dir) drop(ctx context.Context, etag string) string {
	lctx, cancel := d.s.letGoContext(ctx)
	defer cancel()
	switch err := d.s.del(lctx, d.lockKey(), etag); {
	case err == nil:
		d.s.cutoff.Store(0) // the store answers: the history lines get their wait
	case !isNotFound(err) && !isConflict(err):
		return d.mayBeLeft()
	}
	return ""
}

func (d *dir) mayBeLeft() string {
	return fmt.Sprintf("; its lock may be left: it lapses by itself after %v", d.s.ttl+d.s.grace)
}

// Held says whether a lease that hasn't lapsed is on the Dir.
func (d *dir) Held(ctx context.Context) error {
	rec, o, err := d.readLock(ctx)
	if errors.Is(err, store.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !d.s.lapsed(o) {
		return d.heldBy(rec, o)
	}
	return nil
}

// The state object is a line that says which lease wrote it, then the state,
// which may be empty. A lease that takes the lock writes it again under its own
// name as soon as it has the lock, which changes the object's version even
// when the state is the same, and that is what refuses a holder that was only
// slow or asleep. The object always exists once a Dir has been locked, so there
// is no first write that a stale holder could make; removing the state writes
// it empty.
func wrapState(token string, data []byte) []byte {
	return append([]byte(`{"lease":"`+token+`"}`+"\n"), data...)
}

func unwrapState(obj []byte) ([]byte, error) {
	_, data, ok := bytes.Cut(obj, []byte("\n"))
	if !ok {
		return nil, errors.New("the state object has no lease line")
	}
	return data, nil
}

func (d *dir) LoadState(ctx context.Context) ([]byte, error) {
	obj, _, err := d.s.get(ctx, d.stateKey())
	if err != nil {
		return nil, err
	}
	data, err := unwrapState(obj)
	if err == nil && len(data) == 0 {
		return nil, store.ErrNotExist
	}
	return data, err
}

// acquired fences whoever held the lock before, then starts the renewals.
// Its writes are made with wctx, which outlives ctx by a little.
func (d *dir) acquired(ctx, wctx context.Context, rec lockRecord, etag string, start time.Time) (store.Lease, error) {
	l := &lease{d: d, token: rec.Token, rec: rec, etag: etag, lost: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{})}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	l.setDeadline(start)
	l.timer = time.AfterFunc(l.margin()-time.Since(start), l.lose)
	// Neither the read nor the write is made for a lease that is already too old
	// to trust: another run may have taken the lock over since, and the write
	// would fence it out.
	var obj object
	err := l.check()
	if err == nil {
		obj, err = d.s.getObject(wctx, d.stateKey())
	}
	fence := func(data []byte, etag string, mustNotExist bool) error {
		if err := l.check(); err != nil {
			return err
		}
		var err error
		l.stateETag, err = d.s.putOwn(wctx, d.stateKey(), wrapState(l.token, data), etag, mustNotExist)
		return err
	}
	switch {
	case errors.Is(err, store.ErrNotExist):
		err = fence(nil, "", true)
	case err == nil:
		var data []byte
		if data, err = unwrapState(obj.data); err == nil {
			err = fence(data, obj.etag, false)
		}
	}
	if isConflict(err) {
		err = fmt.Errorf("%w: the state of %s changed while it was being taken", store.ErrLocked, d)
	} else if err != nil {
		err = fmt.Errorf("lock %s: %w", d, d.cause(ctx, wctx, err))
	}
	// An answer that took longer than a lease is trusted for: it is lost before
	// it began, and is let go.
	if l.check() != nil && !errors.Is(err, store.ErrNotAnswering) {
		err = fmt.Errorf("lock %s: %w: the store took too long to answer", d, store.ErrLost)
	}
	// A take that used up a Renew or more has the first renewal due already. It
	// is made now: a run that can't keep its lock ends before its first step.
	renewFailed := false
	if err == nil && ctx.Err() == nil && time.Since(start) >= d.s.renew {
		if rerr := l.renewOnce(wctx); rerr != nil {
			renewFailed = true
			if isConflict(rerr) || isNotFound(rerr) {
				err = fmt.Errorf("lock %s: %w: it was replaced or unlocked while it was being taken", d, store.ErrLost)
			} else {
				err = fmt.Errorf("lock %s: %w", d, d.cause(ctx, wctx, rerr))
			}
		} else if l.check() != nil {
			err = fmt.Errorf("lock %s: %w: the store took too long to answer", d, store.ErrLost)
		}
	}
	if ctx.Err() != nil {
		err = fmt.Errorf("lock %s: %w", d, ctx.Err())
	}
	if err != nil {
		l.timer.Stop()
		l.cancel()
		var note string
		if renewFailed { // the version the lock has now isn't known
			note = d.letGoTaken(ctx, l.token)
		} else {
			note = d.drop(ctx, l.etag)
		}
		return nil, lockleft.Add(err, note)
	}
	go l.renewLoop()
	return l, nil
}

// lease is a held lock.
type lease struct {
	d     *dir
	token string // the lease's, which the lock object says while it is held
	lost  chan struct{}
	stop  chan struct{}
	done  chan struct{}
	timer *time.Timer // loses the lease when its last renewal is too old
	// ctx ends the renewal in flight when the lease is closed.
	ctx    context.Context
	cancel context.CancelFunc

	lostOnce, closeOnce, stopOnce sync.Once

	mu      sync.Mutex // guards rec, etag and the deadlines: the renewals
	rec     lockRecord
	etag    string // of the lock object
	monoEnd time.Time
	wallEnd time.Time // the same instant on the wall clock, which a sleep moves

	smu       sync.Mutex // guards stateETag, so a slow write doesn't hold up a renewal
	stateETag string     // of the state
}

func (l *lease) Lost() <-chan struct{} { return l.lost }

// margin is how long a lease is good for after a renewal began: half its TTL.
func (l *lease) margin() time.Duration { return l.d.s.ttl / 2 }

// setDeadline notes a renewal that began at start and succeeded.
func (l *lease) setDeadline(start time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.monoEnd = start.Add(l.margin())
	l.wallEnd = start.Round(0).Add(l.margin())
}

func (l *lease) deadline() (mono, wall time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.monoEnd, l.wallEnd
}

// lose notes that the lock is lost: the run stops, and nothing more is written.
// What it still says in the history it says briefly, since a lease is often
// lost because the store isn't answering.
func (l *lease) lose() {
	l.lostOnce.Do(func() {
		l.d.s.failing.Store(true)
		close(l.lost)
	})
}

// check fails with store.ErrLost when the lease is lost, or too old to trust.
func (l *lease) check() error {
	select {
	case <-l.lost:
		return store.ErrLost
	default:
	}
	mono, wall := l.deadline()
	if now := time.Now(); now.After(mono) || now.Round(0).After(wall) {
		l.lose()
		return store.ErrLost
	}
	return nil
}

// renewOnce writes the lock object again, which starts the lease's time anew
// from when the write began.
func (l *lease) renewOnce(ctx context.Context) error {
	start := time.Now()
	l.mu.Lock()
	rec, etag := l.rec, l.etag
	l.mu.Unlock()
	rec.Seq++
	body, _ := json.Marshal(rec)
	etag, err := l.d.s.putOwn(ctx, l.d.lockKey(), body, etag, false)
	if err != nil {
		return err
	}
	l.setDeadline(start)
	l.mu.Lock()
	l.rec, l.etag = rec, etag
	l.mu.Unlock()
	l.timer.Reset(l.margin() - time.Since(start))
	return nil
}

// renewLoop writes the lock object again every Renew, the first time a Renew
// after the last write that succeeded began. A renewal that finds another
// holder's lock loses the lease; one that can't be done leaves it to run out,
// which the timer notices whatever the request is doing.
func (l *lease) renewLoop() {
	defer close(l.done)
	mono, _ := l.deadline()
	t := time.NewTicker(max(time.Until(mono.Add(l.d.s.renew-l.margin())), time.Nanosecond))
	defer t.Stop()
	for first := true; ; first = false {
		select {
		case <-l.stop:
			return
		case <-l.lost:
			return
		case <-t.C:
		}
		if first {
			t.Reset(l.d.s.renew)
		}
		mono, _ := l.deadline()
		ctx, cancel := context.WithDeadline(l.ctx, mono)
		err := l.renewOnce(ctx)
		cancel()
		if isConflict(err) || isNotFound(err) { // replaced, or unlocked
			l.lose()
			return
		}
	}
}

// stopRenewing ends the renewals, which a holder that is asleep doesn't make
// either.
func (l *lease) stopRenewing() {
	l.stopOnce.Do(func() { close(l.stop); l.cancel() })
	<-l.done
}

// verify checks that the lock object is still this lease's: the renewals
// notice a lock taken over only at their next turn.
func (l *lease) verify(ctx context.Context) error {
	if err := l.check(); err != nil {
		return err
	}
	rec, _, err := l.d.readLock(ctx)
	if errors.Is(err, store.ErrNotExist) || err == nil && rec.Token != l.token {
		l.lose()
		return store.ErrLost
	}
	return err
}

// Left is what to say of the lock when the store can't be asked about it. Close
// says nothing of a lease that has lapsed, whose object may still be there.
func (l *lease) Left() string { return l.d.mayBeLeft() }

// Close lets the lock go, unless it was lost, in which case it isn't ours to
// delete. The error, when there is one, says that the lock may be left.
func (l *lease) Close() (closed error) {
	l.closeOnce.Do(func() {
		l.stopRenewing()
		l.timer.Stop()
		if l.check() == nil {
			l.mu.Lock()
			etag := l.etag
			l.mu.Unlock()
			// One small object: a store that takes longer than this isn't
			// answering, and the lease runs out by itself.
			wait := failedTimeout
			if l.d.s.failing.Load() {
				wait = l.d.s.shortWait() // what is left of the lines' few seconds
			}
			ctx, cancel := context.WithTimeout(context.Background(), wait)
			defer cancel()
			err := l.d.s.del(ctx, l.d.lockKey(), etag)
			var note string
			switch {
			case err == nil:
				l.d.s.cutoff.Store(0)
			case isNotFound(err):
			case ctx.Err() != nil:
				l.d.s.failing.Store(true)
				note = l.d.mayBeLeft()
			default:
				// A lock that is another's or gone isn't ours to speak of; a
				// renewal that landed late leaves ours on another version.
				note = l.d.letGoTaken(context.Background(), l.token)
			}
			if note != "" {
				closed = lockleft.Add(fmt.Errorf("letting go of lock %s: %w", l.d, err), note)
			}
		}
	})
	return closed
}

// write replaces the state with data (none, for no state) if no one has
// written it since this lease last did.
func (l *lease) write(ctx context.Context, data []byte) (failed error) {
	// A renewal that finds the lock gone stops the run, which cuts a write off:
	// what failed it is the lost lock.
	defer func() {
		if errors.Is(failed, context.Canceled) && l.check() != nil {
			failed = store.ErrLost
		}
	}()
	if err := l.check(); err != nil {
		return err
	}
	l.smu.Lock()
	defer l.smu.Unlock()
	etag, err := l.d.s.putOwn(ctx, l.d.stateKey(), wrapState(l.token, data), l.stateETag, false)
	// A write of this lease that wasn't answered may have landed since. Its
	// state has this lease's line, which no one else writes, so it is written
	// over.
	if isConflict(err) {
		cur, gerr := l.d.s.getObject(ctx, l.d.stateKey())
		switch {
		case gerr != nil && !errors.Is(gerr, store.ErrNotExist):
			return gerr // whose the state is isn't known
		case bytes.HasPrefix(cur.data, wrapState(l.token, nil)):
			if err := l.check(); err != nil {
				return err // the read can have taken long
			}
			etag, err = l.d.s.putOwn(ctx, l.d.stateKey(), wrapState(l.token, data), cur.etag, false)
		}
	}
	if isConflict(err) {
		l.lose()
		return store.ErrLost
	}
	if err != nil {
		return err
	}
	l.stateETag = etag
	return nil
}

func (l *lease) SaveState(ctx context.Context, data []byte) error { return l.write(ctx, data) }

func (l *lease) RemoveState(ctx context.Context) error { return l.write(ctx, nil) }

// Tidy does nothing: a bucket has no directories to leave behind.
func (l *lease) Tidy(context.Context) {}

// mayHaveLanded is a failed write that the store may have done all the same:
// one that wasn't answered, or was answered with an error of the store's own.
func mayHaveLanded(err error) bool {
	return status(err) == 0 || status(err) >= http.StatusInternalServerError
}

// unlockTries is how often Unlock looks again when the holder wrote in between.
// A holder writes its lock once a Renew, so one more look is usually enough.
const unlockTries = 5

// Unlock writes the state again under a lease of its own, which refuses
// whatever the holder writes after this, and then deletes the lock object of
// the run it first saw there: the holder loses the lease at once, or at its
// next renewal. The next Lock fences again, as it does after any takeover.
//
// A holder that renews meanwhile is still that run, so the delete is tried
// again on the new version. A lock that is another run's by then is left.
//
// An error with held set says that run was, or may have been, cut off although
// the lock wasn't deleted: it was fenced, or the store didn't say whether the
// fence or the delete was done.
func (d *dir) Unlock(ctx context.Context) (string, error) {
	var held, of string // whose lock it was when first seen, and its token
	fenced := false
	left := func(err error) (string, error) {
		if !fenced {
			return "", err
		}
		return held, fmt.Errorf("%w; the run of %s can't save any more", err, held)
	}
	for try := range unlockTries {
		// The state is read before the lock. A run that takes the lock after
		// the lock was read writes the state after this read of it, so the
		// fence can't replace what that run wrote.
		var st object
		serr := store.ErrNotExist
		if !fenced {
			st, serr = d.s.getObject(ctx, d.stateKey())
			if errors.Is(serr, store.ErrNotAnswering) {
				return "", serr // the holder can't be fenced, so the lock stays
			}
		}
		rec, o, err := d.readLock(ctx)
		switch {
		case errors.Is(err, store.ErrNotExist):
			if fenced {
				return held, nil
			}
			return "", nil
		case err != nil && !errors.Is(err, errUnreadable):
			return left(err) // one that can't be read is what unlock is for
		case try == 0:
			if held, of = rec.String(), rec.Token; err != nil || rec.Who == "" {
				held = "an unreadable lock"
			}
		case err == nil && rec.Token != of:
			return left(fmt.Errorf("%w: %s holds the lock of %s now, and it was left", store.ErrLocked, rec, d))
		}
		// The state first, so the holder is fenced before the lock is free: a
		// run that takes the lock after the delete fences itself on a state
		// that nothing of ours changes under it.
		if serr == nil {
			if data, uerr := unwrapState(st.data); uerr == nil {
				_, err := d.s.putOwn(ctx, d.stateKey(), wrapState("unlocked-"+token(), data), st.etag, false)
				switch {
				case err == nil:
					fenced = true
				case isConflict(err):
					if try < unlockTries-1 {
						continue // written since it was read
					}
				case mayHaveLanded(err):
					return held, fmt.Errorf("%w; whether the run of %s can still save isn't known", err, held)
				default:
					return "", err
				}
			}
		}
		err = d.s.del(ctx, d.lockKey(), o.etag)
		switch {
		case err == nil || isNotFound(err):
			return held, nil
		case isConflict(err):
		case mayHaveLanded(err):
			err = fmt.Errorf("%w; whether the lock of %s was removed isn't known", err, d)
			if fenced {
				return left(err)
			}
			return held, err // without its lock the holder would be cut off
		default:
			return left(err)
		}
	}
	return left(fmt.Errorf("%w: the lock of %s changed each time it was being unlocked; unlock again", store.ErrLocked, d))
}
