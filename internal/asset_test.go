package internal

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Eyevinn/locmaf"
	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrepareTrack(t *testing.T) {
	testCases := []struct {
		desc          string
		filePath      string
		contentType   string
		language      string
		timeScale     int
		duration      int
		sampleDur     int
		nrSamples     int
		gopLength     int
		sampleBitrate int
	}{
		{
			desc:          "video_400kbps_avc",
			filePath:      "../assets/test10s/video_400kbps_avc.mp4",
			contentType:   "video",
			timeScale:     12800,
			duration:      128000,
			sampleDur:     512,
			nrSamples:     250,
			gopLength:     25,
			sampleBitrate: 375758,
		},
		{
			desc:          "audio_128kbps_aac",
			filePath:      "../assets/test10s/audio_monotonic_128kbps_aac.mp4",
			contentType:   "audio",
			timeScale:     48000,
			duration:      469 * 1024,
			sampleDur:     1024,
			nrSamples:     469,
			gopLength:     1,
			sampleBitrate: 128001,
			language:      "und",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			fh, err := os.Open(tc.filePath)
			require.NoError(t, err)
			ct, err := InitContentTrack(fh, tc.desc, 1, 1)
			require.NoError(t, err)
			require.Equal(t, tc.contentType, ct.ContentType, "contentType")
			require.Equal(t, tc.timeScale, int(ct.TimeScale), "timeScale")
			require.Equal(t, tc.duration, int(ct.Duration), "duration")
			require.Equal(t, tc.sampleDur, int(ct.SampleDur), "sampleDur")
			require.Equal(t, tc.nrSamples, int(ct.NrSamples), "nrSamples")
			require.Equal(t, tc.gopLength, int(ct.GopLength), "gopLength")
			require.Equal(t, tc.sampleBitrate, int(ct.SampleBitrate), "sampleBitrate")
		})
	}
}

// TestAACLoopWrap verifies that the AAC asset (469 uniform 1024-ts samples,
// 10.005333 s of music) produces an emission pattern that averages exactly
// 10 s of music per wall-clock loop over the 4-loop / 40 s / 1875-frame
// period. The snap-logic in CalcSample handles the [469,469,469,468] cycle
// implicitly via integer modulo against LoopDur=480000. The drift-free
// invariant — that effective music time equals 40 s exactly at nr=1875 —
// is what eliminates the Safari per-loop latency creep.
func TestAACLoopWrap(t *testing.T) {
	fh, err := os.Open("../assets/test10s/audio_monotonic_128kbps_aac.mp4")
	require.NoError(t, err)
	defer fh.Close()
	ct, err := InitContentTrack(fh, "aac", 1, 1)
	require.NoError(t, err)

	require.Equal(t, uint32(48000), ct.TimeScale)
	require.Equal(t, uint32(1024), ct.SampleDur)
	require.Equal(t, 469, len(ct.Samples), "expected 469 uniform music samples")
	// Mimic what setLoopDuration assigns for audio in a non-zero group.
	ct.LoopDur = 10 * ct.TimeScale // 480000

	cases := []struct {
		nr   uint64
		bmdt uint64
		orig uint64
		desc string
	}{
		{0, 0, 0, "first emitted fragment"},
		{1, 1024, 1, "second fragment"},
		{46, 47104, 46, "last fragment of group 0"},
		{47, 48128, 47, "first fragment of group 1"},
		{468, 479232, 468, "last source sample of loop 0"},
		{469, 480256, 0, "loop 1 wrap → source idx 0"},
		{937, 959488, 468, "last source sample of loop 1"},
		{938, 960512, 0, "loop 2 wrap → source idx 0"},
		{1406, 1439744, 468, "last source sample of loop 2"},
		{1407, 1440768, 0, "loop 3 wrap → source idx 0"},
		// Loop 3 only consumes 468 source samples (the snap-to-frame in
		// CalcSample makes the 4th loop in each period one frame shorter),
		// keeping the cumulative pattern correct.
		{1874, 1918976, 467, "last sample of the 468-frame 4th loop"},
		{1875, 1920000, 0, "period reset (4th wrap) — back to source idx 0"},
	}
	for _, c := range cases {
		bmdt, orig := ct.CalcSample(c.nr)
		require.Equalf(t, c.bmdt, bmdt, "BMDT for nr=%d (%s)", c.nr, c.desc)
		require.Equalf(t, c.orig, orig, "origNr for nr=%d (%s)", c.nr, c.desc)
	}

	// Drift-free invariant: after 1875 emitted frames, the effective music
	// time is *exactly* 40 s in this track's timescale. This is the property
	// that prevents per-loop latency creep.
	require.Equal(t, uint64(40)*uint64(ct.TimeScale), uint64(1875)*uint64(ct.SampleDur))
}

