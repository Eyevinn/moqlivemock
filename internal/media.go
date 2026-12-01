package internal

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"github.com/Eyevinn/mp4ff/aac"
	"github.com/Eyevinn/mp4ff/av1"
	"github.com/Eyevinn/mp4ff/avc"
	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/hevc"
	"github.com/Eyevinn/mp4ff/mp4"
)

func cloneInitSegment(initSeg *mp4.InitSegment) (*mp4.InitSegment, error) {
	if initSeg == nil {
		return nil, fmt.Errorf("init segment is nil")
	}
	buf := bytes.Buffer{}
	err := initSeg.Encode(&buf)
	if err != nil {
		return nil, fmt.Errorf("failed to encode init segment: %w", err)
	}
	decoded, err := mp4.DecodeFile(bytes.NewReader(buf.Bytes()))
	if err != nil {
		return nil, fmt.Errorf("failed to decode cloned init segment: %w", err)
	}
	if decoded.Init == nil {
		return nil, fmt.Errorf("decoded file missing init segment")
	}
	return decoded.Init, nil
}

//
// =======================
// AVC
// =======================

type AVCData struct {
	inInit  *mp4.InitSegment
	outInit *mp4.InitSegment
	Spss    [][]byte
	Ppss    [][]byte
	codec   string
	width   uint32
	height  uint32
}

// initAVCData initializes AVCData from an init segment and samples.
// It first checks the sample entry in the init segment for SPS and PPS nalus.
// Then it processes each sample to extract SPS and PPS nalus.
func initAVCData(init *mp4.InitSegment, samples []mp4.FullSample) (*AVCData, error) {
	ad := &AVCData{
		inInit: init,
	}
	trak := init.Moov.Trak
	avcX := trak.Mdia.Minf.Stbl.Stsd.AvcX
	sampleEntry := avcX.Type()
	if sampleEntry == "avc1" {
		ad.Spss = avcX.AvcC.SPSnalus
		ad.Ppss = avcX.AvcC.PPSnalus
	}
	work := make([]byte, 4)
	for i := range samples {
		rawData := samples[i].Data
		nalus, err := avc.GetNalusFromSample(rawData)
		if err != nil {
			return nil, fmt.Errorf("could not get nalus from sample: %w", err)
		}
		samples[i].Data = samples[i].Data[:0]
		for _, nalu := range nalus {
			switch avc.GetNaluType(nalu[0]) {
			case avc.NALU_SPS:
				ad.Spss = appendNewNALU(ad.Spss, nalu)
			case avc.NALU_PPS:
				ad.Ppss = appendNewNALU(ad.Ppss, nalu)
			case avc.NALU_IDR, avc.NALU_NON_IDR, avc.NALU_SEI:
				binary.BigEndian.PutUint32(work, uint32(len(nalu)))
				samples[i].Data = append(samples[i].Data, work...)
				samples[i].Data = append(samples[i].Data, nalu...)
			default:
				// silently drop other NALU types to make the samples smaller
			}
		}
	}
	if len(ad.Spss) != 1 || len(ad.Ppss) != 1 {
		return nil, fmt.Errorf("not exactly one SPS and PPS nalus found")
	}
	// Generate an output init segment with avc1 sample descriptor
	// With avc1, SPS/PPS are in the init segment, not in samples
	ad.outInit = mp4.CreateEmptyInit()
	timeScale := trak.Mdia.Mdhd.Timescale
	ad.outInit.AddEmptyTrack(timeScale, "video", "und")
	err := ad.outInit.Moov.Trak.SetAVCDescriptor("avc1", ad.Spss, ad.Ppss, true)
	if err != nil {
		return nil, fmt.Errorf("could not set AVC descriptor: %w", err)
	}
	sps, err := avc.ParseSPSNALUnit(ad.Spss[0], false)
	if err != nil {
		return nil, fmt.Errorf("could not decode SPS: %w", err)
	}
	ad.codec = avc.CodecString("avc1", sps)
	ad.width = uint32(sps.Width)
	ad.height = uint32(sps.Height)
	return ad, nil
}

