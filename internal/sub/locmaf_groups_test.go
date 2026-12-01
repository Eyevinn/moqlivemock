package sub

import (
	"path/filepath"
	"testing"

	"github.com/Eyevinn/locmaf"
	"github.com/Eyevinn/moqlivemock/internal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocmafStatesPerGroup(t *testing.T) {
	s := newLocmafStates(2)
	g1 := s.get(1, 0)
	assert.Same(t, g1, s.get(1, 1), "later objects of a group share its state")
	g2 := s.get(2, 0)
	assert.NotSame(t, g1, g2, "each group has a state of its own")
	assert.Same(t, g1, s.get(1, 2), "an earlier group keeps its state while a later one runs")
	assert.NotSame(t, g1, s.get(1, 0), "object 0 starts its group afresh")

	s.get(3, 0) // group 2 is now the least recently used, and is dropped.
	assert.Len(t, s.states, 2)
	assert.NotSame(t, g2, s.get(2, 1), "a dropped group gets an empty state")
}

// locmafObject is one LOCMAF Object of a test track and the location it was
// published at.
type locmafObject struct {
	group, object uint64
	payload       []byte
}

// TestLocmafInterleavedGroups decodes the Objects of two LOCMAF groups that
// interleave on arrival, as they can when each group comes on its own
// stream: a delta of group 5 arrives after the full header of group 6.
func TestLocmafInterleavedGroups(t *testing.T) {
	asset, err := internal.LoadAsset(filepath.Join("..", "..", "assets", "test10s"), 1, 1)
	require.NoError(t, err)
	track := asset.GetTrackByName("video_400kbps_avc")
	require.NotNil(t, track)
	moov := track.SpecData.GetInit().Moov

	// Publish group 5 (samples 0-2) and group 6 (samples 3-4), one sample
	// per Object and the group number as the sequence number, as mlmpub
	// does.
	var published []locmafObject
	sample := uint64(0)
	for _, g := range []struct{ group, objects uint64 }{{5, 3}, {6, 2}} {
		state := locmaf.NewState()
		for o := range g.objects {
			payload, err := track.GenLocmafChunk(uint32(g.group), sample, sample+1, state, nil, nil, nil)
			require.NoError(t, err)
			published = append(published, locmafObject{g.group, o, payload})
			sample++
		}
	}

	// What each Object decodes to, decoding every group in order.
	want := make(map[[2]uint64][]byte)
	inOrder := newLocmafStates(locmafGroupStates)
	for _, o := range published {
		chunk, err := decompressLocmafObject(o.payload, moov, inOrder.get(o.group, o.object))
		require.NoError(t, err)
		want[[2]uint64{o.group, o.object}] = chunk
	}

	// Arrival: 5/0, 5/1, 6/0, 5/2, 6/1.
	arrival := []locmafObject{published[0], published[1], published[3], published[2], published[4]}

	states := newLocmafStates(locmafGroupStates)
	for _, o := range arrival {
		chunk, err := decompressLocmafObject(o.payload, moov, states.get(o.group, o.object))
		require.NoError(t, err, "group %d object %d", o.group, o.object)
		assert.Equal(t, want[[2]uint64{o.group, o.object}], chunk, "group %d object %d", o.group, o.object)
	}

	// One state per track, reset at every Object 0, gets the late delta of
	// group 5 wrong: it is decoded on top of group 6.
	single := locmaf.NewState()
	var lateDelta []byte
	for _, o := range arrival {
		if o.object == 0 {
			single = locmaf.NewState()
		}
		chunk, err := decompressLocmafObject(o.payload, moov, single)
		if o.group == 5 && o.object == 2 {
			require.NoError(t, err)
			lateDelta = chunk
		}
	}
	assert.NotEqual(t, want[[2]uint64{5, 2}], lateDelta)

	// A delta of a group whose state has been dropped fails to decode, as
	// after a lost full header.
	for g := uint64(7); g < 7+locmafGroupStates; g++ {
		states.get(g, 0)
	}
	_, err = decompressLocmafObject(published[4].payload, moov, states.get(6, 1))
	assert.Error(t, err)
}