// TestAACGroupBounds verifies the MoQ group boundaries (samples per 1-s
// wall-clock group) for AAC. With SampleDur=1024 at TS=48000 a 1-s group
// holds 48000/1024 = 46.875 frames, so groups have 47 samples except group 7
// (which lands on the exact integer boundary 8*48000 = 375*1024).
func TestAACGroupBounds(t *testing.T) {
	fh, err := os.Open("../assets/test10s/audio_monotonic_128kbps_aac.mp4")
	require.NoError(t, err)
	defer fh.Close()
	ct, err := InitContentTrack(fh, "aac", 1, 1)
	require.NoError(t, err)

	cases := []struct {
		groupNr                uint64
		expectStart, expectEnd uint64
	}{
		{0, 0, 47},     // 47 samples
		{1, 47, 94},    // 47
		{2, 94, 141},   // 47
		{3, 141, 188},  // 47
		{4, 188, 235},  // 47
		{5, 235, 282},  // 47
		{6, 282, 329},  // 47
		{7, 329, 375},  // 46  (8*48000 = 375*1024 exactly → no ceil bump)
		{8, 375, 422},  // 47
		{9, 422, 469},  // 47  (last samples before the loop wrap)
		{10, 469, 516}, // 47  (straddles the wrap; first sample is loop 1 source idx 0)
	}
	for _, c := range cases {
		startNr, endNr := calcMoQGroup(ct, c.groupNr, MoqGroupDurMS)
		require.Equalf(t, c.expectStart, startNr, "startNr for group %d", c.groupNr)
		require.Equalf(t, c.expectEnd, endNr, "endNr for group %d", c.groupNr)
	}
}

