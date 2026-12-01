package internal

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"

	"github.com/Eyevinn/locmaf"

	"github.com/Eyevinn/moqlivemock/internal/cc608"
)

const (
	trackID = 1

	// cmafObjectOverheadBytes models the per-object MoQ wire framing paid on
	// top of every CMAF chunk: ObjectID + payload-length + extension-count +
	// status varints (per draft-ietf-moq-transport-16). The subgroup header
	// (TrackAlias + GroupID + SubgroupID + Priority) is amortised across
	// dozens of objects per group and is small enough to round into this
	// constant rather than model separately.
	cmafObjectOverheadBytes = 8

	// locObjectOverheadBytes models the wire footprint of one MoQ subgroup
	// object header carrying a single LOC frame: same MoQ object framing as
	// CMAF plus the LOC Timestamp extension property (1 byte property ID +
	// vi64 µs-since-epoch ≈ 9 bytes). draft-ietf-moq-transport-16 +
	// draft-ietf-moq-loc-05 §2.3.1.1.
	locObjectOverheadBytes = cmafObjectOverheadBytes + 9

	// locVideoFrameMarkingBytes is the LOC Video Frame Marking property on
	// every video object: Type, Length and the one-byte marking
	// (draft-ietf-moq-loc-05 §2.3.2.2).
	locVideoFrameMarkingBytes = 3
)

// ProtectionType identifies how a track is encrypted.
type ProtectionType int

const (
	ProtectionNone ProtectionType = iota
	ProtectionDRM                 // Commercial DRM (Widevine/PlayReady/FairPlay via CPIX)
	ProtectionECCP                // ClearKey / ECCP (explicit key over HTTP)
)

// cta608CC1Eng is the catalog accessibility descriptor advertised on a video
// track when in-band CTA-608 captions are enabled for it. It signals a single
// CEA-608 service, CC1, in English, using the SCTE DASH accessibility scheme
// (draft-ietf-moq-msf-02 Section 5.2.44). It is shared by both the CMAF and
// LOCMAF variants of a captioned rendition; treat it as read-only.
var cta608CC1Eng = []Accessibility{{Scheme: "urn:scte:dash:cc:cea-608:2015", Value: "CC1=eng"}}

type ContentTrack struct {
	Name                    string
	ContentType             string
	Language                string
	SampleBitrate           uint32
	TimeScale               uint32
	Duration                uint32
	GopLength               uint32
	SampleDur               uint32
	NrSamples               uint32
	LoopDur                 uint32 // Loop duration in local timescale
	SampleBatch             int
	Samples                 []mp4.FullSample
	SpecData                CodecSpecificData
	Protection              ProtectionType
	contentProtectionRefIDs []string
	cenc                    *CENCInfo
	ipd                     *mp4.InitProtectData
	// currentIV is the per-track running IV used for encrypting the next fragment.
	// mp4.EncryptFragment chains IVs across fragments (incremented by the number of
	// encrypted AES blocks) so that callers using the same key avoid IV reuse.
	currentIV []byte
	// cc608 is the optional CTA-608 caption generator for a video track. A nil
	// generator (the default) means captions are off; it is nil-safe, so all
	// caption logic is a complete no-op unless SetCC608Generator installs an
	// enabled generator. Only ever set on video tracks.
	cc608 *cc608.Generator
}

type Asset struct {
	Name           string
	AltGroups      []AltGroup
	LoopDurMS      uint32
	SubtitleTracks []*SubtitleTrack
	Drm            *DRMInfo
	Eccp           *DRMInfo
}

type CodecSpecificData interface {
	GenCMAFInitData() ([]byte, error)
	Codec() string
	GetInit() *mp4.InitSegment
	Clone() (CodecSpecificData, error)
}

// AltGroup is an MSF/CMSF altGroup: alternate renditions of the same content,
// of which a receiver picks one. It is not a MoQ group of objects.
type AltGroup struct {
	ID     uint32
	Tracks []ContentTrack
}

// GetTrackByName returns a pointer to a ContentTrack with the given name, or nil if not found.
func (a *Asset) GetTrackByName(name string) *ContentTrack {
	for _, ag := range a.AltGroups {
		for _, ct := range ag.Tracks {
			if ct.Name == name {
				return &ct
			}
		}
	}
	return nil
}

// GetSubtitleTrackByName returns a pointer to a SubtitleTrack with the given name, or nil if not found.
func (a *Asset) GetSubtitleTrackByName(name string) *SubtitleTrack {
	for _, st := range a.SubtitleTracks {
		if st.Name == name {
			return st
		}
	}
	return nil
}

// ResolveSubtitleTrack maps a catalog track name to its subtitle track and
// packaging: "cmaf" for the plain name, "locmaf" for the name with
// LocmafTrackSuffix. It returns nil if no subtitle track matches.
func (a *Asset) ResolveSubtitleTrack(name string) (*SubtitleTrack, string) {
	if st := a.GetSubtitleTrackByName(name); st != nil {
		return st, "cmaf"
	}
	if base, ok := strings.CutSuffix(name, LocmafTrackSuffix); ok {
		if st := a.GetSubtitleTrackByName(base); st != nil {
			return st, "locmaf"
		}
	}
	return nil, ""
}

// SetCC608Generator installs gen as the CTA-608 caption generator on every
// video content track of the asset. Audio and subtitle tracks are untouched.
// Passing a nil or disabled generator leaves captioning off (a complete no-op);
// the codec gate is applied later at serve time via cc608.CodecFor, which
// admits AVC, HEVC and AV1.
func (a *Asset) SetCC608Generator(gen *cc608.Generator) {
	for agi := range a.AltGroups {
		for ti := range a.AltGroups[agi].Tracks {
			if a.AltGroups[agi].Tracks[ti].ContentType == "video" {
				a.AltGroups[agi].Tracks[ti].cc608 = gen
			}
		}
	}
}

// CC608Generator returns the track's CTA-608 caption generator, or nil when
// captions are off. The returned *cc608.Generator is nil-safe.
func (t *ContentTrack) CC608Generator() *cc608.Generator {
	return t.cc608
}

// AddSubtitleTracks adds WVTT and STPP subtitle tracks for the given languages.
// wvttLangs and stppLangs are lists of language codes (e.g., "en", "sv").
// Track names are formatted as "subs_wvtt_{lang}" and "subs_stpp_{lang}".
// The tracks send one object per video object (see SubtitleCadence).
func (a *Asset) AddSubtitleTracks(wvttLangs, stppLangs []string) error {
	if err := a.addSubtitleTracks(SubtitleFormatWVTT, wvttLangs, false); err != nil {
		return err
	}
	return a.addSubtitleTracks(SubtitleFormatSTPP, stppLangs, false)
}

// AddPaintSubtitleTracks adds the experimental paint-model WVTC and STPC
// subtitle tracks for the given languages, named "subs_wvtc_{lang}" and
// "subs_stpc_{lang}". They carry the same cues as the WVTT and STPP tracks,
// but send a chunk that restates the previous one as an 8-byte no-change box.
// With stpcBody, a changed STPC chunk after the first of its group carries
// only the TTML body. The 4CCs are unregistered placeholders, so these tracks
// are strictly opt-in.
func (a *Asset) AddPaintSubtitleTracks(wvtcLangs, stpcLangs []string, stpcBody bool) error {
	if err := a.addSubtitleTracks(SubtitleFormatWVTC, wvtcLangs, false); err != nil {
		return err
	}
	return a.addSubtitleTracks(SubtitleFormatSTPC, stpcLangs, stpcBody)
}

