package relay

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eyevinn/moqtransport"
)

// errNoSubscribers is the cancel cause of a linger teardown: the last
// subscriber left and none arrived within the linger.
var errNoSubscribers = errors.New("no subscribers left")

// trackKey identifies a track across sessions.
type trackKey struct {
	ns    nsKey
	track string
}

// publishEnd is a PUBLISH_DONE to propagate downstream.
type publishEnd struct {
	code   moqtransport.PublishDoneCode
	reason string
}

// relayTrack is the shared forwarding state for one (namespace, track): one
// upstream subscription fanned out to any number of downstream subscribers
// through a small cache of recent groups.
type relayTrack struct {
	h         *Handler
	key       trackKey
	namespace []string
	track     string
	upstream  *moqtransport.Session
	ctx       context.Context
	cancel    context.CancelCauseFunc

	// ready is closed once the upstream SUBSCRIBE is answered; err and
	// remote are set before that and immutable afterwards.
	ready  chan struct{}
	err    error
	remote *moqtransport.RemoteTrack

	mu          sync.Mutex
	subs        map[*subscriber]struct{}
	pending     int // reservations from acquire() not yet attached or released
	cache       *groupCache
	largest     moqtransport.Location
	haveLargest bool
	lingerTimer *time.Timer
	tornDown    bool
	// endInfo is the PUBLISH_DONE recorded by finish, for a subscriber whose
	// acquire won the race with the track's end but whose attach lost it:
	// it gets the end from here instead of from a done channel nobody sends
	// to any more.
	endInfo *publishEnd
}

// newRelayTrack makes the track for the namespace a subscriber asked for,
// served by the session of ann. The upstream SUBSCRIBE carries that namespace,
// which may be longer than the announced one when the announcement is a
// prefix of it.
func newRelayTrack(h *Handler, key trackKey, ann *announcement, namespace []string) *relayTrack {
	ctx, cancel := context.WithCancelCause(ann.session.Context())
	return &relayTrack{
		h:         h,
		key:       key,
		namespace: namespace,
		track:     key.track,
		upstream:  ann.session,
		ctx:       ctx,
		cancel:    cancel,
		ready:     make(chan struct{}),
		subs:      make(map[*subscriber]struct{}),
		cache:     newGroupCache(h.CacheGroups, h.CacheBytes, h.TotalCacheBytes, &h.cachedBytes),
	}
}

// trackFor returns the relay track for the subscription, creating it (and
// with it the single upstream subscription) when it is the first. The
// returned track is acquired: the caller must attach a subscriber or release.
func (h *Handler) trackFor(ann *announcement, namespace []string, track string) *relayTrack {
	key := trackKey{ns: keyForNamespace(namespace), track: track}
	for {
		h.mu.Lock()
		rt, ok := h.tracks[key]
		if !ok {
			rt = newRelayTrack(h, key, ann, namespace)
			h.tracks[key] = rt
			h.mu.Unlock()
			go rt.run()
			if rt.acquire() {
				return rt
			}
			continue
		}
		h.mu.Unlock()
		if rt.acquire() {
			return rt
		}
		// Torn down between lookup and acquire; a fresh track replaces it.
	}
}

func (h *Handler) removeTrack(key trackKey, rt *relayTrack) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tracks[key] == rt {
		delete(h.tracks, key)
	}
}

// acquire reserves the track for a subscriber about to attach, stopping a
// pending linger teardown. It fails when the track is already torn down.
func (rt *relayTrack) acquire() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.tornDown {
		return false
	}
	if rt.lingerTimer != nil {
		rt.lingerTimer.Stop()
		rt.lingerTimer = nil
	}
	rt.pending++
	return true
}

// release undoes acquire without attaching (the accept failed or the
// upstream answer was an error).
func (rt *relayTrack) release() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pending--
	rt.maybeLingerLocked()
}