// TestSetLoopDuration covers loop durations well past the point where the
// ms x timescale products leave uint32 range (issue #143): Duration*1000 wraps
// at 47.7 s for a 90 kHz video track, and loopDurMS*TimeScale wraps at 89.5 s
// for a 48 kHz audio track. Both used to turn a perfectly good asset into
// "not compatible with loop duration".
func TestSetLoopDuration(t *testing.T) {
	// ticks converts a duration in ms to track ticks in uint64, so that the
	// test data itself does not overflow what it is testing.
	ticks := func(durMS uint64, timeScale uint32) uint32 {
		return uint32(durMS * uint64(timeScale) / 1000)
	}
	video := func(name string, timeScale, duration uint32) ContentTrack {
		return ContentTrack{Name: name, ContentType: "video", TimeScale: timeScale, Duration: duration}
	}
	audio := func(name string, timeScale, duration uint32) ContentTrack {
		return ContentTrack{Name: name, ContentType: "audio", TimeScale: timeScale, Duration: duration}
	}

	cases := []struct {
		desc      string
		video     []ContentTrack
		audio     []ContentTrack
		loopDurMS uint32
		loopDur   map[string]uint32
		wantErr   string
	}{
		{
			desc:      "10s, like the bundled test asset",
			video:     []ContentTrack{video("v", 12800, ticks(10_000, 12800))},
			audio:     []ContentTrack{audio("a", 48000, ticks(10_000, 48000))},
			loopDurMS: 10_000,
			loopDur:   map[string]uint32{"v": 128_000, "a": 480_000},
		},
		{
			desc:      "60s at 90kHz, where Duration*1000 alone leaves uint32",
			video:     []ContentTrack{video("v", 90000, ticks(60_000, 90000))},
			audio:     []ContentTrack{audio("a", 48000, ticks(60_000, 48000))},
			loopDurMS: 60_000,
			loopDur:   map[string]uint32{"v": 5_400_000, "a": 2_880_000},
		},
		{
			desc:      "230s, where loopDurMS*TimeScale leaves uint32 for 48kHz audio",
			video:     []ContentTrack{video("v", 12800, ticks(230_000, 12800))},
			audio:     []ContentTrack{audio("a", 48000, ticks(230_000, 48000))},
			loopDurMS: 230_000,
			loopDur:   map[string]uint32{"v": 2_944_000, "a": 11_040_000},
		},
		{
			desc:  "audio longer than the loop is cut at the loop point",
			video: []ContentTrack{video("v", 12800, ticks(230_000, 12800))},
			// 10782 AAC frames, i.e. the first frame boundary past 230 s.
			audio:     []ContentTrack{audio("a", 48000, 10782*1024)},
			loopDurMS: 230_000,
			loopDur:   map[string]uint32{"v": 2_944_000, "a": 11_040_000},
		},
		{
			desc:  "audio shorter than the loop is rejected",
			video: []ContentTrack{video("v", 12800, ticks(230_000, 12800))},
			// One AAC frame short of covering the loop.
			audio:   []ContentTrack{audio("a", 48000, 10781*1024)},
			wantErr: "altGroup 2 audio track a is shorter than the loop duration",
		},
		{
			desc: "video rendition of another duration is rejected",
			video: []ContentTrack{
				video("v", 12800, ticks(230_000, 12800)),
				video("v2", 12800, ticks(230_000, 12800)-1),
			},
			audio:   []ContentTrack{audio("a", 48000, ticks(230_000, 48000))},
			wantErr: "altGroup 1 track v2 not compatible with loop duration",
		},
	}

	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			a := &Asset{Name: "test"}
			for _, tracks := range [][]ContentTrack{c.video, c.audio} {
				if len(tracks) == 0 {
					continue
				}
				a.AltGroups = append(a.AltGroups, AltGroup{ID: uint32(len(a.AltGroups)) + 1, Tracks: tracks})
			}
			err := a.setLoopDuration()
			if c.wantErr != "" {
				require.EqualError(t, err, c.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, c.loopDurMS, a.LoopDurMS, "loop duration in ms")
			for _, ag := range a.AltGroups {
				for _, track := range ag.Tracks {
					want, ok := c.loopDur[track.Name]
					require.Truef(t, ok, "no expected LoopDur for track %s", track.Name)
					require.Equalf(t, want, track.LoopDur, "LoopDur for track %s", track.Name)
				}
			}
		})
	}
}