// appendNewNALU appends a NALU to the list if it is not already present.
func appendNewNALU(nalus [][]byte, nalu []byte) [][]byte {
	for _, v := range nalus {
		if bytes.Equal(v, nalu) {
			return nalus
		}
	}
	return append(nalus, nalu)
}

// GenCMAFInitData returns a base64 encoded CMAF initialization segment.
func (d *AVCData) GenCMAFInitData() ([]byte, error) {
	sw := bits.NewFixedSliceWriter(int(d.outInit.Size()))
	err := d.outInit.EncodeSW(sw)
	if err != nil {
		return nil, err
	}
	return sw.Bytes(), nil
}

func (d *AVCData) Codec() string {
	return d.codec
}

// GetInit returns the output init segment.
func (d *AVCData) GetInit() *mp4.InitSegment {
	return d.outInit
}

// GenLOCVideoConfig returns SPS and PPS NALUs as length-prefixed data
// suitable for prepending to IDR frames in LOC payloads.
// Format: [4-byte-len][SPS] [4-byte-len][PPS]
func (d *AVCData) GenLOCVideoConfig() []byte {
	var buf []byte
	work := make([]byte, 4)
	for _, sps := range d.Spss {
		binary.BigEndian.PutUint32(work, uint32(len(sps)))
		buf = append(buf, work...)
		buf = append(buf, sps...)
	}
	for _, pps := range d.Ppss {
		binary.BigEndian.PutUint32(work, uint32(len(pps)))
		buf = append(buf, work...)
		buf = append(buf, pps...)
	}
	return buf
}

// GenAVCDecoderConfigurationRecord returns the encoded AVCDecoderConfigurationRecord
// (ISO/IEC 14496-15 §5.3.3.1) for this track's SPS/PPS. This is the payload for
// the moqmi Video H264 AVCC Extradata extension header (0x0D).
func (d *AVCData) GenAVCDecoderConfigurationRecord() ([]byte, error) {
	dcr, err := avc.CreateAVCDecConfRec(d.Spss, d.Ppss, true)
	if err != nil {
		return nil, fmt.Errorf("create AVCDecoderConfigurationRecord: %w", err)
	}
	var buf bytes.Buffer
	if err := dcr.Encode(&buf); err != nil {
		return nil, fmt.Errorf("encode AVCDecoderConfigurationRecord: %w", err)
	}
	return buf.Bytes(), nil
}

func (d *AVCData) Clone() (CodecSpecificData, error) {
	clonedInit, err := cloneInitSegment(d.outInit)
	if err != nil {
		return nil, err
	}
	clone := *d
	clone.outInit = clonedInit
	return &clone, nil
}

//
// =======================
// HEVC
// =======================

type HEVCData struct {
	inInit  *mp4.InitSegment
	outInit *mp4.InitSegment
	Vpss    [][]byte
	Spss    [][]byte
	Ppss    [][]byte
	codec   string
	width   uint32
	height  uint32
}

