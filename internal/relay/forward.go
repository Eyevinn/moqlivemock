package relay

import (
	"errors"
	"log/slog"
	"sync/atomic"

	"github.com/Eyevinn/moqtransport"
)

// sgKey identifies a subgroup within a track.
type sgKey struct {
	group    uint64
	subgroup uint64
}

// fwdItem is one entry on a subscriber's queue.
type fwdItem struct {
	obj *moqtransport.Object
	// resync says the subscriber fell behind and objects were dropped: the
	// writer resets its open subgroups before continuing at a group boundary.
	resync bool
}

// subscriber is one downstream subscription being fed from a relayTrack. The
// dispatch loop enqueues (never blocking) and the subscriber's own writer
// goroutine drains; behind, behindGroup and floor are guarded by the track's
// mutex.
type subscriber struct {
	sub   *moqtransport.Subscription
	queue chan fwdItem
	done  chan publishEnd // buffered 1: the end always gets through

	// Guarded by relayTrack.mu. Mutated by dispatch, and set by attach for a
	// subscriber that joins while the newest group is dropped from the cache.
	behind      bool
	behindGroup uint64
	// floor is the group the subscriber last resynced at. Objects of earlier
	// groups, still arriving on other streams, are no longer sent to it.
	floor uint64

	// maxBytes caps queuedBytes, what the queued objects cost (objectCost);
	// zero means no cap. Dispatch adds, under the track's mutex, and the
	// writer subtracts as it takes objects off the queue.
	maxBytes    int64
	queuedBytes atomic.Int64

	// Writer-goroutine state.
	open map[sgKey]*moqtransport.Subgroup
}

func newSubscriber(sub *moqtransport.Subscription, queueLen int, queueBytes int64) *subscriber {
	return &subscriber{
		sub:      sub,
		queue:    make(chan fwdItem, queueLen),
		maxBytes: queueBytes,
		done:     make(chan publishEnd, 1),
		open:     make(map[sgKey]*moqtransport.Subgroup),
	}
}

// enqueue hands an object to the subscriber without ever blocking the
// dispatch loop. A full queue, by count or by bytes, puts the subscriber
// "behind": objects are dropped until a later group starts (its first
// object, ID 0) and the queue has room again, at which point a resync item
// tells the writer to reset its open subgroups. Called with the track's
// mutex held.
func (s *subscriber) enqueue(obj *moqtransport.Object) {
	if obj.GroupID < s.floor {
		return
	}
	if s.behind {
		// Resync only at a real group start; an end-of-subgroup marker for a
		// subgroup this subscriber dropped means nothing to it.
		if obj.GroupID <= s.behindGroup || obj.ObjectID != 0 ||
			obj.EndsSubgroup || obj.SubgroupReset {
			return
		}
		if !s.fits(obj) {
			return
		}
		select {
		case s.queue <- fwdItem{resync: true}:
			s.behind = false
			s.floor = obj.GroupID
		default:
			return
		}
	}
	if !s.fits(obj) {
		s.behind = true
		s.behindGroup = obj.GroupID
		return
	}
	cost := objectCost(obj)
	s.queuedBytes.Add(cost)
	select {
	case s.queue <- fwdItem{obj: obj}:
	default:
		s.queuedBytes.Add(-cost)
		s.behind = true
		s.behindGroup = obj.GroupID
	}
}

// fits reports whether obj stays within the byte cap. An empty queue takes
// any object, so one larger than the cap is not refused for ever; the queue
// then holds at most the cap or that one object. Only dispatch adds to
// queuedBytes, so room seen here is still there when the object is queued.
func (s *subscriber) fits(obj *moqtransport.Object) bool {
	queued := s.queuedBytes.Load()
	return s.maxBytes <= 0 || queued == 0 || queued+objectCost(obj) <= s.maxBytes
}

// take accounts for an item the writer has taken off the queue.
func (s *subscriber) take(item fwdItem) {
	if item.obj != nil {
		s.queuedBytes.Add(-objectCost(item.obj))
	}
}

// end propagates the upstream PUBLISH_DONE. The channel is buffered and only
// ever written once, so this never blocks.
func (s *subscriber) end(e publishEnd) {
	select {
	case s.done <- e:
	default:
	}
}

// serveSubscriber accepts the downstream subscription and feeds it: first the
// cached newest group (the group-aligned join), then live from the queue. It
// blocks until the subscription ends from either side; the caller holds the
// track acquired.
//
// The subscriber attaches before the SUBSCRIBE_OK goes out. Its peer may
// act on the answer at once, and an object dispatched between the answer and
// the attach would reach neither the backlog nor the queue; a group that
// started in that gap would leave the earlier group's remaining objects out
// altogether. The queue holds what arrives while Accept runs.
func (rt *relayTrack) serveSubscriber(r *moqtransport.SubscribeRequest) {
	s := newSubscriber(nil, rt.h.QueueLen, rt.h.QueueBytes)
	backlog, largest, ended := rt.attach(s)
	defer rt.detach(s)

	var opts []moqtransport.SubscribeOkOption
	if largest != nil {
		opts = append(opts, moqtransport.WithLargestObject(*largest))
	}
	if props := rt.remote.TrackProperties(); len(props) > 0 {
		opts = append(opts, moqtransport.WithTrackProperties(props))
	}
	subscription, err := r.Accept(opts...)
	if err != nil {
		// Accept decodes the request's parameters, so a SUBSCRIBE the relay
		// cannot honor -- one naming a filter type draft-18 does not define,
		// say -- fails here with the request still unanswered. Answer it:
		// the subscriber should hear of the refusal now, not at its timeout.
		slog.Error("failed to accept subscription", "error", err,
			"namespace", rt.namespace, "track", rt.track)
		if rerr := r.Reject(moqtransport.RequestErrorNotSupported, err.Error()); rerr != nil {
			slog.Debug("failed to reject subscription", "error", rerr)
		}
		return
	}
	s.sub = subscription
	slog.Info("forwarding subscription", "namespace", rt.namespace, "track", rt.track,
		"backlogObjects", len(backlog))

	for _, obj := range backlog {
		if !s.writeObject(obj) {
			return
		}
	}
	if ended != nil {
		// The track finished before this subscriber attached; the backlog is
		// all there is.
		s.finish(*ended)
		return
	}
	for {
		select {
		case <-r.Context().Done():
			// The subscriber unsubscribed or its session died; nothing to
			// send it any more.
			s.resetAll(moqtransport.StreamErrorCancelled)
			return
		case end := <-s.done:
			s.finish(end)
			return
		case item := <-s.queue:
			if !s.handle(item) {
				return
			}
		}
	}
}