func TestLoadAsset(t *testing.T) {
	asset, err := LoadAsset("../assets/test10s", 1, 1)
	require.NoError(t, err)
	require.NotNil(t, asset)

	// Check asset name
	require.Equal(t, "test10s", asset.Name)

	// Collect all tracks by contentType
	trackCounts := map[string]int{}
	for _, ag := range asset.AltGroups {
		for _, track := range ag.Tracks {
			trackCounts[track.ContentType]++
		}
	}
	// Expect 6 audio and 6 video tracks
	require.Equal(t, 6, trackCounts["audio"], "should have 6 audio tracks")
	require.Equal(t, 9, trackCounts["video"], "should have 9 video tracks")

	// Check that track names match the files
	var expectedNames = map[string]bool{
		"audio_monotonic_128kbps_aac":  true,
		"audio_monotonic_128kbps_opus": true,
		"audio_monotonic_192kbps_ac3":  true,
		"audio_scale_128kbps_aac":      true,
		"audio_scale_128kbps_opus":     true,
		"audio_scale_192kbps_ac3":      true,
		"video_400kbps_avc":            true,
		"video_600kbps_avc":            true,
		"video_900kbps_avc":            true,
		"video_400kbps_hevc":           true,
		"video_600kbps_hevc":           true,
		"video_900kbps_hevc":           true,
		"video_400kbps_av1":            true,
		"video_600kbps_av1":            true,
		"video_900kbps_av1":            true,
	}
	for _, ag := range asset.AltGroups {
		for _, track := range ag.Tracks {
			_, ok := expectedNames[track.Name]
			require.True(t, ok, "unexpected track name: %s", track.Name)
		}
	}

	// Video tracks are ordered AVC, then HEVC, then AV1, and by bitrate
	// ascending within a codec. The codec order is deliberate rather than
	// alphabetical: a player that defaults to the first video track should
	// land on the widest support (AVC) and never on AV1, whose CTA-608 rides
	// in a metadata OBU that SEI-based receivers do not read.
	var videoCodecs []string
	var videoBitrates []int
	var videoNames []string
	for _, ag := range asset.AltGroups {
		if len(ag.Tracks) > 0 && ag.Tracks[0].ContentType == "video" {
			for _, track := range ag.Tracks {
				videoCodecs = append(videoCodecs, track.SpecData.Codec())
				videoBitrates = append(videoBitrates, int(track.SampleBitrate))
				videoNames = append(videoNames, track.Name)
			}
		}
	}
	for i := 1; i < len(videoBitrates); i++ {
		if videoCodecs[i-1] == videoCodecs[i] {
			require.LessOrEqual(t, videoBitrates[i-1], videoBitrates[i],
				"video tracks not in bitrate order within codec: got %v (%v)", videoBitrates, videoNames)
		} else {
			require.Less(t, videoCodecRank(videoCodecs[i-1]), videoCodecRank(videoCodecs[i]),
				"video tracks not in AVC, HEVC, AV1 order: got %v (%v)", videoCodecs, videoNames)
		}
	}

	// Audio tracks are ordered AAC, then Opus, then AC-3, and by bitrate
	// ascending within a codec, for the same reason: AC-3 is the narrowest
	// (Firefox cannot decode it, and the WebCodecs path handles only AAC and
	// Opus), so it must never be what a defaulting player picks.
	var audioCodecs []string
	var audioBitrates []int
	var audioNames []string
	for _, ag := range asset.AltGroups {
		if len(ag.Tracks) > 0 && ag.Tracks[0].ContentType == "audio" {
			for _, track := range ag.Tracks {
				audioCodecs = append(audioCodecs, track.SpecData.Codec())
				audioBitrates = append(audioBitrates, int(track.SampleBitrate))
				audioNames = append(audioNames, track.Name)
			}
		}
	}
	for i := 1; i < len(audioBitrates); i++ {
		if audioCodecRank(audioCodecs[i-1]) == audioCodecRank(audioCodecs[i]) {
			require.LessOrEqual(t, audioBitrates[i-1], audioBitrates[i],
				"audio tracks not in bitrate order within codec: got %v (%v)", audioBitrates, audioNames)
		} else {
			require.Less(t, audioCodecRank(audioCodecs[i-1]), audioCodecRank(audioCodecs[i]),
				"audio tracks not in AAC, Opus, AC-3 order: got %v (%v)", audioCodecs, audioNames)
		}
	}

	// Check that video group has a lower altGroupID than audio group
	var videoGroupID, audioGroupID uint32
	for _, ag := range asset.AltGroups {
		if len(ag.Tracks) > 0 {
			switch ag.Tracks[0].ContentType {
			case "video":
				videoGroupID = ag.ID
			case "audio":
				audioGroupID = ag.ID
			}
		}
	}
	if videoGroupID != 0 && audioGroupID != 0 {
		require.Less(t, videoGroupID, audioGroupID,
			"video group altGroupID should be less than audio group altGroupID")
	}
	require.Equal(t, 10000, int(asset.LoopDurMS), "loop duration should be 10000ms")
	for _, ag := range asset.AltGroups {
		for _, track := range ag.Tracks {
			require.Equal(t, int(10*track.TimeScale), int(track.LoopDur),
				"loop duration should be 10s in timescale")
		}
	}
	cat, err := asset.GenCMAFCatalogEntry("cmsf/clear", ProtectionNone, 1234567890000)
	require.NoError(t, err)
	require.NotNil(t, cat)
	// Each rendition is published in both CMAF and LOCMAF packaging, so the
	// unified catalog has twice as many media tracks as before (15 -> 30).
	require.Equal(t, 30, len(cat.Tracks))
	cmafCount, locmafCount := 0, 0
	for _, track := range cat.Tracks {
		require.Equal(t, "cmsf/clear", track.Namespace)
		switch track.Packaging {
		case "cmaf":
			cmafCount++
		case "locmaf":
			locmafCount++
			require.Equal(t, "version="+locmaf.Version, track.PackagingMetadata)
			require.Empty(t, track.LocmafVersion)
		}
	}
	require.Equal(t, cmafCount, locmafCount, "equal number of cmaf and locmaf variants")
}