func (a *Asset) addSubtitleTracks(format SubtitleFormat, langs []string, body bool) error {
	cadence := a.subtitleCadence()
	for _, lang := range langs {
		name := fmt.Sprintf("subs_%s_%s", format, lang)
		track, err := NewSubtitleTrack(name, format, lang)
		if err != nil {
			return fmt.Errorf("failed to create %s subtitle track for %s: %w",
				strings.ToUpper(string(format)), lang, err)
		}
		track.Body = body
		track.Cadence = cadence
		a.SubtitleTracks = append(a.SubtitleTracks, track)
	}
	return nil
}

// subtitleCadence returns the object cadence of the asset's first video track,
// or the zero cadence (one subtitle object per group) if there is no video.
func (a *Asset) subtitleCadence() SubtitleCadence {
	for _, ag := range a.AltGroups {
		for _, ct := range ag.Tracks {
			if ct.ContentType == "video" && ct.TimeScale > 0 && ct.SampleDur > 0 {
				return SubtitleCadence{
					TimeScale:   ct.TimeScale,
					SampleDur:   ct.SampleDur,
					SampleBatch: max(ct.SampleBatch, 1),
				}
			}
		}
	}
	return SubtitleCadence{}
}

// InitContentTrack initializes a ContentTrack from an io.Reader (expects a fragmented MP4).
// The name is stripped of any extension.
func InitContentTrack(r io.Reader, name string, audioSampleBatch, videoSampleBatch int) (*ContentTrack, error) {
	m, err := mp4.DecodeFile(r)
	if err != nil {
		return nil, fmt.Errorf("could not decode file: %w", err)
	}
	if !m.IsFragmented() {
		return nil, fmt.Errorf("file is not fragmented")
	}
	if len(m.Moov.Traks) != 1 {
		return nil, fmt.Errorf("file has not exactly one track")
	}
	init := m.Init
	trak := init.Moov.Trak
	mdia := trak.Mdia
	if ext := filepath.Ext(name); ext != "" {
		name = name[:len(name)-len(ext)]
	}
	ct := ContentTrack{
		TimeScale: mdia.Mdhd.Timescale,
		Language:  mdia.Mdhd.GetLanguage(),
		Name:      name,
	}
	sampleDesc, err := mdia.Minf.Stbl.Stsd.GetSampleDescription(0)
	if err != nil {
		return nil, fmt.Errorf("could not get sample description: %w", err)
	}
	switch sampleDesc.Type() {
	case "avc1", "avc3", "hvc1", "hev1", "av01":
		ct.ContentType = "video"
		ct.SampleBatch = videoSampleBatch
	case "mp4a", "Opus", "ac-3", "ec-3":
		ct.ContentType = "audio"
		ct.SampleBatch = audioSampleBatch
	default:
		return nil, fmt.Errorf("unsupported sample description type: %s", sampleDesc.Type())
	}
	trex := init.Moov.Mvex.Trex
	for _, seg := range m.Segments {
		for _, frag := range seg.Fragments {
			fs, err := frag.GetFullSamples(trex)
			if err != nil {
				return nil, fmt.Errorf("could not get full samples: %w", err)
			}
			ct.Samples = append(ct.Samples, fs...)
		}
	}
	for i, s := range ct.Samples {
		if ct.SampleDur == 0 {
			ct.SampleDur = s.Dur
		} else {
			// Last sample may have different duration, but all other should be same
			if s.Dur != ct.SampleDur && i != len(ct.Samples)-1 {
				return nil, fmt.Errorf("sample duration is not consistent")
			}
		}
	}
	timeOffset := uint64(0)
	if ct.ContentType == "audio" {
		// Check edit list and possibly shift away a sample for proper
		// alignment when looping witoout edit list
		if trak.Edts != nil {
			if len(trak.Edts.Elst) != 1 {
				return nil, fmt.Errorf("edit list has not exactly than one edit")
			}
			elst := trak.Edts.Elst[0]
			if len(elst.Entries) != 1 {
				return nil, fmt.Errorf("edts has not exactly than one elst")
			}
			timeOffset = uint64(elst.Entries[0].MediaTime)
		}
	}
	if timeOffset > 0 {
		// Shift all timestamps by timeOffset, and remove samples with too small time
		// This means we can loop without edit list, since that only applies to
		// first time the sample is played. The loop transition may not be perfect
		// from an audible perspective. but the timestamps will be correct.
		firsIdx := 0
		for _, s := range ct.Samples {
			if s.DecodeTime < timeOffset {
				firsIdx++
			} else {
				break
			}
		}
		ct.Samples = ct.Samples[firsIdx:]
		for i := range ct.Samples {
			ct.Samples[i].DecodeTime -= timeOffset
		}
	}

	if ct.Samples[0].IsSync() {
		lastSync := 0
		for i := 1; i < len(ct.Samples); i++ {
			if ct.Samples[i].IsSync() {
				gopLen := i - lastSync
				if ct.GopLength == 0 {
					ct.GopLength = uint32(gopLen)
				} else {
					if ct.GopLength != uint32(gopLen) {
						return nil, fmt.Errorf("gop length is not consistent")
					}
				}
				lastSync = i
			}
		}
	}

	switch sampleDesc.Type() {
	case "avc1", "avc3":
		ct.SpecData, err = initAVCData(init, ct.Samples)
		if err != nil {
			return nil, fmt.Errorf("could not initialize AVC data: %w", err)
		}
	case "hvc1", "hev1":
		ct.SpecData, err = initHEVCData(init, ct.Samples)
		if err != nil {
			return nil, fmt.Errorf("could not initialize HEVC data: %w", err)
		}
	case "av01":
		ct.SpecData, err = initAV1Data(init, ct.Samples)
		if err != nil {
			return nil, fmt.Errorf("could not initialize AV1 data: %w", err)
		}
	case "mp4a":
		ct.SpecData, err = initAACData(init)
		if err != nil {
			return nil, fmt.Errorf("could not initialize AAC data: %w", err)
		}
	case "Opus":
		ct.SpecData, err = initOpusData(init)
		if err != nil {
			return nil, fmt.Errorf("could not initialize Opus data: %w", err)
		}
	case "ac-3":
		ct.SpecData, err = initAC3Data(init)
		if err != nil {
			return nil, fmt.Errorf("could not initialize AC-3 data: %w", err)
		}
	case "ec-3":
		ct.SpecData, err = initEC3Data(init)
		if err != nil {
			return nil, fmt.Errorf("could not initialize EC-3 data: %w", err)
		}
	default:
		return nil, fmt.Errorf("unknown sample description type: %s", sampleDesc.Type())
	}
	ct.Duration = uint32(len(ct.Samples)) * ct.SampleDur
	ct.NrSamples = uint32(len(ct.Samples))
	// Calculate sampleBitrate (bits per second)
	totalBytes := 0
	for _, s := range ct.Samples {
		totalBytes += int(s.Size)
	}
	durationSeconds := float64(ct.Duration) / float64(ct.TimeScale)
	if durationSeconds > 0 {
		ct.SampleBitrate = uint32(float64(totalBytes*8) / durationSeconds)
	}

	return &ct, nil
}

// LoadAsset opens a directory, reads all *.mp4 files, creates ContentTrack from each,
// groups them by contentType, and returns a pointer to an Asset.
func LoadAsset(dirPath string, audioSampleBatch, videoSampleBatch int) (*Asset, error) {
	return LoadAssetWithProtection(dirPath, audioSampleBatch, videoSampleBatch, nil, nil)
}

