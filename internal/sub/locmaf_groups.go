package sub

import (
	"slices"

	"github.com/Eyevinn/locmaf"
)

// locmafGroupStates is how many groups of a LOCMAF track mlmsub keeps
// decoder state for: the ones that most recently received an Object.
const locmafGroupStates = 4

// locmafStates keeps the LOCMAF decoder state of each MoQ group of a track.
//
// A locmaf.State is the in-group reference that delta headers are decoded
// against, so each group's Objects must be decoded against that group's own
// state, in Object order. Each group arrives on a stream of its own, and the
// Objects of two groups can interleave on arrival. With one state per track,
// a late delta of group N would be decoded on top of the full header of group
// N+1, which gives the chunk N+1's fields and leaves it as the reference for
// N+1's next delta, so both groups come out wrong.
type locmafStates struct {
	max    int
	states map[uint64]*locmaf.State
	recent []uint64 // groups by last use, least recent first
}

func newLocmafStates(max int) *locmafStates {
	return &locmafStates{max: max, states: make(map[uint64]*locmaf.State)}
}

// get returns the state to decode Object object of group with. Object 0
// starts its group with a fresh state. A later Object gets its group's
// state, or a fresh one if the group has none, because its Object 0 never
// came or its state was dropped; a delta header then fails to decode, as
// after a lost full header. Beyond max groups, the least recently used
// state is dropped.
func (s *locmafStates) get(group, object uint64) *locmaf.State {
	st, ok := s.states[group]
	if !ok || object == 0 {
		st = locmaf.NewState()
		s.states[group] = st
	}
	s.recent = slices.DeleteFunc(s.recent, func(g uint64) bool { return g == group })
	s.recent = append(s.recent, group)
	for len(s.recent) > s.max {
		delete(s.states, s.recent[0])
		s.recent = s.recent[1:]
	}
	return st
}