func TestCreateProtectedTracksDoesNotMutateOriginalTrackInit(t *testing.T) {
	tracksByType, err := parseTracks("../assets/test10s", 1, 1)
	require.NoError(t, err)

	origVideo := tracksByType["video"][0]
	videoInitBefore, err := origVideo.SpecData.GenCMAFInitData()
	require.NoError(t, err)

	kidStr := "39112233445566778899aabbccddeeff"
	keyStr := "40112233445566778899aabbccddeeff"
	ivStr := "41112233445566778899aabbccddeeff"
	drm, err := ParseCENCflags("cenc", kidStr, keyStr, ivStr, "http://localhost:8081/clearkey")
	require.NoError(t, err)

	err = createProtectedTracks(tracksByType, drm, "_drm", ProtectionDRM)
	require.NoError(t, err)

	origVideoAfter := tracksByType["video"][0]
	videoInitAfter, err := origVideoAfter.SpecData.GenCMAFInitData()
	require.NoError(t, err)
	require.Equal(t, videoInitBefore, videoInitAfter, "original video init data should be unchanged")

	protectedVideo := tracksByType["video"][len(tracksByType["video"])-1]
	require.NotNil(t, protectedVideo.cenc)
	require.NotEmpty(t, protectedVideo.contentProtectionRefIDs)
	require.NotNil(t, protectedVideo.ipd)
	protectedVideoInit, err := protectedVideo.SpecData.GenCMAFInitData()
	require.NoError(t, err)
	require.NotEqual(t, videoInitBefore, protectedVideoInit, "protected track should have modified init data")
}

// TestCMSFCatalogOpusCodec checks that the CMAF and LOCMAF Opus tracks carry
// the codecs string "opus", which MSE accepts, and not the sample entry 4CC
// "Opus", which the init segment keeps.
func TestCMSFCatalogOpusCodec(t *testing.T) {
	asset, err := LoadAsset("../assets/test10s", 1, 1)
	require.NoError(t, err)
	cat, err := asset.GenCMAFCatalogEntry("cmsf/clear", ProtectionNone, 0)
	require.NoError(t, err)

	opusTracks := 0
	for i := range cat.Tracks {
		tr := &cat.Tracks[i]
		if !strings.Contains(tr.Name, "opus") {
			continue
		}
		opusTracks++
		assert.Equal(t, "opus", tr.Codec, tr.Name)
		initData, ok := cat.InitDataFor(tr)
		require.True(t, ok, tr.Name)
		raw, err := base64.StdEncoding.DecodeString(initData)
		require.NoError(t, err)
		f, err := mp4.DecodeFileSR(bits.NewFixedSliceReader(raw))
		require.NoError(t, err)
		sampleEntry, err := f.Init.Moov.Trak.Mdia.Minf.Stbl.Stsd.GetSampleDescription(0)
		require.NoError(t, err)
		assert.Equal(t, "Opus", sampleEntry.Type(), tr.Name)
	}
	assert.Equal(t, 4, opusTracks, "two Opus renditions, each as CMAF and LOCMAF")
}

