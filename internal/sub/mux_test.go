package sub

import (
	"bytes"
	"encoding/base64"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/require"

	"github.com/Eyevinn/moqlivemock/internal"
)

// TestMuxLeavesOutSubtitles: subtitle objects reach MuxSample when mlmsub runs
// with both -muxout and -subsname. The mux has no track for them, so it must
// leave them out and go on with video and audio.
func TestMuxLeavesOutSubtitles(t *testing.T) {
	asset, err := internal.LoadAsset("../../assets/test10s", 1, 1)
	require.NoError(t, err)
	require.NoError(t, asset.AddSubtitleTracks([]string{"en"}, nil))

	var out bytes.Buffer
	mux := NewCmafMux(&out)
	const groupNr = 1000
	objects := map[string][]byte{}
	for mediaType, name := range map[string]string{
		"video": "video_400kbps_avc",
		"audio": "audio_monotonic_128kbps_aac",
	} {
		ct := asset.GetTrackByName(name)
		require.NotNil(t, ct)
		initData, err := ct.SpecData.GenCMAFInitData()
		require.NoError(t, err)
		require.NoError(t, mux.AddInit(base64.StdEncoding.EncodeToString(initData), mediaType))
		mg, err := internal.GenMoQGroup(ct, groupNr, 1, internal.MoqGroupDurMS, "cmaf")
		require.NoError(t, err)
		objects[mediaType] = mg.MoQObjects[0]
	}
	mg, err := internal.GenSubtitleGroup(asset.SubtitleTracks[0], groupNr, internal.MoqGroupDurMS, "cmaf")
	require.NoError(t, err)

	require.NoError(t, mux.MuxSample(objects["video"], "video"))
	before := out.Len()
	require.NoError(t, mux.MuxSample(mg.MoQObjects[0], "subs"))
	require.Equal(t, before, out.Len(), "nothing is written for a subtitle object")
	require.NoError(t, mux.MuxSample(objects["audio"], "audio"))

	f, err := mp4.DecodeFile(&out)
	require.NoError(t, err)
	var trackIDs []uint32
	for _, seg := range f.Segments {
		for _, frag := range seg.Fragments {
			trackIDs = append(trackIDs, frag.Moof.Traf.Tfhd.TrackID)
		}
	}
	require.Equal(t, []uint32{1, 2}, trackIDs)
}