// attach turns a reservation into a live subscriber and returns the cached
// objects of the newest group, the group-aligned join point. Registration
// and snapshot happen under one lock with dispatch, so the backlog and the
// queue never overlap and never leave a gap. When the newest group was
// dropped from the cache, its start is gone, so the subscriber waits for the
// next group as one that fell behind does. largest is the Largest Location
// at the attach, nil before the first object. A non-nil ended means the track
// finished before the attach: the caller serves the backlog and closes with
// it, since finish's fan-out has already run.
func (rt *relayTrack) attach(s *subscriber) (backlog []*moqtransport.Object,
	largest *moqtransport.Location, ended *publishEnd) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pending--
	rt.subs[s] = struct{}{}
	backlog, skip, skipping := rt.cache.joinPoint()
	if skipping {
		s.behind, s.behindGroup = true, skip
	}
	if rt.haveLargest {
		l := rt.largest
		largest = &l
	}
	return backlog, largest, rt.endInfo
}

func (rt *relayTrack) detach(s *subscriber) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	delete(rt.subs, s)
	rt.maybeLingerLocked()
}

// maybeLingerLocked starts the linger teardown timer when nothing uses the
// track any more. Called with rt.mu held.
func (rt *relayTrack) maybeLingerLocked() {
	if rt.tornDown || rt.pending > 0 || len(rt.subs) > 0 || rt.lingerTimer != nil {
		return
	}
	rt.lingerTimer = time.AfterFunc(rt.h.Linger, rt.lingerFire)
}

func (rt *relayTrack) lingerFire() {
	rt.mu.Lock()
	if rt.tornDown || rt.pending > 0 || len(rt.subs) > 0 {
		rt.mu.Unlock()
		return
	}
	rt.tornDown = true
	rt.mu.Unlock()
	slog.Info("last subscriber left, unsubscribing upstream",
		"namespace", rt.namespace, "track", rt.track)
	rt.cancel(errNoSubscribers)
	rt.h.removeTrack(rt.key, rt)
}

// run subscribes upstream and fans every received object out to the
// subscribers and into the cache. It is the only writer of rt.remote/rt.err.
func (rt *relayTrack) run() {
	ctx, cancel := rt.h.upstreamContext(rt.ctx)
	remote, err := rt.upstream.Subscribe(ctx, rt.namespace, rt.track)
	if err != nil {
		err = rt.h.upstreamError(ctx, err)
	}
	cancel()
	if err != nil {
		rt.err = err
		rt.mu.Lock()
		rt.tornDown = true
		rt.mu.Unlock()
		close(rt.ready)
		rt.h.removeTrack(rt.key, rt)
		return
	}
	rt.remote = remote
	if largest, ok := remote.LargestObject(); ok {
		rt.mu.Lock()
		rt.largest, rt.haveLargest = largest, true
		rt.mu.Unlock()
	}
	close(rt.ready)
	slog.Info("subscribed upstream", "namespace", rt.namespace, "track", rt.track)
	defer func() {
		if err := remote.Close(); err != nil {
			slog.Debug("failed to close upstream subscription", "error", err)
		}
	}()

	for {
		obj, err := remote.ReadObject(rt.ctx)
		if err != nil {
			rt.finish(err)
			return
		}
		rt.dispatch(obj)
	}
}

// dispatch caches the object, advances the largest location, and enqueues it
// to every subscriber. Enqueueing never blocks: a subscriber whose queue is
// full goes "behind" and is resynced at a later group boundary.
func (rt *relayTrack) dispatch(obj *moqtransport.Object) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.cache.add(obj) {
		slog.Warn("group outgrew the cache budget, no longer caching it",
			"namespace", rt.namespace, "track", rt.track, "group", obj.GroupID)
	}
	if !obj.EndsSubgroup && !obj.SubgroupReset {
		// A marker's Object ID is meaningless, so only real objects advance
		// the largest location.
		loc := moqtransport.Location{Group: obj.GroupID, Object: obj.ObjectID}
		if !rt.haveLargest || locationLess(rt.largest, loc) {
			rt.largest, rt.haveLargest = loc, true
		}
	}
	for s := range rt.subs {
		s.enqueue(obj)
	}
}

