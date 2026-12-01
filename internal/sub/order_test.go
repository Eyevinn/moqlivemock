package sub

import (
	"testing"

	"github.com/Eyevinn/moqtransport"
	"github.com/stretchr/testify/assert"
)

func obj(group, object uint64) *moqtransport.Object {
	return &moqtransport.Object{GroupID: group, ObjectID: object}
}

// pushAll pushes the objects in turn, and returns the locations handed on.
func pushAll(r *objectOrder, objects ...*moqtransport.Object) []location {
	var out []location
	for _, o := range objects {
		for _, d := range r.push(o) {
			out = append(out, location{d.GroupID, d.ObjectID})
		}
	}
	return out
}

func locs(pairs ...uint64) []location {
	var out []location
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, location{pairs[i], pairs[i+1]})
	}
	return out
}

func TestObjectOrderInOrder(t *testing.T) {
	r := newObjectOrder(4)
	got := pushAll(r, obj(5, 2), obj(5, 3), obj(6, 0), obj(6, 1), obj(8, 0))
	assert.Equal(t, locs(5, 2, 5, 3, 6, 0, 6, 1, 8, 0), got,
		"objects in order pass straight through, the first sets the start, and a new group ends the last")
	assert.Zero(t, r.late)
	assert.Zero(t, r.skipped)
}

func TestObjectOrderWithinGroup(t *testing.T) {
	// "object" stream mapping: each object on a stream of its own.
	r := newObjectOrder(4)
	assert.Equal(t, locs(1, 0), pushAll(r, obj(1, 0)))
	assert.Empty(t, pushAll(r, obj(1, 2), obj(1, 3)), "held behind the missing object 1")
	assert.Equal(t, locs(1, 1, 1, 2, 1, 3), pushAll(r, obj(1, 1)))
}

func TestObjectOrderNewGroupWaitsForItsStart(t *testing.T) {
	r := newObjectOrder(4)
	pushAll(r, obj(1, 0), obj(1, 1))
	assert.Empty(t, pushAll(r, obj(2, 1)), "group 2 cannot start before its first object")
	assert.Equal(t, locs(2, 0, 2, 1), pushAll(r, obj(2, 0)))
}

func TestObjectOrderHoldsNewGroupBehindGap(t *testing.T) {
	r := newObjectOrder(4)
	pushAll(r, obj(1, 0), obj(1, 2))
	assert.Empty(t, pushAll(r, obj(2, 0)), "group 1 has a gap, so it is not over")
	assert.Equal(t, locs(1, 1, 1, 2, 2, 0), pushAll(r, obj(1, 1)))
}

func TestObjectOrderDropsLate(t *testing.T) {
	r := newObjectOrder(4)
	pushAll(r, obj(1, 0), obj(1, 1), obj(2, 0))
	assert.Empty(t, pushAll(r, obj(1, 2)), "group 1 was taken to be over")
	assert.Equal(t, uint64(1), r.late)
	assert.Empty(t, pushAll(r, obj(2, 0)), "a duplicate is dropped too")
	assert.Equal(t, locs(2, 1), pushAll(r, obj(2, 1)))
}

func TestObjectOrderGivesUpOnGap(t *testing.T) {
	r := newObjectOrder(2)
	pushAll(r, obj(1, 0))
	assert.Empty(t, pushAll(r, obj(1, 2), obj(1, 3)))
	assert.Equal(t, locs(1, 2, 1, 3, 1, 4), pushAll(r, obj(1, 4)),
		"more than window objects wait, so object 1 is given up")
	assert.Equal(t, uint64(1), r.skipped)
	assert.Empty(t, pushAll(r, obj(1, 1)), "and dropped when it comes")
}

func TestObjectOrderFlush(t *testing.T) {
	r := newObjectOrder(8)
	pushAll(r, obj(1, 0), obj(1, 2), obj(3, 1), obj(3, 2))
	var got []location
	for _, d := range r.flush() {
		got = append(got, location{d.GroupID, d.ObjectID})
	}
	assert.Equal(t, locs(1, 2, 3, 1, 3, 2), got)
	assert.Empty(t, r.flush())
}