// LoadAssetWithDRM creates an asset with a single DRM config (backward compatibility).
func LoadAssetWithDRM(dirPath string, audioSampleBatch, videoSampleBatch int, drm *DRMInfo) (*Asset, error) {
	return LoadAssetWithProtection(dirPath, audioSampleBatch, videoSampleBatch, drm, nil)
}

// LoadAssetWithProtection creates an asset from the *.mp4 files in the specified dirPath.
// If drm is not nil, protected tracks with "_drm" suffix are created (commercial DRM via CPIX).
// If eccp is not nil, protected tracks with "_eccp" suffix are created (ClearKey/ECCP).
// Both can be provided simultaneously to create two independent sets of encrypted tracks.
func LoadAssetWithProtection(dirPath string, audioSampleBatch, videoSampleBatch int,
	drm, eccp *DRMInfo) (*Asset, error) {
	tracksByType, err := parseTracks(dirPath, audioSampleBatch, videoSampleBatch)
	if err != nil {
		return nil, fmt.Errorf("failed to parse tracks: %w", err)
	}
	if drm != nil {
		err = createProtectedTracks(tracksByType, drm, "_drm", ProtectionDRM)
		if err != nil {
			return nil, fmt.Errorf("failed to create DRM protected tracks: %w", err)
		}
	}
	if eccp != nil {
		err = createProtectedTracks(tracksByType, eccp, "_eccp", ProtectionECCP)
		if err != nil {
			return nil, fmt.Errorf("failed to create ECCP protected tracks: %w", err)
		}
	}
	altGroups, err := generateAltGroups(tracksByType)
	if err != nil {
		return nil, fmt.Errorf("failed to generate altGroups: %w", err)
	}
	asset := &Asset{
		Name:      filepath.Base(dirPath),
		AltGroups: altGroups,
		Drm:       drm,
		Eccp:      eccp,
	}
	if err := asset.setLoopDuration(); err != nil {
		return nil, fmt.Errorf("could not set loop duration: %w", err)
	}
	return asset, nil
}

// parseTracks parses all *.mp4 files in the specified dirPath and groups them by contentType.
func parseTracks(dirPath string, audioSampleBatch, videoSampleBatch int) (map[string][]ContentTrack, error) {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, fmt.Errorf("could not read directory: %w", err)
	}
	tracksByType := make(map[string][]ContentTrack)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if filepath.Ext(entry.Name()) != ".mp4" {
			continue
		}
		filePath := filepath.Join(dirPath, entry.Name())
		fh, err := os.Open(filePath)
		if err != nil {
			return nil, fmt.Errorf("could not open file %s: %w", filePath, err)
		}
		ct, err := InitContentTrack(fh, entry.Name(), audioSampleBatch, videoSampleBatch)
		if err != nil {
			return nil, fmt.Errorf("could not create ContentTrack for %s: %w", filePath, err)
		}
		tracksByType[ct.ContentType] = append(tracksByType[ct.ContentType], *ct)
		fh.Close()
	}
	return tracksByType, nil
}

// createProtectedTracks creates duplicate protected versions of all existing clear tracks
// and adds them to the map. The suffix (e.g. "_drm", "_eccp") and protectionType distinguish
// different protection schemes.
func createProtectedTracks(tracksByType map[string][]ContentTrack, drm *DRMInfo, suffix string,
	prot ProtectionType) error {
	types := []string{"video", "audio"}
	for _, typ := range types {
		orig, ok := tracksByType[typ]
		if !ok || len(orig) == 0 {
			continue
		}
		var added []ContentTrack
		for _, ct := range orig {
			// Only create protected versions of clear tracks
			if ct.Protection != ProtectionNone {
				continue
			}
			protectedCt, err := addProtectionInfoToTrack(ct, drm, suffix, prot)
			if err != nil {
				return err
			}
			added = append(added, protectedCt)
		}
		tracksByType[typ] = append(tracksByType[typ], added...)
	}
	return nil
}

// addProtectionInfoToTrack adds protection information to a track with the given suffix and type.
func addProtectionInfoToTrack(ct ContentTrack, drm *DRMInfo, suffix string, prot ProtectionType) (ContentTrack, error) {
	protectedCt := ct
	protectedSpecData, err := cloneCodecSpecificData(ct.SpecData)
	if err != nil {
		return ContentTrack{}, err
	}
	protectedCt.Name = ct.Name + suffix
	protectedCt.Protection = prot
	protectedCt.cenc = drm.cenc
	// Each ContentTrack instance owns its IV state. Tracks copied from this one
	// (e.g., via Asset.GetTrackByName for a new subscription) share the initial
	// slice header until the first EncryptFragment call replaces it.
	protectedCt.currentIV = append([]byte(nil), drm.cenc.iv...)
	refIDs := make([]string, 0, len(drm.ContentProtections))
	for _, cp := range drm.ContentProtections {
		refIDs = append(refIDs, cp.RefID)
	}
	protectedCt.contentProtectionRefIDs = refIDs
	protectedCt.SpecData = protectedSpecData
	kid, err := mp4.NewUUIDFromString(drm.ContentProtections[0].DefaultKIDs[0])
	if err != nil {
		return ContentTrack{}, fmt.Errorf("unable to parse UUID from string: %w", err)
	}
	ipd, err := mp4.InitProtect(protectedCt.SpecData.GetInit(), []byte{},
		drm.cenc.iv, drm.ContentProtections[0].Scheme, kid, nil)
	if err != nil {
		return ContentTrack{}, fmt.Errorf("unable to add protection data to cloned init for track %s: %w", ct.Name, err)
	}
	protectedCt.ipd = ipd
	return protectedCt, nil
}

func cloneCodecSpecificData(specData CodecSpecificData) (CodecSpecificData, error) {
	if specData == nil {
		return nil, fmt.Errorf("codec specific data is nil")
	}
	cloned, err := specData.Clone()
	if err != nil {
		return nil, fmt.Errorf("failed to clone %s codec  %w", specData.Codec(), err)
	}
	return cloned, nil
}