// initHEVCData initializes HEVCData from an init segment and samples.
func initHEVCData(init *mp4.InitSegment, samples []mp4.FullSample) (*HEVCData, error) {
	hd := &HEVCData{inInit: init}

	trak := init.Moov.Trak
	hvcX := trak.Mdia.Minf.Stbl.Stsd.HvcX
	if hvcX == nil || hvcX.HvcC == nil {
		return nil, fmt.Errorf("no hvcC box found")
	}

	// Extract VPS / SPS / PPS from hvcC NaluArrays
	for _, arr := range hvcX.HvcC.NaluArrays {
		switch arr.NaluType() {
		case hevc.NALU_VPS:
			hd.Vpss = append(hd.Vpss, arr.Nalus...)
		case hevc.NALU_SPS:
			hd.Spss = append(hd.Spss, arr.Nalus...)
		case hevc.NALU_PPS:
			hd.Ppss = append(hd.Ppss, arr.Nalus...)
		}
	}

	if len(hd.Spss) == 0 || len(hd.Ppss) == 0 {
		return nil, fmt.Errorf("missing SPS or PPS in hvcC")
	}

	work := make([]byte, 4)

	// Rewrite samples: parse length-prefixed NALUs
	for i := range samples {
		data := samples[i].Data
		samples[i].Data = samples[i].Data[:0]

		for len(data) >= 4 {
			naluLen := binary.BigEndian.Uint32(data[:4])
			data = data[4:]

			if int(naluLen) > len(data) {
				return nil, fmt.Errorf("invalid HEVC NALU length")
			}

			nalu := data[:naluLen]
			data = data[naluLen:]

			naluType := hevc.GetNaluType(nalu[0])

			switch naluType {
			case hevc.NALU_VPS:
				hd.Vpss = appendNewNALU(hd.Vpss, nalu)
			case hevc.NALU_SPS:
				hd.Spss = appendNewNALU(hd.Spss, nalu)
			case hevc.NALU_PPS:
				hd.Ppss = appendNewNALU(hd.Ppss, nalu)
			default:
				binary.BigEndian.PutUint32(work, uint32(len(nalu)))
				samples[i].Data = append(samples[i].Data, work...)
				samples[i].Data = append(samples[i].Data, nalu...)
			}
		}
	}

	// Create CMAF-compliant init segment (hvc1)
	// With hvc1, VPS/SPS/PPS are in the init segment, not in samples
	hd.outInit = mp4.CreateEmptyInit()
	timeScale := trak.Mdia.Mdhd.Timescale
	hd.outInit.AddEmptyTrack(timeScale, "video", "und")

	err := hd.outInit.Moov.Trak.SetHEVCDescriptor(
		"hvc1",
		hd.Vpss,
		hd.Spss,
		hd.Ppss,
		nil,  // DCI
		true, // includePS
	)
	if err != nil {
		return nil, fmt.Errorf("could not set HEVC descriptor: %w", err)
	}

	// Parse SPS for codec string and resolution
	sps, err := hevc.ParseSPSNALUnit(hd.Spss[0])
	if err != nil {
		return nil, fmt.Errorf("could not parse HEVC SPS: %w", err)
	}

	hd.codec = hevc.CodecString("hvc1", sps)
	hd.width = uint32(sps.PicWidthInLumaSamples)
	hd.height = uint32(sps.PicHeightInLumaSamples)

	return hd, nil
}

// GenCMAFInitData returns the CMAF init segment.
func (d *HEVCData) GenCMAFInitData() ([]byte, error) {
	sw := bits.NewFixedSliceWriter(int(d.outInit.Size()))
	if err := d.outInit.EncodeSW(sw); err != nil {
		return nil, err
	}
	return sw.Bytes(), nil
}

// Codec returns the CMAF codec string.
func (d *HEVCData) Codec() string {
	return d.codec
}

// GetInit returns the output init segment.
func (d *HEVCData) GetInit() *mp4.InitSegment {
	return d.outInit
}

// GenLOCVideoConfig returns VPS, SPS, and PPS NALUs as length-prefixed data
// suitable for prepending to IRAP frames in LOC payloads.
// Format: [4-byte-len][VPS] [4-byte-len][SPS] [4-byte-len][PPS]
func (d *HEVCData) GenLOCVideoConfig() []byte {
	var buf []byte
	work := make([]byte, 4)
	for _, vps := range d.Vpss {
		binary.BigEndian.PutUint32(work, uint32(len(vps)))
		buf = append(buf, work...)
		buf = append(buf, vps...)
	}
	for _, sps := range d.Spss {
		binary.BigEndian.PutUint32(work, uint32(len(sps)))
		buf = append(buf, work...)
		buf = append(buf, sps...)
	}
	for _, pps := range d.Ppss {
		binary.BigEndian.PutUint32(work, uint32(len(pps)))
		buf = append(buf, work...)
		buf = append(buf, pps...)
	}
	return buf
}

