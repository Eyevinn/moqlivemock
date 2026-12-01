package sub

import (
	"github.com/Eyevinn/moqtransport"
)

// locReorderWindow is how many Objects a missing Object of a LOC track may
// hold back before mlmsub gives up on it and moves past it.
const locReorderWindow = 32

// location is an Object's place in its Track.
type location struct {
	group, object uint64
}

func (l location) before(m location) bool {
	if l.group != m.group {
		return l.group < m.group
	}
	return l.object < m.object
}

// objectOrder hands on the Objects of one Track in (Group, Object) order.
//
// A LOC track is decoded in Object order, but its Objects need not arrive in
// it: draft-ietf-moq-msf-02 Section 4.1.1 lets a publisher send each Object
// in a Subgroup of its own ("object" stream mapping), and the default
// ("group") still puts each Group on a stream of its own. A receiver must
// take both, and QUIC streams do not keep their order between each other.
//
// An Object that comes before the next one due is held. A missing Object
// holds back those after it until it arrives or until more than window
// Objects wait, and is then given up. When the current Group has nothing
// waiting and a later Group's first Object is there, the current Group is
// taken to be over, as a Group's end is not otherwise known. An Object that
// arrives after its place has been passed is dropped: decoding it out of
// order would do more harm than its loss.
type objectOrder struct {
	window  int
	started bool
	next    location
	pending map[location]*moqtransport.Object

	// late and skipped count the Objects dropped for arriving after their
	// place, and the places given up on.
	late, skipped uint64
}

func newObjectOrder(window int) *objectOrder {
	return &objectOrder{window: window, pending: make(map[location]*moqtransport.Object)}
}

// push takes an arriving Object and returns the Objects now due, in order.
// The first Object pushed sets where the Track starts.
func (r *objectOrder) push(o *moqtransport.Object) []*moqtransport.Object {
	loc := location{o.GroupID, o.ObjectID}
	if !r.started {
		r.started = true
		r.next = loc
	}
	if loc.before(r.next) {
		r.late++
		return nil
	}
	if _, dup := r.pending[loc]; dup {
		return nil
	}
	r.pending[loc] = o
	return r.drain(false)
}

// flush returns every Object still waiting, in order, passing over the
// missing ones. It is for the end of the Track.
func (r *objectOrder) flush() []*moqtransport.Object {
	return r.drain(true)
}

func (r *objectOrder) drain(all bool) []*moqtransport.Object {
	var due []*moqtransport.Object
	for len(r.pending) > 0 {
		if o, ok := r.pending[r.next]; ok {
			delete(r.pending, r.next)
			due = append(due, o)
			r.next.object++
			continue
		}
		low := r.lowest()
		if low.group > r.next.group && low.object == 0 {
			// Nothing of the current Group waits, and the next Group has
			// started: the current one is over.
			r.next = low
			continue
		}
		if all || len(r.pending) > r.window {
			r.skipped++
			r.next = low
			continue
		}
		break
	}
	return due
}

// lowest returns the earliest location waiting. pending must not be empty.
func (r *objectOrder) lowest() location {
	var low location
	first := true
	for loc := range r.pending {
		if first || loc.before(low) {
			low, first = loc, false
		}
	}
	return low
}