// finish ends the track, whose upstream delivery ended with cause: it
// propagates the upstream PUBLISH_DONE (or the loss of the upstream, or that
// the track turned out to be malformed) to every subscriber and removes the
// track. A linger teardown arrives here too, with no subscribers left to
// notify.
func (rt *relayTrack) finish(cause error) {
	end := publishEnd{code: moqtransport.PublishDoneInternalError, reason: "upstream ended"}
	if done, ok := rt.remote.PublishDone(); ok {
		end.code, end.reason = done.Code, done.Reason
	}
	if errors.Is(cause, moqtransport.ErrMalformedTrack) {
		// Whatever the publisher said about the end (draft-18 Section 2.4.2,
		// draft-22 Section 12.1).
		end = publishEnd{code: moqtransport.PublishDoneMalformedTrack, reason: "malformed track upstream"}
	}
	rt.mu.Lock()
	rt.tornDown = true
	// Recorded under the same lock as attach, so a subscriber joins either
	// the snapshot below or reads endInfo -- never neither.
	rt.endInfo = &end
	rt.cache.releaseBudget()
	subs := make([]*subscriber, 0, len(rt.subs))
	for s := range rt.subs {
		subs = append(subs, s)
	}
	rt.mu.Unlock()

	if context.Cause(rt.ctx) != errNoSubscribers && len(subs) > 0 {
		slog.Info("upstream subscription ended", "namespace", rt.namespace,
			"track", rt.track, "code", end.code, "reason", end.reason)
		for _, s := range subs {
			s.end(end)
		}
	}
	rt.h.removeTrack(rt.key, rt)
	rt.cancel(nil)
}

// snapshotLargest returns the largest location seen, for SUBSCRIBE_OK.
func (rt *relayTrack) snapshotLargest() (moqtransport.Location, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.largest, rt.haveLargest
}

// locationLess reports whether a precedes b in (group, object) order.
func locationLess(a, b moqtransport.Location) bool {
	if a.Group != b.Group {
		return a.Group < b.Group
	}
	return a.Object < b.Object
}

// groupCache keeps the objects of the last maxGroups groups of a track, in
// arrival order per group -- end-of-subgroup markers included, so replaying
// a group to a late joiner reproduces the subgroup ends exactly. A group
// counts as complete once a subgroup carrying the END_OF_GROUP bit has
// finished, or a newer group has started (the fallback for publishers that
// do not set the bit).
//
// It also keeps to two byte budgets: maxBytes for this track and maxTotal
// for the caches of all tracks, whose sum total holds. Without them, one
// group that never ends could grow until the relay runs out of memory.
type groupCache struct {
	maxGroups int
	maxBytes  int64
	maxTotal  int64
	total     *atomic.Int64
	bytes     int64 // held by this track, and counted in total
	groups    map[uint64]*cachedGroup
	order     []uint64 // cached group IDs, ascending
}

type cachedGroup struct {
	objects   []*moqtransport.Object
	bytes     int64
	maxObject uint64
	complete  bool
	// damaged says a subgroup of this group was reset: objects are missing,
	// so the group must not be served from cache.
	damaged bool
	// dropped says the group outgrew the budget: its objects were let go and
	// later ones are not kept, so it is not served from cache either.
	dropped bool
}

// objectOverhead approximates what a cached object costs beyond its payload
// and property values: the Object itself and its slot in the group.
// propertyOverhead is the same for each property.
const (
	objectOverhead   = 128
	propertyOverhead = 40
)

// objectCost is what obj counts against the cache budgets.
func objectCost(obj *moqtransport.Object) int64 {
	cost := int64(objectOverhead + len(obj.Payload))
	for _, p := range obj.Properties {
		cost += int64(propertyOverhead + len(p.ValueBytes))
	}
	return cost
}

func newGroupCache(maxGroups int, maxBytes, maxTotal int64, total *atomic.Int64) *groupCache {
	return &groupCache{
		maxGroups: maxGroups,
		maxBytes:  maxBytes,
		maxTotal:  maxTotal,
		total:     total,
		groups:    make(map[uint64]*cachedGroup),
	}
}

