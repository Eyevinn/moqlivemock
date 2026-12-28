package sub

import (
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
)

var trackIDs = map[string]uint32{
	"video": 1,
	"audio": 2,
}

// CmafMux multiplexes video and audio CMAF tracks into a single output.
type CmafMux struct {
	mu         sync.Mutex
	init       *mp4.InitSegment
	inits      map[string]*mp4.InitSegment
	timeScales map[string]int64
	w          io.Writer
}

// NewCmafMux creates a new CMAF multiplexer writing to w.
func NewCmafMux(w io.Writer) *CmafMux {
	return &CmafMux{
		w:          w,
		inits:      map[string]*mp4.InitSegment{},
		timeScales: map[string]int64{},
	}
}

// AddInit adds an init segment for the given content type (video or audio).
func (m *CmafMux) AddInit(initData string, contentType string) error {
	if m.inits[contentType] != nil {
		return fmt.Errorf("init already added for %s", contentType)
	}
	initDataBytes, err := base64.StdEncoding.DecodeString(initData)
	if err != nil {
		return err
	}
	sr := bits.NewFixedSliceReader(initDataBytes)
	f, err := mp4.DecodeFileSR(sr)
	if err != nil {
		return err
	}
	if f.Init == nil {
		return fmt.Errorf("no init segment in initData")
	}
	m.inits[contentType] = f.Init
	m.inits[contentType].Moov.Trak.Tkhd.TrackID = trackIDs[contentType]
	m.inits[contentType].Moov.Mvex.Trex.TrackID = trackIDs[contentType]
	m.timeScales[contentType] = int64(f.Init.Moov.Trak.Mdia.Mdhd.Timescale)
	return m.muxInit()
}

func (m *CmafMux) muxInit() error {
	if m.inits["video"] == nil || m.inits["audio"] == nil {
		return nil
	}
	if m.init != nil {
		return fmt.Errorf("init already muxed")
	}
	m.init = mp4.CreateEmptyInit()
	m.init.Moov.AddChild(m.inits["video"].Moov.Trak)
	m.init.Moov.AddChild(m.inits["audio"].Moov.Trak)
	m.init.Moov.Mvex.AddChild(m.inits["video"].Moov.Mvex.Trex)
	m.init.Moov.Mvex.AddChild(m.inits["audio"].Moov.Mvex.Trex)
	return m.init.Encode(m.w)
}

// MuxSample muxes a CMAF media segment into the output. The output has only a
// video and an audio track, so samples of other media types are left out.
func (m *CmafMux) MuxSample(sample []byte, mediaType string) error {
	trackID, ok := trackIDs[mediaType]
	if !ok {
		return nil
	}
	m.mu.Lock()
	if m.init == nil {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	sr := bits.NewFixedSliceReader(sample)
	f, err := mp4.DecodeFileSR(sr)
	if err != nil {
		return err
	}
	if len(f.Segments) != 1 {
		return fmt.Errorf("expected 1 segment, got %d", len(f.Segments))
	}
	if len(f.Segments[0].Fragments) != 1 {
		return fmt.Errorf("expected 1 fragment, got %d", len(f.Segments[0].Fragments))
	}
	frag := f.Segments[0].Fragments[0]
	frag.Moof.Traf.Tfhd.TrackID = trackID
	nowMS := time.Now().UnixMilli()
	mediaMS := 1000 * int64(frag.Moof.Traf.Tfdt.BaseMediaDecodeTime()) / m.timeScales[mediaType]
	slog.Debug("timestamps", "mediaType", mediaType, "mediaMS", mediaMS, "latencyMS", nowMS-mediaMS)
	m.mu.Lock()
	err = frag.Encode(m.w)
	m.mu.Unlock()
	return err
}