// generateAltGroups sorts the tracks into MSF/CMSF altGroups of alternate
// renditions: one for video and one for audio, numbered from 1.
func generateAltGroups(tracksByType map[string][]ContentTrack) ([]AltGroup, error) {
	var altGroups []AltGroup
	altGroupID := uint32(1)
	// Add the video altGroup first
	// Sort by codec (AVC, then HEVC, then AV1), then by codec string, then by
	// bitrate ascending. AVC leads because HEVC with CENC is not fully
	// supported in Widevine/Chrome. AV1 is last because a player that takes
	// the first video track as its default should land on the codec with the
	// widest support and the fewest feature gaps: AV1 carries CTA-608 in a
	// metadata OBU rather than an SEI NAL unit, so receivers that read
	// captions from SEI - warp-player among them - can play an AV1 rendition
	// but never caption it, and defaulting to it makes a working build look
	// like a broken one. Sorting on the raw codec string put av01 first.
	if videoTracks, ok := tracksByType["video"]; ok {
		sort.Slice(videoTracks, func(i, j int) bool {
			ri, rj := videoCodecRank(videoTracks[i].SpecData.Codec()), videoCodecRank(videoTracks[j].SpecData.Codec())
			if ri != rj {
				return ri < rj
			}
			ci := videoTracks[i].SpecData.Codec()
			cj := videoTracks[j].SpecData.Codec()
			if ci != cj {
				return ci < cj
			}
			return videoTracks[i].SampleBitrate < videoTracks[j].SampleBitrate
		})
		for i := range videoTracks {
			if videoTracks[i].Duration != videoTracks[0].Duration {
				return nil, fmt.Errorf("video tracks have different durations")
			}
		}
		altGroups = append(altGroups, AltGroup{
			ID:     altGroupID,
			Tracks: videoTracks,
		})
		altGroupID++
	}

	// Then the audio altGroup
	// Sort by codec (AAC, then Opus, then AC-3), then by bitrate ascending.
	// Same reasoning as video: a player that defaults to the first audio track
	// should land on the most widely supported codec. AAC leads, and AC-3 is
	// last because it is the narrowest - Firefox does not decode it at all,
	// and the WebCodecs engine here supports only AAC and Opus, so an AC-3
	// default would silence that path entirely. Sorting on bitrate alone made
	// the winner an accident of the encoder ladder.
	if audioTracks, ok := tracksByType["audio"]; ok {
		sort.Slice(audioTracks, func(i, j int) bool {
			ri, rj := audioCodecRank(audioTracks[i].SpecData.Codec()), audioCodecRank(audioTracks[j].SpecData.Codec())
			if ri != rj {
				return ri < rj
			}
			return audioTracks[i].SampleBitrate < audioTracks[j].SampleBitrate
		})
		altGroups = append(altGroups, AltGroup{
			ID:     altGroupID,
			Tracks: audioTracks,
		})
	}
	return altGroups, nil
}

// setLoopDuration sets a loop duration for all tracks in the asset based on
// the first track of the first altGroup (the video altGroup when the asset has
// video, since generateAltGroups orders video first). "Group" here is the
// MSF/CMSF altGroup of alternate renditions, not a MoQ group of objects.
//
// Every track of the reference altGroup must have a duration equal to the loop
// duration in its own timescale. Audio in a later altGroup may be longer; it is
// then cut at the loop point, so it only has to cover the loop.
//
// The comparisons are made in uint64. Both Duration*1000 and
// loopDurMS*TimeScale pass the uint32 ceiling well before an asset gets long:
// a 90 kHz video track wraps at 47.7 s, which used to fail the load outright,
// and a 48 kHz audio track at 89.5 s, which used to pass the check and then
// loop on a small fraction of its true length (issue #143).
func (a *Asset) setLoopDuration() error {
	if len(a.AltGroups) == 0 {
		return fmt.Errorf("no tracks found")
	}
	ref := &a.AltGroups[0].Tracks[0]
	if ref.TimeScale == 0 {
		return fmt.Errorf("track %s has zero timescale", ref.Name)
	}
	loopDurMS := uint64(ref.Duration) * 1000 / uint64(ref.TimeScale)
	if loopDurMS > math.MaxUint32 {
		return fmt.Errorf("loop duration %dms from track %s is too long", loopDurMS, ref.Name)
	}
	for agNr, ag := range a.AltGroups {
		isRefAltGroup := agNr == 0
		for tNr, track := range ag.Tracks {
			if track.TimeScale == 0 {
				return fmt.Errorf("altGroup %d track %s has zero timescale", ag.ID, track.Name)
			}
			// Both sides are the duration in ticks*1000, so a loop point
			// that falls between two ticks still compares exactly.
			trackDur := uint64(track.Duration) * 1000
			loopDur := loopDurMS * uint64(track.TimeScale)
			if !isRefAltGroup && track.ContentType == "audio" {
				if trackDur < loopDur {
					return fmt.Errorf("altGroup %d audio track %s is shorter than the loop duration",
						ag.ID, track.Name)
				}
				ag.Tracks[tNr].LoopDur = uint32(loopDur / 1000)
				continue
			}
			if trackDur != loopDur {
				return fmt.Errorf("altGroup %d track %s not compatible with loop duration",
					ag.ID, track.Name)
			}
			ag.Tracks[tNr].LoopDur = track.Duration
		}
	}
	a.LoopDurMS = uint32(loopDurMS)
	return nil
}

// LocmafTrackSuffix is appended to a CMAF track name to form the name of its
// LOCMAF counterpart in a unified CMSF catalog. The publisher strips it
// to resolve the underlying content track.
const LocmafTrackSuffix = "_locmaf"

// LocmafPackagingMetadata is the packagingMetadata of every "locmaf" track
// in the catalog: the version key carries the LOCMAF packaging version that
// the locmaf module implements (draft-einarsson-moq-locmaf-02).
const LocmafPackagingMetadata = "version=" + locmaf.Version