func (d *HEVCData) Clone() (CodecSpecificData, error) {
	clonedInit, err := cloneInitSegment(d.outInit)
	if err != nil {
		return nil, err
	}
	clone := *d
	clone.outInit = clonedInit
	return &clone, nil
}

//
// =======================
// AV1
// =======================

type AV1Data struct {
	inInit         *mp4.InitSegment
	outInit        *mp4.InitSegment
	codec          string
	width          uint32
	height         uint32
	configOBUs     []byte
	locNeedsConfig bool
}

// initAV1Data initializes AV1Data from an init segment and samples.
// Unlike AVC/HEVC there are no out-of-band parameter-set NALUs to strip from
// the samples: AV1 access units are OBU temporal units that are passed through
// unchanged, and the decoder configuration (the sequence header OBU) lives in
// the av1C box. The coded picture size is read from the sequence header since
// it is not derivable from the av1C fixed fields alone.
func initAV1Data(init *mp4.InitSegment, samples []mp4.FullSample) (*AV1Data, error) {
	ad := &AV1Data{inInit: init}

	trak := init.Moov.Trak
	av01 := trak.Mdia.Minf.Stbl.Stsd.Av01
	if av01 == nil || av01.Av1C == nil {
		return nil, fmt.Errorf("no av1C box found")
	}
	av1C := av01.Av1C

	// SVT-AV1/ffmpeg repeat the sequence header OBU in each key frame's
	// temporal unit. When they do, it is the one that applies to the samples,
	// so av1C is built from it: an mp4 from ffmpeg and libsvtav1 has an av1C
	// sequence header with tools turned off that the frames use, and parsing
	// frame headers with it, as encryption does, misreads them.
	seqOBU, inBand := keyframeAV1SeqHeader(samples)
	if inBand {
		var err error
		if av1C, err = av1CWithSequenceHeader(av1C, seqOBU); err != nil {
			return nil, err
		}
	}

	sh, err := av1C.SequenceHeader()
	if err != nil {
		return nil, fmt.Errorf("could not parse AV1 sequence header: %w", err)
	}
	ad.width = sh.Width()
	ad.height = sh.Height()
	ad.codec = sh.CodecString("av01")
	ad.configOBUs = append([]byte(nil), av1C.ConfigOBUs...)

	// Decide whether LOC needs the sequence header prepended in-band. LOC has
	// no init segment, so every keyframe must be self-contained, which it is
	// when it carries its own sequence header; muxers that keep it only in
	// av1C need one.
	ad.locNeedsConfig = !inBand

	// Create a CMAF-compliant init segment (av01) from the av1C config box.
	ad.outInit = mp4.CreateEmptyInit()
	timeScale := trak.Mdia.Mdhd.Timescale
	ad.outInit.AddEmptyTrack(timeScale, "video", "und")
	if err := ad.outInit.Moov.Trak.SetAV1Descriptor("av01", av1C,
		uint16(ad.width), uint16(ad.height)); err != nil {
		return nil, fmt.Errorf("could not set AV1 descriptor: %w", err)
	}

	return ad, nil
}

// keyframeAV1SeqHeader returns the sequence header OBU of the first sync
// sample, which comes before its first frame header, possibly after metadata
// OBUs. ok is false if there is no sync sample, it cannot be parsed, or it has
// no sequence header, so that the caller conservatively uses av1C and
// prepends the config for LOC.
func keyframeAV1SeqHeader(samples []mp4.FullSample) (seqOBU av1.OBU, ok bool) {
	for i := range samples {
		if !samples[i].IsSync() {
			continue
		}
		obus, err := av1.SplitOBUs(samples[i].Data)
		if err != nil {
			return av1.OBU{}, false
		}
		for _, o := range obus {
			switch o.Header.Type {
			case av1.OBUSequenceHeader:
				return o, true
			case av1.OBUFrame, av1.OBUFrameHeader:
				return av1.OBU{}, false
			}
		}
		return av1.OBU{}, false
	}
	return av1.OBU{}, false
}