func (s *subscriber) handle(item fwdItem) bool {
	s.take(item)
	if item.resync {
		// A subscriber that joined while the newest group was dropped from
		// the cache resyncs too, with nothing open yet.
		if len(s.open) > 0 {
			slog.Info("subscriber fell behind, resetting open subgroups")
			s.resetAll(moqtransport.StreamErrorTooFarBehind)
		}
		return true
	}
	return s.writeObject(item.obj)
}

// finish drains what was queued before the end, then closes with the
// propagated PUBLISH_DONE.
func (s *subscriber) finish(end publishEnd) {
	for {
		select {
		case item := <-s.queue:
			if !s.handle(item) {
				return
			}
		default:
			// A subgroup still open never got its upstream end, so objects may
			// be missing and a FIN would claim otherwise.
			code := moqtransport.StreamErrorInternal
			if end.code == moqtransport.PublishDoneMalformedTrack {
				code = moqtransport.StreamErrorMalformedTrack
			}
			s.resetAll(code)
			if err := s.sub.Close(end.code, end.reason); err != nil {
				slog.Debug("failed to close subscription", "error", err)
			}
			return
		}
	}
}

// writeObject re-emits one object, reconstructing subgroups from the (group,
// subgroup) IDs. Subgroup ends arrive as synthetic marker objects (the
// session runs with SubgroupEndEvents), so a downstream subgroup is closed
// exactly when the upstream one FINs and reset exactly when it resets. It
// reports false when the downstream is gone and forwarding should stop.
func (s *subscriber) writeObject(obj *moqtransport.Object) bool {
	if obj.ForwardingPreference == moqtransport.ObjectForwardingPreferenceDatagram {
		if err := s.sub.SendDatagram(*obj); err != nil {
			slog.Debug("failed to forward datagram", "error", err)
		}
		return true
	}

	key := sgKey{group: obj.GroupID, subgroup: obj.SubgroupID}
	if obj.EndsSubgroup || obj.SubgroupReset {
		sg, ok := s.open[key]
		if !ok {
			return true // nothing of this subgroup reached the subscriber
		}
		delete(s.open, key)
		if obj.SubgroupReset {
			// The upstream reset says objects are missing; the code is not
			// surfaced, so the honest downstream signal is a generic one.
			sg.Reset(moqtransport.StreamErrorInternal)
			return true
		}
		if err := sg.Close(); err != nil {
			slog.Debug("failed to close subgroup", "error", err)
		}
		return true
	}

	sg, ok := s.open[key]
	if !ok {
		// The PROPERTIES bit is per stream, so the subgroup's first
		// forwarded object decides it -- moqlivemock never mixes objects
		// with and without properties within a subgroup -- and the upstream
		// END_OF_GROUP bit is forwarded the same way.
		var opts []moqtransport.SubgroupOption
		if len(obj.Properties) > 0 {
			opts = append(opts, moqtransport.WithObjectProperties())
		}
		if obj.EndOfGroup {
			opts = append(opts, moqtransport.WithEndOfGroup())
		}
		var err error
		sg, err = s.sub.OpenSubgroup(obj.GroupID, obj.SubgroupID, obj.Priority, opts...)
		if err != nil {
			slog.Info("failed to open downstream subgroup, stopping forwarding", "error", err)
			s.resetAll(moqtransport.StreamErrorInternal)
			return false
		}
		s.open[key] = sg
	}

	var err error
	if obj.Status != moqtransport.ObjectStatusNormal {
		err = sg.WriteStatus(obj.ObjectID, obj.Status)
	} else {
		_, err = sg.WriteObjectWithProperties(obj.ObjectID, obj.Properties, obj.Payload)
	}
	if err != nil {
		slog.Info("failed to write object downstream, stopping forwarding", "error", err,
			"groupID", obj.GroupID, "objectID", obj.ObjectID)
		s.resetAll(moqtransport.StreamErrorInternal)
		return false
	}
	return true
}

func (s *subscriber) resetAll(code moqtransport.StreamErrorCode) {
	for key, sg := range s.open {
		sg.Reset(code)
		delete(s.open, key)
	}
}

// rejectWithUpstreamError mirrors an upstream subscribe failure onto the
// downstream request, preserving the code where one exists.
func rejectWithUpstreamError(r *moqtransport.SubscribeRequest, err error) {
	code := moqtransport.RequestErrorDoesNotExist
	reason := "upstream subscribe failed"
	var reqErr *moqtransport.RequestError
	if errors.As(err, &reqErr) {
		code, reason = reqErr.Code, reqErr.Reason
	}
	slog.Info("upstream rejected subscription", "namespace", r.Namespace(),
		"track", r.Track(), "code", code, "reason", reason)
	if err := r.Reject(code, reason); err != nil {
		slog.Error("failed to reject subscription", "error", err)
	}
}