// GenCMAFCatalogEntry generates a unified MSF/CMSF catalog entry for this asset,
// populating all available fields.
// Conforms to draft-ietf-moq-msf-02 and draft-ietf-moq-cmsf-00, except for the
// extra contentProtection field.
//
// Each media rendition is published in BOTH packagings: a CMAF track named
// <name> and a LOCMAF track named <name>_locmaf, as alternates in the
// same altGroup. Because LOCMAF init data is the raw CMAF init segment,
// both tracks reference a single shared entry in the catalog InitDataList via
// initRef (draft-ietf-moq-msf-02 Section 5.1.7 / 5.2.14). Subtitle tracks
// are published in both packagings too.
//
// The namespace parameter sets the Track.Namespace field in each catalog track entry.
// The prot parameter selects which tracks to include: ProtectionNone for clear tracks,
// ProtectionDRM for commercial DRM tracks, ProtectionECCP for ClearKey/ECCP tracks.
// Subtitle tracks are always included regardless of the filter.
// The generatedAtMS parameter is the wallclock time in milliseconds since the Unix epoch
// to be set as the catalog's generatedAt value.
func (a *Asset) GenCMAFCatalogEntry(namespace string, prot ProtectionType,
	generatedAtMS int64) (*Catalog, error) {

	var tracks []Track
	var initDataList []InitData
	renderGroup := 1
	for _, ag := range a.AltGroups {
		altGroup := int(ag.ID)
		for _, ct := range ag.Tracks {
			if ct.Protection != prot {
				continue
			}

			// Generate the (raw CMAF) init segment once and share it
			// between the CMAF and LOCMAF variants via initRef.
			initRef := ""
			if ct.SpecData != nil {
				data, err := ct.SpecData.GenCMAFInitData()
				if err != nil {
					return nil, fmt.Errorf("could not generate init data for track %s: %w", ct.Name, err)
				}
				initRef = "init-" + ct.Name
				initDataList = append(initDataList, InitData{
					ID:   initRef,
					Type: "inline",
					Data: base64.StdEncoding.EncodeToString(data),
				})
			}

			frameRate := float64(ct.TimeScale) / float64(ct.SampleDur)
			cmafBitrate, err := calcCmafBitrate(&ct)
			if err != nil {
				return nil, fmt.Errorf("could not calculate CMAF bitrate for track %s: %w", ct.Name, err)
			}
			locmafBitrate, err := calcLocmafBitrate(&ct)
			if err != nil {
				return nil, fmt.Errorf("could not calculate LOCMAF bitrate for track %s: %w", ct.Name, err)
			}

			// Build the descriptive fields shared by both variants.
			base := Track{
				Namespace:   namespace,
				IsLive:      true,
				RenderGroup: &renderGroup,
				AltGroup:    &altGroup,
				InitRef:     initRef,
				Codec:       ct.SpecData.Codec(),
				Timescale:   Ptr(int(ct.TimeScale)),
				Language:    ct.Language,
			}
			switch ct.ContentType {
			case "video":
				base.Role = "video"
				base.Framerate = Ptr(frameRate)
				// Advertise CTA-608 captions only when an enabled generator is
				// installed for this track (i.e. -cc608 was set) AND the codec
				// actually carries them (AVC/HEVC in an SEI NAL unit, AV1 in a
				// metadata OBU), so the catalog never claims captions that are
				// not in the elementary stream. This mirrors the injection gate
				// in newGroupCCSplice exactly, so the catalog advertises captions
				// iff they are really injected. The value is copied into both the
				// CMAF and LOCMAF variants below, which is correct: the captions
				// ride in the shared bitstream.
				if _, ok := cc608.CodecFor(ct.SpecData.Codec()); ok && ct.CC608Generator().Enabled() {
					base.Accessibility = cta608CC1Eng
				}
				switch sd := ct.SpecData.(type) {
				case *AVCData:
					if sd.width != 0 {
						base.Width = Ptr(int(sd.width))
					}
					if sd.height != 0 {
						base.Height = Ptr(int(sd.height))
					}
				case *HEVCData:
					if sd.width != 0 {
						base.Width = Ptr(int(sd.width))
					}
					if sd.height != 0 {
						base.Height = Ptr(int(sd.height))
					}
				case *AV1Data:
					if sd.width != 0 {
						base.Width = Ptr(int(sd.width))
					}
					if sd.height != 0 {
						base.Height = Ptr(int(sd.height))
					}
				}
			case "audio":
				base.Role = "audio"
				switch sd := ct.SpecData.(type) {
				case *AACData:
					if sd.sampleRate != 0 {
						base.SampleRate = Ptr(int(sd.sampleRate))
					}
					if sd.channelConfig != "" {
						base.ChannelConfig = sd.channelConfig
					}
				case *OpusData:
					if sd.sampleRate != 0 {
						base.SampleRate = Ptr(int(sd.sampleRate))
					}
					if sd.channelConfig != "" {
						base.ChannelConfig = sd.channelConfig
					}
				case *AC3Data:
					if sd.sampleRate != 0 {
						base.SampleRate = Ptr(int(sd.sampleRate))
					}
					if sd.channelConfig != "" {
						base.ChannelConfig = sd.channelConfig
					}
				}
			}
			if len(ct.contentProtectionRefIDs) > 0 {
				base.ContentProtectionRefIDs = ct.contentProtectionRefIDs
			}

			// CMAF variant.
			cmafTrack := base
			cmafTrack.Name = ct.Name
			cmafTrack.Packaging = "cmaf"
			cmafTrack.Bitrate = &cmafBitrate

			// LOCMAF variant (shares the same initRef).
			locmafTrack := base
			locmafTrack.Name = ct.Name + LocmafTrackSuffix
			locmafTrack.Packaging = "locmaf"
			locmafTrack.PackagingMetadata = LocmafPackagingMetadata
			locmafTrack.Bitrate = &locmafBitrate

			tracks = append(tracks, cmafTrack, locmafTrack)
		}
	}

	// Add subtitle tracks to catalog, each as a CMAF and a LOCMAF variant
	// sharing one initRef like the media tracks. Each format gets its own
	// altGroup, holding its languages and both packagings.
	subsAltGroups := map[SubtitleFormat]int{
		SubtitleFormatWVTT: len(a.AltGroups) + 1,
		SubtitleFormatSTPP: len(a.AltGroups) + 2,
		SubtitleFormatWVTC: len(a.AltGroups) + 3,
		SubtitleFormatSTPC: len(a.AltGroups) + 4,
	}

	for _, st := range a.SubtitleTracks {
		data, err := st.SpecData.GenCMAFInitData()
		if err != nil {
			return nil, fmt.Errorf("could not generate init data for subtitle track %s: %w", st.Name, err)
		}
		initRef := "init-" + st.Name
		initDataList = append(initDataList, InitData{
			ID:   initRef,
			Type: "inline",
			Data: base64.StdEncoding.EncodeToString(data),
		})
		cmafBitrate, err := calcSubtitleBitrate(st, "cmaf")
		if err != nil {
			return nil, err
		}
		locmafBitrate, err := calcSubtitleBitrate(st, "locmaf")
		if err != nil {
			return nil, err
		}

		altGroup := subsAltGroups[st.Format]
		base := Track{
			Namespace:   namespace,
			IsLive:      true,
			Role:        "subtitle",
			RenderGroup: &renderGroup,
			AltGroup:    &altGroup,
			InitRef:     initRef,
			Codec:       st.SpecData.Codec(),
			Timescale:   Ptr(int(st.TimeScale)),
			Language:    st.Language,
		}

		cmafTrack := base
		cmafTrack.Name = st.Name
		cmafTrack.Packaging = "cmaf"
		cmafTrack.Bitrate = &cmafBitrate

		locmafTrack := base
		locmafTrack.Name = st.Name + LocmafTrackSuffix
		locmafTrack.Packaging = "locmaf"
		locmafTrack.PackagingMetadata = LocmafPackagingMetadata
		locmafTrack.Bitrate = &locmafBitrate

		tracks = append(tracks, cmafTrack, locmafTrack)
	}

	cat := &Catalog{
		Version:      MSFVersion,
		GeneratedAt:  &generatedAtMS,
		Tracks:       tracks,
		InitDataList: initDataList,
	}
	switch prot {
	case ProtectionDRM:
		if a.Drm != nil {
			cat.ContentProtections = a.Drm.ContentProtections
		}
	case ProtectionECCP:
		if a.Eccp != nil {
			cat.ContentProtections = a.Eccp.ContentProtections
		}
	}
	return cat, nil
}