// av1CWithSequenceHeader returns av1C with seqOBU as its sequence header, and
// the fields that must match it (profile, level, tier, bit depth and chroma
// format) taken from it. Other config OBUs, such as metadata, are kept. av1C
// is returned unchanged if it already has this sequence header.
func av1CWithSequenceHeader(av1C *mp4.Av1CBox, seqOBU av1.OBU) (*mp4.Av1CBox, error) {
	obus, err := av1.SplitOBUs(av1C.ConfigOBUs)
	if err != nil {
		return nil, fmt.Errorf("could not split av1C config OBUs: %w", err)
	}
	configOBUs := seqOBU.Encode()
	for _, o := range obus {
		if o.Header.Type == av1.OBUSequenceHeader {
			if bytes.Equal(o.Payload, seqOBU.Payload) {
				return av1C, nil
			}
			continue
		}
		configOBUs = append(configOBUs, o.Encode()...)
	}
	sh, err := av1.ParseSequenceHeader(seqOBU.Payload)
	if err != nil {
		return nil, fmt.Errorf("could not parse keyframe AV1 sequence header: %w", err)
	}
	rec := av1.CodecConfRecFromSequenceHeader(sh, configOBUs)
	rec.InitialPresentationDelayPresent = av1C.InitialPresentationDelayPresent
	rec.InitialPresentationDelayMinusOne = av1C.InitialPresentationDelayMinusOne
	return &mp4.Av1CBox{CodecConfRec: rec}, nil
}

// GenCMAFInitData returns the CMAF init segment.
func (d *AV1Data) GenCMAFInitData() ([]byte, error) {
	sw := bits.NewFixedSliceWriter(int(d.outInit.Size()))
	if err := d.outInit.EncodeSW(sw); err != nil {
		return nil, err
	}
	return sw.Bytes(), nil
}

// GenLOCVideoConfig returns the AV1 sequence-header OBU(s) to prepend to each
// keyframe temporal unit in LOC payloads, or nil when the coded samples already
// embed the sequence header (as SVT-AV1/ffmpeg emit). AV1 OBUs are self-
// delimiting (obu_has_size_field=1), so the config bytes can be concatenated
// directly in front of the frame OBUs — no length prefixing (unlike AVC/HEVC).
func (d *AV1Data) GenLOCVideoConfig() []byte {
	if !d.locNeedsConfig {
		return nil
	}
	return d.configOBUs
}

// Codec returns the CMAF codec string.
func (d *AV1Data) Codec() string {
	return d.codec
}

// GetInit returns the output init segment.
func (d *AV1Data) GetInit() *mp4.InitSegment {
	return d.outInit
}

func (d *AV1Data) Clone() (CodecSpecificData, error) {
	clonedInit, err := cloneInitSegment(d.outInit)
	if err != nil {
		return nil, err
	}
	clone := *d
	clone.outInit = clonedInit
	return &clone, nil
}

//
// =======================
// AAC
// =======================

type AACData struct {
	inInit        *mp4.InitSegment
	outInit       *mp4.InitSegment
	codec         string
	sampleRate    uint32
	channelConfig string
}

// GenCMAFInitData returns a base64 encoded CMAF initialization segment.
func (d *AACData) GenCMAFInitData() ([]byte, error) {
	sw := bits.NewFixedSliceWriter(int(d.outInit.Size()))
	err := d.outInit.EncodeSW(sw)
	if err != nil {
		return nil, err
	}
	return sw.Bytes(), nil
}

func (d *AACData) Codec() string {
	return d.codec
}

// GetInit returns the output init segment.
func (d *AACData) GetInit() *mp4.InitSegment {
	return d.outInit
}

func (d *AACData) Clone() (CodecSpecificData, error) {
	clonedInit, err := cloneInitSegment(d.outInit)
	if err != nil {
		return nil, err
	}
	clone := *d
	clone.outInit = clonedInit
	return &clone, nil
}