// add caches obj. It reports whether doing so dropped obj's group from the
// cache, which happens once per group at most.
func (c *groupCache) add(obj *moqtransport.Object) (dropped bool) {
	cg, ok := c.groups[obj.GroupID]
	if !ok {
		cg = &cachedGroup{}
		c.groups[obj.GroupID] = cg
		c.order = append(c.order, obj.GroupID)
		slices.Sort(c.order)
		// A newer group starting is the signal that older ones are complete.
		for id, g := range c.groups {
			if id < c.order[len(c.order)-1] {
				g.complete = true
			}
		}
		for len(c.order) > c.maxGroups {
			c.evictOldest()
		}
		if _, kept := c.groups[obj.GroupID]; !kept {
			return false // older than every group the cache keeps
		}
	}
	switch {
	case obj.SubgroupReset:
		cg.damaged = true
	case obj.EndsSubgroup:
		if obj.EndOfGroup {
			cg.complete = true
		}
	case obj.ObjectID > cg.maxObject:
		cg.maxObject = obj.ObjectID
	}
	if cg.dropped {
		return false
	}
	cost := objectCost(obj)
	cg.objects = append(cg.objects, obj)
	cg.bytes += cost
	c.bytes += cost
	c.total.Add(cost)

	// Older groups go first: the newest is the one late joiners start with.
	for c.overBudget() && c.order[0] < obj.GroupID {
		c.evictOldest()
	}
	if !c.overBudget() {
		return false
	}
	c.release(cg)
	cg.dropped = true
	return true
}

func (c *groupCache) overBudget() bool {
	return (c.maxBytes > 0 && c.bytes > c.maxBytes) ||
		(c.maxTotal > 0 && c.total.Load() > c.maxTotal)
}

// release lets go of a group's objects and gives its bytes back to both
// budgets.
func (c *groupCache) release(cg *cachedGroup) {
	c.bytes -= cg.bytes
	c.total.Add(-cg.bytes)
	cg.objects, cg.bytes = nil, 0
}

func (c *groupCache) evictOldest() {
	c.release(c.groups[c.order[0]])
	delete(c.groups, c.order[0])
	c.order = c.order[1:]
}

// releaseBudget gives the track's bytes back to the relay-wide budget when
// the track ends. The objects stay, for a subscriber whose attach races the
// end; nothing is added after it.
func (c *groupCache) releaseBudget() {
	c.total.Add(-c.bytes)
	c.bytes = 0
}

// joinPoint returns what a new subscriber starts with: a copy of the newest
// cached group's objects, the group-aligned join. When that group was
// dropped there is nothing to start with, and skip names the group the
// subscriber must let pass before its first object.
func (c *groupCache) joinPoint() (objects []*moqtransport.Object, skip uint64, skipping bool) {
	if len(c.order) == 0 {
		return nil, 0, false
	}
	newest := c.order[len(c.order)-1]
	cg := c.groups[newest]
	if cg.dropped {
		return nil, newest, true
	}
	return slices.Clone(cg.objects), 0, false
}

// collectRange returns the cached objects of a range of the track, under
// rt.mu; see groupCache.collectRange.
func (rt *relayTrack) collectRange(rng moqtransport.LocationRange) ([]*moqtransport.Object, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.cache.collectRange(rng)
}

// collectRange returns the cached objects of a FETCH or fill range, both ends
// inclusive, in ascending (group, object) order, and whether the cache fully
// covers the range. Only a fully covered range is served from cache; anything
// else goes upstream.
func (c *groupCache) collectRange(rng moqtransport.LocationRange) ([]*moqtransport.Object, bool) {
	start, end := rng.Start, rng.End
	if len(c.order) == 0 || rng.Open || end.Group < start.Group {
		return nil, false
	}
	// More groups than the cache can hold cannot be covered; this also
	// bounds the loop against absurd ranges.
	if end.Group-start.Group >= uint64(c.maxGroups) {
		return nil, false
	}
	newest := c.order[len(c.order)-1]
	for g := start.Group; g <= end.Group; g++ {
		cg, ok := c.groups[g]
		if !ok || cg.damaged || cg.dropped {
			return nil, false
		}
		if cg.complete {
			continue
		}
		// The newest group is still growing: it covers the range only when
		// the range ends inside it, at or below what has arrived.
		if g != newest || g != end.Group || end.Object > cg.maxObject {
			return nil, false
		}
	}
	var out []*moqtransport.Object
	for _, g := range c.order {
		if g < start.Group || g > end.Group {
			continue
		}
		for _, obj := range c.groups[g].objects {
			if obj.EndsSubgroup || obj.SubgroupReset {
				continue // markers are subgroup bookkeeping, not FETCH records
			}
			if rng.Contains(moqtransport.Location{Group: obj.GroupID, Object: obj.ObjectID}) {
				out = append(out, obj)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].GroupID != out[j].GroupID {
			return out[i].GroupID < out[j].GroupID
		}
		return out[i].ObjectID < out[j].ObjectID
	})
	return out, true
}