// GenLOCCatalogEntry generates an MSF catalog with LOC packaging for this asset.
// Conforms to draft-ietf-moq-msf-02 with packaging="loc" per draft-ietf-moq-loc-05.
//
// Only AVC/HEVC/AV1 video and AAC/Opus audio tracks with ProtectionNone are
// included. No initData is set (LOC sends video config in-band with keyframes).
// AVC tracks use "avc3" and HEVC tracks use "hev1" codec prefixes since
// parameter sets travel in the payload (draft-ietf-moq-loc-05 §2.1.1). AV1 keeps
// its "av01" codec string: it has no distinct in-band sample entry and the
// sequence header OBU rides in the keyframe temporal units.
func (a *Asset) GenLOCCatalogEntry(generatedAtMS int64) (*Catalog, error) {
	var tracks []Track
	renderGroup := 1
	for _, ag := range a.AltGroups {
		altGroup := int(ag.ID)
		for _, ct := range ag.Tracks {
			if ct.Protection != ProtectionNone {
				continue
			}
			// LOC supports AVC/HEVC/AV1 video and AAC/Opus audio
			switch ct.SpecData.(type) {
			case *AVCData:
				// OK - AVC video
			case *HEVCData:
				// OK - HEVC video
			case *AV1Data:
				// OK - AV1 video
			case *AACData:
				// OK - AAC audio
			case *OpusData:
				// OK - Opus audio
			default:
				continue // Skip AC-3, EC-3
			}

			frameRate := float64(ct.TimeScale) / float64(ct.SampleDur)

			// For LOC, use codec strings that signal in-payload parameter sets
			// (avc3 for AVC, hev1 for HEVC). AV1 keeps its av01 codec string:
			// there is no distinct in-band sample entry, and the sequence header
			// OBU travels in the keyframe temporal units themselves.
			codec := ct.SpecData.Codec()
			if _, ok := ct.SpecData.(*AVCData); ok {
				codec = "avc3" + codec[4:] // Replace "avc1" prefix with "avc3"
			}
			if _, ok := ct.SpecData.(*HEVCData); ok {
				codec = "hev1" + codec[4:] // Replace "hvc1" prefix with "hev1"
			}
			// MSF examples use lowercase "opus"
			if _, ok := ct.SpecData.(*OpusData); ok {
				codec = "opus"
			}

			track := Track{
				Name:        ct.Name,
				Packaging:   "loc",
				IsLive:      true,
				RenderGroup: &renderGroup,
				AltGroup:    &altGroup,
				Codec:       codec,
				Bitrate:     Ptr(calcLOCBitrate(&ct)),
				Language:    ct.Language,
			}

			switch ct.ContentType {
			case "video":
				track.Role = "video"
				track.Framerate = Ptr(frameRate)
				// Advertise CTA-608 captions only when an enabled generator is
				// installed for this track (i.e. -cc608 was set) AND the codec
				// actually carries them (AVC/HEVC SEI, AV1 metadata OBU), so the
				// catalog never claims captions that are not in the elementary
				// stream. Mirrors the injection gate in newGroupCCSplice.
				if _, ok := cc608.CodecFor(ct.SpecData.Codec()); ok && ct.CC608Generator().Enabled() {
					track.Accessibility = cta608CC1Eng
				}
				switch sd := ct.SpecData.(type) {
				case *AVCData:
					if sd.width != 0 {
						track.Width = Ptr(int(sd.width))
					}
					if sd.height != 0 {
						track.Height = Ptr(int(sd.height))
					}
				case *HEVCData:
					if sd.width != 0 {
						track.Width = Ptr(int(sd.width))
					}
					if sd.height != 0 {
						track.Height = Ptr(int(sd.height))
					}
				case *AV1Data:
					if sd.width != 0 {
						track.Width = Ptr(int(sd.width))
					}
					if sd.height != 0 {
						track.Height = Ptr(int(sd.height))
					}
				}
			case "audio":
				track.Role = "audio"
				switch sd := ct.SpecData.(type) {
				case *AACData:
					if sd.sampleRate != 0 {
						track.SampleRate = Ptr(int(sd.sampleRate))
					}
					if sd.channelConfig != "" {
						track.ChannelConfig = sd.channelConfig
					}
				case *OpusData:
					if sd.sampleRate != 0 {
						track.SampleRate = Ptr(int(sd.sampleRate))
					}
					if sd.channelConfig != "" {
						track.ChannelConfig = sd.channelConfig
					}
				}
			}
			tracks = append(tracks, track)
		}
	}

	cat := &Catalog{
		Version:     MSFVersion,
		GeneratedAt: &generatedAtMS,
		Tracks:      tracks,
	}
	return cat, nil
}

// calcCmafBitrate returns the wire bitrate of a CMAF-packaged track in bits
// per second, including container and (when applicable) encryption overhead.
// Rather than estimate, it generates one representative chunk via
// GenCMAFChunk for the track's actual configuration (sample batch, encryption
// scheme, subsample structure) and measures the byte-level delta from the raw
// sample data. This stays accurate under encryption-scheme changes, future
// mp4ff packaging tweaks, and varying per-sample subsample counts without
// hand-rolled per-scheme constants.
func calcCmafBitrate(ct *ContentTrack) (int, error) {
	batch := ct.SampleBatch
	if batch <= 0 {
		batch = 1
	}
	if uint64(batch) > uint64(len(ct.Samples)) {
		batch = len(ct.Samples)
	}
	if batch == 0 || ct.SampleDur == 0 || ct.TimeScale == 0 {
		return int(ct.SampleBitrate), nil
	}
	chunk, err := ct.GenCMAFChunk(0, 0, uint64(batch), nil, nil, nil)
	if err != nil {
		return 0, fmt.Errorf("measure CMAF chunk for %s: %w", ct.Name, err)
	}
	rawBytes := 0
	for i := range batch {
		rawBytes += len(ct.Samples[i].Data)
	}
	overheadBytes := len(chunk) - rawBytes + cmafObjectOverheadBytes
	objectRate := float64(ct.TimeScale) / float64(ct.SampleDur) / float64(batch)
	return int(float64(ct.SampleBitrate) + 8*float64(overheadBytes)*objectRate), nil
}

// calcLocmafBitrate returns the wire bitrate of a LOCMAF-packaged
// track in bits per second. It measures one full and one delta LOCMAF chunk
// (using adjacent samples from the start of the loop) and amortises the
// per-group full moof over a 1-second group of subsequent delta moofs. The
// full moof happens once per MoQ group; deltas happen every other object.
//
// Both chunks carry the same mfhd sequence number, as the chunks of a MoQ
// group do: mlmpub numbers each chunk with its group number, which only the
// full header carries.
func calcLocmafBitrate(ct *ContentTrack) (int, error) {
	// A group number of today's magnitude (wall-clock seconds since the
	// epoch), whose vi64 is 5 bytes long like that of a live group.
	const refGroupNr = 1 << 30
	batch := ct.SampleBatch
	if batch <= 0 {
		batch = 1
	}
	if uint64(batch) > uint64(len(ct.Samples)) {
		batch = len(ct.Samples)
	}
	if batch == 0 || ct.SampleDur == 0 || ct.TimeScale == 0 {
		return int(ct.SampleBitrate), nil
	}
	state := locmaf.NewState()
	fullChunk, err := ct.GenLocmafChunk(refGroupNr, 0, uint64(batch), state, nil, nil, nil)
	if err != nil {
		return 0, fmt.Errorf("measure LOCMAF full chunk for %s: %w", ct.Name, err)
	}
	deltaChunk, err := ct.GenLocmafChunk(refGroupNr, uint64(batch), 2*uint64(batch), state, nil, nil, nil)
	if err != nil {
		return 0, fmt.Errorf("measure LOCMAF delta chunk for %s: %w", ct.Name, err)
	}
	rawFull := 0
	for i := range batch {
		rawFull += len(ct.Samples[i].Data)
	}
	rawDelta := 0
	for i := range batch {
		rawDelta += len(ct.Samples[batch+i].Data)
	}
	fullOverhead := len(fullChunk) - rawFull + cmafObjectOverheadBytes
	deltaOverhead := len(deltaChunk) - rawDelta + cmafObjectOverheadBytes

	objectsPerSec := float64(ct.TimeScale) / float64(ct.SampleDur) / float64(batch)
	fullsPerSec := 1000.0 / float64(MoqGroupDurMS)
	deltasPerSec := objectsPerSec - fullsPerSec
	if deltasPerSec < 0 {
		fullsPerSec = objectsPerSec
		deltasPerSec = 0
	}
	extraBytesPerSec := float64(fullOverhead)*fullsPerSec + float64(deltaOverhead)*deltasPerSec
	return int(float64(ct.SampleBitrate) + 8*extraBytesPerSec), nil
}