// SampleRate returns the AAC sample rate in Hz.
func (d *AACData) SampleRate() uint32 { return d.sampleRate }

// ChannelConfig returns the AAC channel configuration string (decimal integer).
func (d *AACData) ChannelConfig() string { return d.channelConfig }

// initAACData recreates an AAC init segment from an existing init segment.
func initAACData(init *mp4.InitSegment) (*AACData, error) {
	ad := &AACData{
		inInit: init,
	}
	mp4a := init.Moov.Trak.Mdia.Minf.Stbl.Stsd.Mp4a
	esds := mp4a.Esds
	decCfg := esds.DecConfigDescriptor
	ascBytes := decCfg.DecSpecificInfo.DecConfig
	buf := bytes.NewBuffer(ascBytes)
	asc, err := aac.DecodeAudioSpecificConfig(buf)
	if err != nil {
		return nil, fmt.Errorf("could not decode audio specific config: %w", err)
	}
	objectType := asc.ObjectType
	ad.outInit = mp4.CreateEmptyInit()
	lang := init.Moov.Trak.Mdia.Mdhd.GetLanguage()
	if init.Moov.Trak.Mdia.Elng != nil {
		lang = init.Moov.Trak.Mdia.Elng.Language
	}
	timeScale := init.Moov.Trak.Mdia.Mdhd.Timescale
	ad.outInit.AddEmptyTrack(timeScale, "audio", lang)
	ad.sampleRate = uint32(mp4a.SampleRate)
	ad.channelConfig = fmt.Sprintf("%d", asc.ChannelConfiguration)
	esdsOut := mp4.CreateEsdsBox(ascBytes)
	mp4aOut := mp4.CreateAudioSampleEntryBox("mp4a",
		uint16(asc.ChannelConfiguration),
		16, uint16(ad.sampleRate), esdsOut)
	ad.outInit.Moov.Trak.Mdia.Minf.Stbl.Stsd.AddChild(mp4aOut)
	ad.codec = fmt.Sprintf("mp4a.40.%d", objectType)
	return ad, nil
}

//
// =======================
// Opus
// =======================

type OpusData struct {
	inInit        *mp4.InitSegment
	outInit       *mp4.InitSegment
	codec         string
	sampleRate    uint32
	channelConfig string
}

// GenCMAFInitData returns a CMAF initialization segment for Opus.
func (d *OpusData) GenCMAFInitData() ([]byte, error) {
	sw := bits.NewFixedSliceWriter(int(d.outInit.Size()))
	err := d.outInit.EncodeSW(sw)
	if err != nil {
		return nil, err
	}
	return sw.Bytes(), nil
}

func (d *OpusData) Codec() string {
	return d.codec
}

// GetInit returns the output init segment.
func (d *OpusData) GetInit() *mp4.InitSegment {
	return d.outInit
}

func (d *OpusData) Clone() (CodecSpecificData, error) {
	clonedInit, err := cloneInitSegment(d.outInit)
	if err != nil {
		return nil, err
	}
	clone := *d
	clone.outInit = clonedInit
	return &clone, nil
}

// SampleRate returns the Opus input sample rate in Hz.
func (d *OpusData) SampleRate() uint32 { return d.sampleRate }

// ChannelConfig returns the Opus channel configuration string (decimal integer).
func (d *OpusData) ChannelConfig() string { return d.channelConfig }