// TestUnifiedCatalogSharesInitData verifies that the CMAF and LOCMAF variants
// of each rendition reference a single shared entry in the InitDataList
// (draft-ietf-moq-msf-02 initRef), and that every initRef resolves.
func TestUnifiedCatalogSharesInitData(t *testing.T) {
	asset, err := LoadAsset("../assets/test10s", 1, 1)
	require.NoError(t, err)

	cat, err := asset.GenCMAFCatalogEntry("cmsf/clear", ProtectionNone, 1234567890000)
	require.NoError(t, err)
	require.NotEmpty(t, cat.Tracks)
	assert.Equal(t, "draft-02", cat.Version)

	// Locate a CMAF video track and its LOCMAF counterpart.
	var cmafVideo, locmafVideo *Track
	for i := range cat.Tracks {
		tr := &cat.Tracks[i]
		if tr.Role != "video" {
			continue
		}
		if tr.Packaging == "cmaf" && cmafVideo == nil {
			cmafVideo = tr
		}
		if tr.Packaging == "locmaf" && locmafVideo == nil {
			locmafVideo = tr
		}
	}
	require.NotNil(t, cmafVideo)
	require.NotNil(t, locmafVideo)

	// The LOCMAF variant is named <cmaf>_locmaf and shares the same initRef.
	require.Equal(t, cmafVideo.Name+LocmafTrackSuffix, locmafVideo.Name)
	require.NotEmpty(t, cmafVideo.InitRef)
	require.Equal(t, cmafVideo.InitRef, locmafVideo.InitRef)

	// The shared init data resolves to a valid CMAF init segment.
	data, ok := cat.InitDataFor(cmafVideo)
	require.True(t, ok)
	require.NotEmpty(t, data)
	initBytes, err := base64.StdEncoding.DecodeString(data)
	require.NoError(t, err)
	f, err := mp4.DecodeFileSR(bits.NewFixedSliceReader(initBytes))
	require.NoError(t, err)
	require.NotNil(t, f.Init)
	require.NotNil(t, f.Init.Moov)

	// Every track's initRef must resolve in the InitDataList.
	for i := range cat.Tracks {
		tr := &cat.Tracks[i]
		if tr.InitRef != "" {
			_, ok := cat.InitDataFor(tr)
			require.True(t, ok, "initRef %q for track %q must resolve", tr.InitRef, tr.Name)
		}
	}
}

func TestGen20sCMAFStreams(t *testing.T) {
	asset, err := LoadAsset("../assets/test10s", 1, 1)
	require.NoError(t, err)
	require.NotNil(t, asset)

	tmpDir := t.TempDir()
	// Look up tracks by name (not group/index): the video group is sorted by
	// codec string, so positional indices are not stable across codecs.
	cases := []struct {
		name string
	}{
		{"video_400kbps_av1"},
		{"video_600kbps_av1"},
		{"video_900kbps_av1"},
		{"video_400kbps_avc"},
		{"video_600kbps_avc"},
		{"video_900kbps_avc"},
		{"video_400kbps_hevc"},
		{"video_600kbps_hevc"},
		{"video_900kbps_hevc"},
		{"audio_monotonic_128kbps_aac"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := asset.GetTrackByName(tc.name)
			require.NotNil(t, tr, "track %s should exist", tc.name)
			outFile := filepath.Join(tmpDir, tc.name+".mp4")
			ofh, err := os.Create(outFile)
			require.NoError(t, err)
			spc := tr.SpecData
			data, err := spc.GenCMAFInitData()
			require.NoError(t, err)
			_, err = ofh.Write(data)
			require.NoError(t, err)
			nrSamples := int(20 * tr.TimeScale / tr.SampleDur)
			groupNr := uint32(0)
			for nr := range nrSamples {
				chunk, err := tr.GenCMAFChunk(groupNr, uint64(nr), uint64(nr+1), nil, nil, nil)
				require.NoError(t, err)
				_, err = ofh.Write(chunk)
				require.NoError(t, err)
			}
			ofh.Close()
			fh, err := os.Open(outFile)
			require.NoError(t, err)
			defer fh.Close()
			mp4f, err := mp4.DecodeFile(fh)
			require.NoError(t, err)
			require.Equal(t, 1, len(mp4f.Segments))
			require.Equal(t, nrSamples, len(mp4f.Segments[0].Fragments))
			for _, frag := range mp4f.Segments[0].Fragments {
				// Tfdt version will be 0 at start, but 1 as needed
				// for big enough timestamps (64-bit need)
				require.Equal(t, 0, int(frag.Moof.Traf.Tfdt.Version))
				// Size of fragment should be 100 bytes for tfdt version 0
				// and exactly one sample without compositionTimeOffset.
				require.Equal(t, 100, int(frag.Moof.Size()))
			}
		})
	}
}