// calcLOCBitrate returns the wire bitrate of a LOC-packaged track in bits per
// second. It includes the raw sample bitrate, per-object MoQ + LOC extension
// header overhead, and (for video) the VPS/SPS/PPS prepended to every IRAP
// frame at publish time (one per GOP).
func calcLOCBitrate(ct *ContentTrack) int {
	if ct.SampleDur == 0 || ct.TimeScale == 0 {
		return int(ct.SampleBitrate)
	}
	// Each LOC sample becomes one MoQ object.
	objectRate := float64(ct.TimeScale) / float64(ct.SampleDur)
	overhead := locObjectOverheadBytes
	if ct.ContentType == "video" {
		overhead += locVideoFrameMarkingBytes
	}
	extraBytesPerSec := float64(overhead) * objectRate
	// Video tracks prepend parameter sets to every IRAP frame.
	if ct.GopLength > 0 {
		var psBytes int
		switch sd := ct.SpecData.(type) {
		case *AVCData:
			psBytes = len(sd.GenLOCVideoConfig())
		case *HEVCData:
			psBytes = len(sd.GenLOCVideoConfig())
		case *AV1Data:
			// Zero when keyframes already embed the sequence header (the OBU is
			// then already counted in SampleBitrate); non-zero only when LOC has
			// to prepend the sequence header to each keyframe.
			psBytes = len(sd.GenLOCVideoConfig())
		}
		if psBytes > 0 {
			keyframeRate := objectRate / float64(ct.GopLength)
			extraBytesPerSec += float64(psBytes) * keyframeRate
		}
	}
	return int(float64(ct.SampleBitrate) + 8*extraBytesPerSec)
}

// Ptr returns a pointer to any value
func Ptr[T any](v T) *T {
	return &v
}

// ccSplice carries one MoQ group's CTA-608 caption schedule so createFragment
// can splice each frame's caption envelope into its sample. A nil *ccSplice (or
// one with a nil Schedule) disables splicing entirely, keeping caption
// injection a complete no-op. The schedule is computed once per group (in
// GenMoQGroup) and shared by every chunk of that group; GroupStartNr is the
// group's first sample number, so the envelope for the frame at sample sampleNr
// is Schedule[sampleNr-GroupStartNr].
type ccSplice struct {
	GroupStartNr uint64
	Schedule     [][]byte
	Codec        cc608.Codec
}

// GenCMAFChunk returns a raw CMAF chunk consisting of endNr-startNr samples.
// The number is 0-based relative to the UNIX epoch.
// Therefore nr is translated into data for the time interval
// [nr*d.sampleDur, (nr+1)*d.sampleDur].
// This is calculated based on wrap-around given the loopDuration
// of the asset. cc is the optional per-group caption schedule (nil = no captions).
// enc is the encryptor of the chunk's MoQ group for a protected track (nil =
// encrypt the chunk on its own, see encryptFragment).
// frag, when not nil, is reset and reused to build the chunk (see createFragment).
func (t *ContentTrack) GenCMAFChunk(chunkNr uint32, startNr, endNr uint64, cc *ccSplice,
	enc *mp4.FragmentEncryptor, frag *mp4.Fragment) ([]byte, error) {
	f, err := t.createFragment(frag, chunkNr, startNr, endNr, cc)
	if err != nil {
		return nil, fmt.Errorf("unable to create fragment: %w", err)
	}
	if err := t.encryptFragment(f, enc); err != nil {
		return nil, err
	}
	sw := bits.NewFixedSliceWriter(int(f.Size()))
	if err := f.EncodeSW(sw); err != nil {
		return nil, err
	}
	return sw.Bytes(), nil
}

// GenLocmafChunk creates one LOCMAF Object (a full or delta header
// followed by the raw mdat payload) for endNr-startNr samples, using
// `state` as the in-group reference: an empty state yields a full
// header, subsequent calls with the same state yield delta headers.
// cc, enc and frag are as for GenCMAFChunk.
func (t *ContentTrack) GenLocmafChunk(chunkNr uint32, startNr, endNr uint64,
	state *locmaf.State, cc *ccSplice, enc *mp4.FragmentEncryptor, frag *mp4.Fragment) ([]byte, error) {
	if state == nil {
		return nil, fmt.Errorf("locmaf state is nil")
	}

	f, err := t.createFragment(frag, chunkNr, startNr, endNr, cc)
	if err != nil {
		return nil, fmt.Errorf("unable to create fragment: %w", err)
	}
	if err := t.encryptFragment(f, enc); err != nil {
		return nil, err
	}

	obj, err := locmaf.EncodeCanonical(nil, f.Moof, f.Mdat.Payload(), state, t.SpecData.GetInit().Moov)
	if err != nil {
		return nil, fmt.Errorf("unable to encode LOCMAF object: %w", err)
	}
	return obj, nil
}

// createFragment creates a fragment from the track with sequence number chunkNr,
// and samples from startNr to endNr. When cc carries a per-group CTA-608 schedule
// the matching caption envelope is spliced into each frame's coded sample (an SEI
// NAL before the first VCL NALU for AVC/HEVC, a metadata OBU before the first
// frame OBU for AV1) before the sample is added — and thus before any encryption
// in the callers — so the captions ride inside the encrypted payload. A nil cc
// (or one whose schedule does not cover the frame) leaves the sample data
// untouched, i.e. a complete no-op.
//
// A nil f creates a new fragment. Otherwise f, made by mp4.CreateFragment for
// trackID, is reset and returned, reusing its boxes, its encryption boxes and
// the buffer a protected track's sample data are copied into, so making chunk
// after chunk in one fragment allocates it once. Nothing taken from f for the
// previous chunk may be in use: the callers encode each chunk into bytes of
// its own before making the next.
func (t *ContentTrack) createFragment(f *mp4.Fragment, chunkNr uint32, startNr, endNr uint64,
	cc *ccSplice) (*mp4.Fragment, error) {
	if f == nil {
		var err error
		if f, err = mp4.CreateFragment(chunkNr, trackID); err != nil {
			return nil, err
		}
	} else if err := f.Reset(chunkNr); err != nil {
		return nil, err
	}
	var buf [4]mp4.FullSample // room for the usual batch sizes without allocating
	samples := buf[:0]
	for sampleNr := startNr; sampleNr < endNr; sampleNr++ {
		startTime, origNr := t.CalcSample(uint64(sampleNr))
		orig := t.Samples[origNr]
		// Splice the frame's CTA-608 envelope in when captions are enabled. The
		// splice allocates a fresh slice, so t.Samples is never mutated.
		data := orig.Data
		if cc != nil && cc.Schedule != nil {
			if idx := int(sampleNr - cc.GroupStartNr); idx >= 0 && idx < len(cc.Schedule) && len(cc.Schedule[idx]) > 0 {
				spliced, err := cc608.Splice(orig.Data, cc.Schedule[idx], cc.Codec)
				if err != nil {
					return nil, fmt.Errorf("cc608: splice captions for sample %d: %w", sampleNr, err)
				}
				data = spliced
			}
		}
		// Use the source sample's actual duration. For uniform-duration
		// sources this equals t.SampleDur; for a source with a short
		// trailing sample (which we no longer ship, but defensively support)
		// it preserves the correct per-sample dur on the wire — using
		// t.SampleDur would over-claim the duration of the short sample and
		// confuse strict audio renderers (Safari).
		samples = append(samples, mp4.FullSample{
			Sample: mp4.Sample{
				Flags: orig.Flags,
				Dur:   orig.Dur,
				Size:  uint32(len(data)),
			},
			DecodeTime: startTime,
			Data:       data,
		})
	}
	if t.isProtected() {
		// Encryption works in place, so a protected track copies the sample
		// data into the fragment. t.Samples is shared by every track and
		// subscription made from the same file, and must stay in the clear.
		// The mdat allocates the copy itself, rather than being given a
		// buffer, so that Reset keeps it for the next chunk.
		for i := range samples {
			f.AddFullSample(samples[i])
		}
	} else {
		// The fragment references the sample data, which are copied only
		// when the chunk is encoded.
		f.AddFullSamples(samples)
	}
	// OptimizeTfhdTrun promotes constant per-sample fields (duration, flags)
	// into tfhd defaults so the trun only carries what actually varies. For
	// audio (constant duration, all sync) this drops per-sample overhead from
	// 16 B to 4 B; for video (1 sample per chunk in the default config) the
	// saving is on the trun box header. It must run before encryption, which
	// sets the saio offset from the sizes of the boxes before senc.
	if err := f.Moof.Traf.OptimizeTfhdTrun(); err != nil {
		return nil, err
	}
	f.SetTrunDataOffsets()
	return f, nil
}