// initOpusData recreates an Opus init segment from an existing init segment.
func initOpusData(init *mp4.InitSegment) (*OpusData, error) {
	od := &OpusData{
		inInit: init,
	}
	opus := init.Moov.Trak.Mdia.Minf.Stbl.Stsd.Opus
	if opus == nil {
		return nil, fmt.Errorf("no Opus box found in init segment")
	}
	dops := opus.Dops
	if dops == nil {
		return nil, fmt.Errorf("no dOps box found in Opus sample entry")
	}

	od.outInit = mp4.CreateEmptyInit()
	lang := init.Moov.Trak.Mdia.Mdhd.GetLanguage()
	if init.Moov.Trak.Mdia.Elng != nil {
		lang = init.Moov.Trak.Mdia.Elng.Language
	}
	timeScale := init.Moov.Trak.Mdia.Mdhd.Timescale
	od.outInit.AddEmptyTrack(timeScale, "audio", lang)
	od.sampleRate = dops.InputSampleRate
	od.channelConfig = fmt.Sprintf("%d", dops.OutputChannelCount)

	// Create new dOps box for output
	dopsOut := &mp4.DopsBox{
		Version:              dops.Version,
		OutputChannelCount:   dops.OutputChannelCount,
		PreSkip:              dops.PreSkip,
		InputSampleRate:      dops.InputSampleRate,
		OutputGain:           dops.OutputGain,
		ChannelMappingFamily: dops.ChannelMappingFamily,
	}
	opusOut := mp4.CreateAudioSampleEntryBox("Opus",
		uint16(dops.OutputChannelCount),
		16, uint16(od.sampleRate), dopsOut)
	od.outInit.Moov.Trak.Mdia.Minf.Stbl.Stsd.AddChild(opusOut)
	// The codecs string of Opus in ISOBMFF is "opus", in lower case, also in
	// the WebCodecs registry. "Opus" is the sample entry 4CC only, and a
	// browser refuses an MSE SourceBuffer of codecs="Opus" for this stream.
	od.codec = "opus"
	return od, nil
}

//
// =======================
// AC-3 / EC-3
// =======================

type AC3Data struct {
	inInit        *mp4.InitSegment
	outInit       *mp4.InitSegment
	codec         string
	sampleRate    uint32
	channelConfig string
}

// GenCMAFInitData returns a base64 encoded CMAF initialization segment.
func (d *AC3Data) GenCMAFInitData() ([]byte, error) {
	sw := bits.NewFixedSliceWriter(int(d.outInit.Size()))
	if err := d.outInit.EncodeSW(sw); err != nil {
		return nil, err
	}
	return sw.Bytes(), nil
}

func (d *AC3Data) Codec() string {
	return d.codec
}

// GetInit returns the output init segment.
func (d *AC3Data) GetInit() *mp4.InitSegment {
	return d.outInit
}

func (d *AC3Data) Clone() (CodecSpecificData, error) {
	clonedInit, err := cloneInitSegment(d.outInit)
	if err != nil {
		return nil, err
	}
	clone := *d
	clone.outInit = clonedInit
	return &clone, nil
}

// initAC3Data initializes AC-3 data (no SampleEntry recreation)
func initAC3Data(init *mp4.InitSegment) (*AC3Data, error) {
	ad := &AC3Data{inInit: init}

	trak := init.Moov.Trak
	ac3Entry := trak.Mdia.Minf.Stbl.Stsd.AC3
	if ac3Entry == nil || ac3Entry.Dac3 == nil {
		return nil, fmt.Errorf("no dac3 box found")
	}

	// Reuse original init segment
	ad.outInit = init

	ad.codec = "ac-3"
	ad.sampleRate = uint32(ac3Entry.SampleRate)
	ad.channelConfig = fmt.Sprintf("%d", ac3Entry.ChannelCount)

	return ad, nil
}

// initEC3Data initializes EC-3 data (no SampleEntry recreation)
func initEC3Data(init *mp4.InitSegment) (*AC3Data, error) {
	ad := &AC3Data{inInit: init}

	trak := init.Moov.Trak
	ec3Entry := trak.Mdia.Minf.Stbl.Stsd.EC3
	if ec3Entry == nil || ec3Entry.Dec3 == nil {
		return nil, fmt.Errorf("no dec3 box found")
	}

	// Reuse original init segment
	ad.outInit = init

	ad.codec = "ec-3"
	ad.sampleRate = uint32(ec3Entry.SampleRate)
	ad.channelConfig = fmt.Sprintf("%d", ec3Entry.ChannelCount)

	return ad, nil
}