func TestClearKeyDecryptionMatchExcatly(t *testing.T) {
	kidStr := "39112233445566778899aabbccddeeff"
	keyStr := "40112233445566778899aabbccddeeff"
	ivStr := "41112233445566778899aabbccddeeff"
	schemes := []string{"cbcs", "cenc"}
	for _, scheme := range schemes {
		eccp, err := ParseCENCflags(scheme, kidStr, keyStr, ivStr, "http://localhost:8081/clearkey")
		require.NoError(t, err)
		checkDecryptedTracksMatchExactly(t, eccp, "_eccp")
	}
}

func TestCommercialDRMDecryptionMatchExactly(t *testing.T) {
	drm, err := ConfigureDRMFromFile("../assets/testdrm/drm_config_test.json")
	require.NoError(t, err)
	checkDecryptedTracksMatchExactly(t, drm, "_drm")
}

func TestGetSubtitleTrackByName(t *testing.T) {
	asset, err := LoadAsset("../assets/test10s", 1, 1)
	require.NoError(t, err)

	err = asset.AddSubtitleTracks([]string{"en", "sv"}, []string{"en"})
	require.NoError(t, err)

	t.Run("found wvtt", func(t *testing.T) {
		st := asset.GetSubtitleTrackByName("subs_wvtt_en")
		require.NotNil(t, st)
		assert.Equal(t, "subs_wvtt_en", st.Name)
		assert.Equal(t, SubtitleFormatWVTT, st.Format)
		assert.Equal(t, "en", st.Language)
	})

	t.Run("found stpp", func(t *testing.T) {
		st := asset.GetSubtitleTrackByName("subs_stpp_en")
		require.NotNil(t, st)
		assert.Equal(t, SubtitleFormatSTPP, st.Format)
	})

	t.Run("not found", func(t *testing.T) {
		assert.Nil(t, asset.GetSubtitleTrackByName("nonexistent"))
	})
}

func TestAddSubtitleTracks(t *testing.T) {
	asset := &Asset{}

	err := asset.AddSubtitleTracks([]string{"en", "sv"}, []string{"fr"})
	require.NoError(t, err)
	assert.Equal(t, 3, len(asset.SubtitleTracks))
	assert.Equal(t, "subs_wvtt_en", asset.SubtitleTracks[0].Name)
	assert.Equal(t, "subs_wvtt_sv", asset.SubtitleTracks[1].Name)
	assert.Equal(t, "subs_stpp_fr", asset.SubtitleTracks[2].Name)
}

func TestAddSubtitleTracksEmpty(t *testing.T) {
	asset := &Asset{}

	err := asset.AddSubtitleTracks([]string{}, []string{})
	require.NoError(t, err)
	assert.Equal(t, 0, len(asset.SubtitleTracks))
}