// isProtected reports whether the track is encrypted.
func (t *ContentTrack) isProtected() bool {
	return len(t.contentProtectionRefIDs) > 0
}

// CalcSample calculates the start time and original sample number for a given output sample number.
func (t *ContentTrack) CalcSample(nr uint64) (startTime, origNr uint64) {
	sampleDur := uint64(t.SampleDur)
	startTime = nr * uint64(t.SampleDur)
	nrWraps := startTime / uint64(t.LoopDur)
	wrapTime := nrWraps * uint64(t.LoopDur)
	if lacking := wrapTime % sampleDur; lacking > 0 {
		offset := sampleDur - lacking
		wrapTime += offset
	}
	deltaTime := startTime - wrapTime

	origNr = deltaTime / sampleDur
	return startTime, origNr
}

// newEncryptor returns the encryptor of one decode sequence of a protected
// track, such as a MoQ group, which starts at a random-access point. It
// continues the IV chain of the track, and returns nil for a clear track. The
// fragments of the sequence must be encrypted with it in decode order, and
// endEncryption called after the last one.
func (t *ContentTrack) newEncryptor() (*mp4.FragmentEncryptor, error) {
	if !t.isProtected() {
		return nil, nil
	}
	if t.currentIV == nil {
		t.currentIV = append([]byte(nil), t.cenc.iv...)
	}
	enc, err := t.ipd.NewFragmentEncryptor(t.cenc.key, t.currentIV)
	if err != nil {
		return nil, fmt.Errorf("unable to create encryptor: %w", err)
	}
	return enc, nil
}

// endEncryption stores the next IV of enc on the track, so that the next
// sequence chains without IV reuse (cenc) or carries the constant IV forward
// (cbcs).
func (t *ContentTrack) endEncryption(enc *mp4.FragmentEncryptor) {
	if enc != nil {
		t.currentIV = enc.IV()
	}
}

// encryptFragment encrypts a fragment from createFragment in place with enc,
// if the track is protected. A nil enc encrypts the fragment as a sequence of
// its own, as for a chunk made outside a MoQ group.
func (t *ContentTrack) encryptFragment(f *mp4.Fragment, enc *mp4.FragmentEncryptor) error {
	if !t.isProtected() {
		return nil
	}
	own := enc == nil
	if own {
		var err error
		if enc, err = t.newEncryptor(); err != nil {
			return err
		}
	}
	if err := enc.EncryptFragment(f); err != nil {
		return fmt.Errorf("unable to encrypt fragment: %w", err)
	}
	if own {
		t.endEncryption(enc)
	}
	return nil
}

// DecryptInit decrypts an encoded init segment
// and returns the decrypted encoding, the KID and decryption decryption information..
func DecryptInit(initData []byte) ([]byte, mp4.UUID, mp4.DecryptInfo, error) {
	sr := bits.NewFixedSliceReader(initData)
	f, err := mp4.DecodeFileSR(sr)
	if err != nil {
		return nil, nil, mp4.DecryptInfo{}, err
	}
	if f.Init == nil {
		return nil, nil, mp4.DecryptInfo{}, fmt.Errorf("no init segment in initData")
	}
	decryptInfo, err := mp4.DecryptInit(f.Init)
	if err != nil {
		return nil, nil, mp4.DecryptInfo{}, fmt.Errorf("unable to decrypt init")
	}

	kid := decryptInfo.TrackInfos[0].Sinf.Schi.Tenc.DefaultKID
	sw := bits.NewFixedSliceWriter(int(f.Init.Size()))
	err = f.Init.EncodeSW(sw)
	if err != nil {
		return nil, nil, mp4.DecryptInfo{}, err
	}
	return sw.Bytes(), kid, decryptInfo, nil
}

// DecryptFragment decrypts an enocoded fragment (moof+mdat) and returns the unencrypted encoding.
func DecryptFragment(payload []byte, decryptInfo mp4.DecryptInfo, key mp4.UUID) ([]byte, error) {
	bytesReader := bytes.NewReader(payload)
	var pos uint64 = 0
	moofBox, err := mp4.DecodeBox(pos, bytesReader)
	if err != nil {
		return nil, fmt.Errorf("unable to decode moof: %w", err)
	}
	moof, ok := moofBox.(*mp4.MoofBox)
	if !ok {
		return nil, fmt.Errorf("expected moof box, got %T", moofBox)
	}
	pos += moof.Size()
	mdatBox, err := mp4.DecodeBox(pos, bytesReader)
	if err != nil {
		return nil, fmt.Errorf("unable to decode mdat: %w", err)
	}
	mdat, ok := mdatBox.(*mp4.MdatBox)
	if !ok {
		return nil, fmt.Errorf("expected mdat box, got %T", mdatBox)
	}

	decodedFrag := mp4.NewFragment()
	decodedFrag.AddChild(moof)
	decodedFrag.AddChild(mdat)

	err = mp4.DecryptFragment(decodedFrag, decryptInfo, key)
	if err != nil {
		return nil, fmt.Errorf("unable to decrypt fragment: %w", err)
	}
	encSize := decodedFrag.Size()
	encSw := bits.NewFixedSliceWriter(int(encSize))
	err = decodedFrag.EncodeSW(encSw)
	if err != nil {
		return nil, fmt.Errorf("unable to encode decrypted fragment: %w", err)
	}
	return encSw.Bytes(), nil
}

// videoCodecRank orders video codecs for the catalog: AVC, then HEVC, then
// AV1. Ranking on a prefix rather than the raw codec string keeps the order
// independent of the profile/level suffix each codec appends. An unknown
// codec sorts after the known ones rather than displacing them.
func videoCodecRank(codec string) int {
	switch {
	case strings.HasPrefix(codec, "avc1"), strings.HasPrefix(codec, "avc3"):
		return 0
	case strings.HasPrefix(codec, "hvc1"), strings.HasPrefix(codec, "hev1"):
		return 1
	case strings.HasPrefix(codec, "av01"):
		return 2
	default:
		return 3
	}
}

// audioCodecRank orders audio codecs for the catalog: AAC, then Opus, then
// AC-3 / Enhanced AC-3. Matched on a prefix so the AAC object-type suffix and
// the two AC-3 flavours need no special cases. An unknown codec sorts after
// the known ones.
func audioCodecRank(codec string) int {
	switch {
	case strings.HasPrefix(codec, "mp4a"):
		return 0
	case strings.HasPrefix(codec, "Opus"), strings.HasPrefix(codec, "opus"):
		return 1
	case strings.HasPrefix(codec, "ac-3"), strings.HasPrefix(codec, "ec-3"):
		return 2
	default:
		return 3
	}
}