func checkDecryptedTracksMatchExactly(t *testing.T, drm *DRMInfo, suffix string) {
	var drmAsset *Asset
	var err error
	if suffix == "_eccp" {
		drmAsset, err = LoadAssetWithProtection("../assets/test10s", 1, 1, nil, drm)
	} else {
		drmAsset, err = LoadAssetWithProtection("../assets/test10s", 1, 1, drm, nil)
	}
	require.NoError(t, err)
	require.NotNil(t, drmAsset)

	asset, err := LoadAsset("../assets/test10s", 1, 1)
	require.NoError(t, err)
	require.NotNil(t, asset)

	tmpDir := t.TempDir()
	// Look up tracks by name: the video group is sorted by codec string, so
	// positional indices are not stable across codecs. Cover every video
	// codec (AV1, AVC, HEVC) plus AAC and Opus audio.
	cases := []struct {
		name string
	}{
		{"video_400kbps_av1"},
		{"video_400kbps_avc"},
		{"video_400kbps_hevc"},
		{"audio_monotonic_128kbps_aac"},
		{"audio_monotonic_128kbps_opus"},
	}

	encryptionStatuses := []string{"original", "encrypted"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var files []*mp4.File
			originalTrack := asset.GetTrackByName(tc.name)
			require.NotNil(t, originalTrack, "track %s should exist", tc.name)
			for _, encryptionStatus := range encryptionStatuses {
				var tr *ContentTrack
				switch encryptionStatus {
				case "original":
					tr = originalTrack
				case "encrypted":
					protectedName := originalTrack.Name + suffix
					tr = drmAsset.GetTrackByName(protectedName)
					require.NotNil(t, tr, "could not find protected track %s", protectedName)
				}
				outFile := filepath.Join(tmpDir, tc.name+encryptionStatus+".mp4")
				ofh, err := os.Create(outFile)
				require.NoError(t, err)
				spc := tr.SpecData
				initData, err := spc.GenCMAFInitData()
				require.NoError(t, err)
				_, err = ofh.Write(initData)
				require.NoError(t, err)
				nrSamples := int(3 * tr.TimeScale / tr.SampleDur)
				groupNr := uint32(0)
				for nr := range nrSamples {
					chunk, err := tr.GenCMAFChunk(groupNr, uint64(nr), uint64(nr+1), nil, nil, nil)
					if err != nil {
						t.Fatalf("chunk generation failed for track=%s codec=%s scheme=%s encStatus=%s chunkNr=%d: %v",
							tr.Name, tr.SpecData.Codec(), drm.ContentProtections[0].Scheme, encryptionStatus, nr, err)
					}
					_, err = ofh.Write(chunk)
					require.NoError(t, err)
				}
				ofh.Close()
				fh, err := os.Open(outFile)
				require.NoError(t, err)
				defer fh.Close()
				mp4f, err := mp4.DecodeFile(fh)
				require.NoError(t, err)

				//Decrypt CENC encrypted file and remove protection information
				if encryptionStatus == "encrypted" {
					sw := bits.NewFixedSliceWriter(int(mp4f.Init.Size()))
					err = mp4f.Init.EncodeSW(sw)
					require.NoError(t, err)
					decryptedInit, _, ipd, err := DecryptInit(sw.Bytes())
					require.NoError(t, err)

					// Replace encrypted init with decrypted one
					initDecoded, err := mp4.DecodeFileSR(bits.NewFixedSliceReader(decryptedInit))
					require.NoError(t, err)
					mp4f.Init = initDecoded.Init

					for _, seg := range mp4f.Segments {
						for i, frag := range seg.Fragments {
							sw = bits.NewFixedSliceWriter(int(frag.Size()))
							err = frag.EncodeSW(sw)
							require.NoError(t, err)
							decPayload, err := DecryptFragment(sw.Bytes(), ipd, drm.cenc.key)
							require.NoError(t, err)

							fsr := bits.NewFixedSliceReader(decPayload)
							fDec, err := mp4.DecodeFileSR(fsr)
							require.NoError(t, err)
							//Replace encrypted fragment with unencrypted fragment
							seg.Fragments[i] = fDec.Segments[0].Fragments[0]
						}
					}
				}
				files = append(files, mp4f)
			}
			// Encode original to bytes
			sw0 := bits.NewFixedSliceWriter(int(files[0].Size()))
			err = files[0].EncodeSW(sw0)
			require.NoError(t, err)

			// Encode decrypted to bytes
			sw1 := bits.NewFixedSliceWriter(int(files[1].Size()))
			err = files[1].EncodeSW(sw1)
			require.NoError(t, err)

			// Check that the encoded bytes match exactly
			require.Equal(t, sw0.Bytes(), sw1.Bytes(), "Encoded files should be identical")
		})
	}
}
