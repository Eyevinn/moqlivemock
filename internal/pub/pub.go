package pub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/Eyevinn/moqlivemock/internal"
	"github.com/Eyevinn/moqlivemock/internal/qlogfilter"
	"github.com/Eyevinn/moqtransport"
	"github.com/mengelbart/qlog"
)

// NamespaceEntry pairs an announcement namespace with its catalog.
type NamespaceEntry struct {
	Namespace []string
	Catalog   *internal.Catalog
	Packaging string // "cmaf", "loc", or "moqmi"
	// MoqMITracks, when Packaging == "moqmi", maps moqmi-convention track names
	// (e.g. "video0", "audio0") to asset track names. moqmi has no catalog, so
	// this map provides the server-side binding to real asset tracks.
	MoqMITracks MoqMITrackMap
	// Protection is how the audio and video of the namespace is encrypted.
	Protection internal.ProtectionType
}

// Handler handles MoQ publisher sessions. It serves catalogs and publishes
// media tracks (video, audio, subtitles) to subscribers across multiple namespaces.
type Handler struct {
	Namespaces []NamespaceEntry
	Asset      *internal.Asset
	Logfh      io.Writer
	// QlogFilter selects which qlog events reach Logfh; nil writes them all.
	// Build one with qlogfilter.ParseClasses.
	QlogFilter func(qlog.Event) bool
	// Metrics counts sessions, requests and what is sent; nil counts nothing.
	Metrics *Metrics
}

// Handle runs a MoQ session on the given connection, announces all namespaces,
// and serves subscriptions. The context controls the lifetime of publishing goroutines.
func (h *Handler) Handle(ctx context.Context, conn moqtransport.Connection) {
	session := &moqtransport.Session{
		PublishNamespaceHandler:   h.getPublishNamespaceHandler(),
		SubscribeNamespaceHandler: h.getSubscribeNamespaceHandler(),
		SubscribeHandler:          h.getSubscribeHandler(ctx),
		FetchHandler:              h.getFetchHandler(),
		FillHandler:               h.getFillHandler(),
		Implementation:            "Eyevinn/moqlivemock",
		Qlogger: qlogfilter.Wrap(qlog.NewQLOGHandler(h.Logfh, "MoQ QLOG", "MoQ QLOG",
			conn.Perspective().String(), moqtransport.QlogSchema), h.QlogFilter),
		// The publisher priority is what varies per track (priority.go); the
		// subscribers leave subscriber priority at its default. So the few
		// urgency levels the transport has go to the publisher's priority.
		PriorityMapper: moqtransport.PublisherPriorityMapper,
	}
	slog.Info("starting MoQ session", "perspective", conn.Perspective())
	if err := session.Run(ctx, conn); err != nil {
		slog.Error("MoQ Session initialization failed", "error", err)
		if err := conn.CloseWithError(0, "session initialization error"); err != nil {
			slog.Error("failed to close connection", "error", err)
		}
		return
	}
	slog.Info("MoQ session established", "version", session.Version())
	defer h.Metrics.sessionStarted(session.Version(), conn.Protocol())()

	// The namespaces are not pushed at the peer. mlmpub used to open a
	// PUBLISH_NAMESPACE toward every session that connected, which told a
	// subscriber about namespaces it had not asked for and made a prefix
	// filter meaningless; discovery is what SUBSCRIBE_NAMESPACE is for, and
	// getSubscribeNamespaceHandler answers it.

	// Block until the context is cancelled or the session ends.
	select {
	case <-ctx.Done():
	case <-session.Context().Done():
		slog.Info("MoQ session ended", "reason", context.Cause(session.Context()))
	}
}

// interopNamespace is the namespace used by the moq-interop-runner test cases.
// It carries no publisher prefix: the runner addresses it by this exact tuple.
var interopNamespace = []string{"moq-test", "interop"}

// served returns every namespace this publisher answers for.
func (h *Handler) served() [][]string {
	all := make([][]string, 0, len(h.Namespaces)+1)
	for _, ns := range h.Namespaces {
		all = append(all, ns.Namespace)
	}
	return append(all, interopNamespace)
}

// prefixMatches reports whether the namespace starts with the prefix tuple.
// Section 8.4 matches a namespace prefix one field at a time, so ("cmsf")
// matches ("cmsf", "clear") but never ("cmsfclear").
func prefixMatches(prefix, namespace []string) bool {
	if len(prefix) > len(namespace) {
		return false
	}
	for i, p := range prefix {
		if namespace[i] != p {
			return false
		}
	}
	return true
}

// getSubscribeNamespaceHandler answers namespace discovery with the namespaces
// this publisher serves under the requested prefix. Section 6.1 makes
// SUBSCRIBE_NAMESPACE the in-band way to find out what is on offer, and an
// empty prefix asks for all of it.
func (h *Handler) getSubscribeNamespaceHandler() moqtransport.SubscribeNamespaceHandler {
	return moqtransport.SubscribeNamespaceHandlerFunc(func(r *moqtransport.SubscribeNamespaceRequest) {
		announcer, err := r.Accept()
		if err != nil {
			slog.Error("failed to accept namespace subscription", "prefix", r.Prefix(), "error", err)
			return
		}
		prefix := r.Prefix()
		slog.Info("namespace subscription", "prefix", prefix)
		for _, ns := range h.served() {
			if !prefixMatches(prefix, ns) {
				continue
			}
			if err := announcer.Announce(ns); err != nil {
				slog.Error("failed to announce namespace", "namespace", ns, "error", err)
				return
			}
			slog.Info("announced namespace", "namespace", ns)
		}
		// mlmpub's namespaces are fixed for the life of the process, so there
		// is nothing further to send. The subscription lasts until the peer
		// ends its request stream.
		<-r.Context().Done()
	})
}

func isInteropNamespace(ns []string) bool {
	return tupleEqual(ns, interopNamespace)
}

func (h *Handler) getPublishNamespaceHandler() moqtransport.PublishNamespaceHandler {
	return moqtransport.PublishNamespaceHandlerFunc(func(r *moqtransport.PublishNamespaceRequest) {
		if isInteropNamespace(r.Namespace()) {
			slog.Info("accepting interop announcement", "namespace", r.Namespace())
			if err := r.Accept(); err != nil {
				slog.Error("failed to accept interop announcement", "error", err)
			}
			return
		}
		slog.Warn("got unexpected announcement", "namespace", r.Namespace())
		h.Metrics.reject(requestPublishNamespace, reasonNotAccepted)
		if err := r.Reject(moqtransport.RequestErrorUninterested,
			"publisher doesn't take announcements"); err != nil {
			slog.Error("failed to reject announcement", "error", err)
		}
	})
}

// findNamespace returns the NamespaceEntry matching the given namespace tuple, or nil.
func (h *Handler) findNamespace(ns []string) *NamespaceEntry {
	for i := range h.Namespaces {
		if tupleEqual(ns, h.Namespaces[i].Namespace) {
			return &h.Namespaces[i]
		}
	}
	return nil
}

// catalogLocation is where the catalog lives: it is a single Object, {0, 0},
// so that is also its subscription's Largest Object.
var catalogLocation = moqtransport.Location{Group: 0, Object: 0}

func (h *Handler) getFetchHandler() moqtransport.FetchHandler {
	return moqtransport.FetchHandlerFunc(func(r *moqtransport.FetchRequest) {
		reject := func(label, reason string) {
			h.Metrics.reject(requestFetch, label)
			if err := r.Reject(moqtransport.RequestErrorDoesNotExist, reason); err != nil {
				slog.Error("failed to reject fetch", "error", err, "reason", reason)
			}
		}
		nsEntry := h.findNamespace(r.Namespace())
		if nsEntry == nil {
			slog.Warn("fetch: unknown namespace", "received", r.Namespace())
			reject(reasonUnknownNamespace, "non-matching namespace")
			return
		}
		if nsEntry.Packaging == "moqmi" {
			reject(reasonNoCatalog, "moq-mi has no catalog")
			return
		}
		if r.Track() != "catalog" {
			reject(reasonNotCatalog, "only catalog is fetchable")
			return
		}

		// The catalog is the Track's only Object, so any range that is not
		// empty holds it. One that starts after it is INVALID_RANGE (draft-22
		// Section 9.20.9). A draft-18 joining FETCH arrives already resolved
		// against its subscription, and resolves the same way.
		rng, ok := r.Range(catalogLocation, true)
		if !ok {
			h.Metrics.reject(requestFetch, reasonInvalidRange)
			if err := r.Reject(moqtransport.RequestErrorInvalidRange, "range starts after the catalog"); err != nil {
				slog.Error("failed to reject fetch", "error", err)
			}
			return
		}
		response, err := r.Accept()
		if err != nil {
			slog.Error("failed to accept fetch", "error", err)
			return
		}
		if !h.serveCatalog(response, nsEntry) {
			return
		}
		joining, isJoining := r.Joining()
		slog.Info("served catalog via FETCH", "namespace", r.Namespace(),
			"joining", isJoining, "joiningRequestID", joining, "range", rng)
	})
}

// getFillHandler serves the fills a draft-22 subscriber asks for along with a
// SUBSCRIBE, which is how it joins a track at its current Group. As with
// FETCH, only the catalog has a past to fill from: the media tracks are
// generated live, from the next Group on. Refusing a fill resets its stream
// and leaves the subscription alone.
func (h *Handler) getFillHandler() moqtransport.FillHandler {
	return moqtransport.FillHandlerFunc(func(r *moqtransport.FillRequest) {
		nsEntry := h.findNamespace(r.Namespace())
		var refusal string
		switch {
		case nsEntry == nil:
			refusal = reasonUnknownNamespace
		case nsEntry.Packaging == packagingMoqMI:
			refusal = reasonNoCatalog
		case r.Track() != catalogTrackName:
			refusal = reasonNotCatalog
		case !r.Range().Contains(catalogLocation):
			refusal = reasonInvalidRange
		}
		if refusal != "" {
			h.Metrics.reject(requestFill, refusal)
			slog.Info("refusing fill", "namespace", r.Namespace(), "track", r.Track(),
				"range", r.Range())
			if err := r.Reject(moqtransport.StreamErrorInternal); err != nil {
				slog.Debug("failed to refuse fill", "error", err)
			}
			return
		}
		response, err := r.Accept()
		if err != nil {
			slog.Error("failed to open fill", "error", err)
			return
		}
		if h.serveCatalog(response, nsEntry) {
			slog.Info("served catalog via fill", "namespace", r.Namespace(), "range", r.Range())
		}
	})
}

// serveCatalog writes the catalog Object to a FETCH or fill response and
// closes it, and reports whether it got that far.
func (h *Handler) serveCatalog(response *moqtransport.FetchResponse, nsEntry *NamespaceEntry) bool {
	catalogJSON, err := json.Marshal(nsEntry.Catalog)
	if err != nil {
		slog.Error("failed to marshal catalog", "error", err)
		response.Reset(moqtransport.StreamErrorInternal)
		return false
	}
	// The priority travels with the object. It does not schedule the
	// stream: a FETCH response can mix priorities, so moqtransport
	// schedules it at the default publisher priority.
	if err := response.WriteObject(moqtransport.Object{
		GroupID:  catalogLocation.Group,
		ObjectID: catalogLocation.Object,
		Priority: CatalogPriority,
		Payload:  catalogJSON,
	}); err != nil {
		slog.Error("failed to write catalog", "error", err)
		response.Reset(moqtransport.StreamErrorInternal)
		return false
	}
	if err := response.Close(); err != nil {
		slog.Error("failed to close catalog response", "error", err)
		return false
	}
	return true
}

func (h *Handler) getSubscribeHandler(ctx context.Context) moqtransport.SubscribeHandler {
	clientIP := internal.ClientIP(ctx)
	return moqtransport.SubscribeHandlerFunc(func(r *moqtransport.SubscribeRequest) {
		namespace, track := r.Namespace(), r.Track()

		reject := func(label, reason string) {
			h.Metrics.reject(requestSubscribe, label)
			if err := r.Reject(moqtransport.RequestErrorDoesNotExist, reason); err != nil {
				slog.Error("failed to reject subscription", "error", err, "reason", reason)
			}
		}
		accept := func(opts ...moqtransport.SubscribeOkOption) *moqtransport.Subscription {
			subscription, err := r.Accept(opts...)
			if err != nil {
				slog.Error("failed to accept subscription", "error", err,
					"namespace", namespace, "track", track)
				return nil
			}
			return subscription
		}

		// Accept interop test subscriptions (control-plane only, no media).
		if isInteropNamespace(namespace) {
			slog.Info("accepting interop subscription", "namespace", namespace, "track", track)
			if accept() != nil {
				h.Metrics.subscribed(namespace, interopTrackLabel)
			}
			return
		}
		nsEntry := h.findNamespace(namespace)
		if nsEntry == nil {
			slog.Warn("got unexpected subscription namespace", "received", namespace)
			reject(reasonUnknownNamespace, "non-matching namespace")
			return
		}

		// publish publishes a media or subtitle track on its own goroutine,
		// until the subscription or ctx ends.
		publish := func(subscription *moqtransport.Subscription, packaging, media string,
			publishTrack func(*Publisher)) {
			go h.Metrics.publish(subscription, publication{
				clientIP: clientIP, namespace: nsEntry, track: track, packaging: packaging, media: media,
			}, publishTrack)
		}

		// moq-mi namespaces are catalogless and use fixed convention track names.
		if nsEntry.Packaging == "moqmi" {
			if track == "catalog" {
				reject(reasonNoCatalog, "moq-mi has no catalog")
				return
			}
			assetTrack := ResolveMoqMITrack(nsEntry.MoqMITracks, track)
			if assetTrack == "" {
				reject(reasonUnknownTrack, "unknown moq-mi track")
				return
			}
			subscription := accept()
			if subscription == nil {
				return
			}
			slog.Info("got moq-mi subscription", "track", track,
				"assetTrack", assetTrack, "namespace", namespace)
			publish(subscription, packagingMoqMI, h.mediaType(assetTrack), func(p *Publisher) {
				PublishMoqMITrack(ctx, p, h.Asset, assetTrack, track)
			})
			return
		}

		if track == "catalog" {
			// Advertise the catalog's largest location so subscribers can
			// resolve a relative Joining FETCH (offset 0) against this
			// subscription per MSF draft-02 §5. The catalog is a single full
			// object at {group:0, object:0}. We still write object 0 on the
			// subscription below for backward compatibility with
			// subscribe-only clients; joining clients dedupe it against the
			// FETCH (objects <= largest are skipped on the subscription).
			subscription := accept(moqtransport.WithLargestObject(catalogLocation))
			if subscription == nil {
				return
			}
			h.Metrics.subscribed(namespace, track)
			if err := h.writeCatalog(subscription, nsEntry); err != nil {
				slog.Error("failed to publish catalog", "error", err, "namespace", namespace)
			}
			return
		}

		// Check for subtitle tracks first.
		if st, packaging := h.Asset.ResolveSubtitleTrack(track); st != nil {
			subscription := accept()
			if subscription == nil {
				return
			}
			slog.Info("got subtitle subscription", "track", track, "namespace", namespace,
				"packaging", packaging)
			publish(subscription, packaging, mediaSubtitles, func(p *Publisher) {
				PublishSubtitleTrack(ctx, p, st, track, packaging)
			})
			return
		}

		// Check for video/audio tracks in this namespace's catalog.
		for _, catalogTrack := range nsEntry.Catalog.Tracks {
			if track != catalogTrack.Name {
				continue
			}
			subscription := accept()
			if subscription == nil {
				return
			}
			slog.Info("got subscription", "track", catalogTrack.Name, "namespace", namespace,
				"packaging", nsEntry.Packaging)
			media := h.mediaType(strings.TrimSuffix(track, internal.LocmafTrackSuffix))
			if nsEntry.Packaging == packagingLOC {
				publish(subscription, packagingLOC, media, func(p *Publisher) {
					PublishLOCTrack(ctx, p, h.Asset, track)
				})
			} else {
				publish(subscription, catalogTrack.Packaging, media, func(p *Publisher) {
					PublishTrack(ctx, p, h.Asset, track, catalogTrack.Packaging)
				})
			}
			return
		}
		reject(reasonUnknownTrack, "unknown track")
	})
}

// mediaType returns the media label of an audio or video track of the asset.
func (h *Handler) mediaType(assetTrack string) string {
	if ct := h.Asset.GetTrackByName(assetTrack); ct != nil && ct.ContentType == mediaVideo {
		return mediaVideo
	}
	return mediaAudio
}

// writeCatalog publishes the catalog as a single object at {0, 0}.
func (h *Handler) writeCatalog(subscription *moqtransport.Subscription, nsEntry *NamespaceEntry) error {
	catalogJSON, err := json.Marshal(nsEntry.Catalog)
	if err != nil {
		return fmt.Errorf("marshalling catalog: %w", err)
	}
	sg, err := subscription.OpenSubgroup(0, 0, CatalogPriority, moqtransport.WithEndOfGroup())
	if err != nil {
		return fmt.Errorf("opening subgroup: %w", err)
	}
	if _, err := sg.WriteObject(0, catalogJSON); err != nil {
		sg.Reset(moqtransport.StreamErrorInternal)
		return fmt.Errorf("writing catalog: %w", err)
	}
	return sg.Close()
}

// abortSubgroup resets a subgroup that ends before its last object. The media
// subgroups set the END_OF_GROUP bit, so a FIN would tell the subscriber that
// the missing objects do not exist.
func abortSubgroup(ctx context.Context, sg *Subgroup) {
	code := moqtransport.StreamErrorInternal
	if ctx.Err() != nil {
		code = moqtransport.StreamErrorCancelled
	}
	sg.Reset(code)
}

// PublishTrack publishes media track data in MoQ groups, pacing delivery to wall-clock time.
func PublishTrack(ctx context.Context, publisher *Publisher,
	asset *internal.Asset, trackName, packaging string) {

	// LOCMAF variant tracks in a unified CMSF catalog are named
	// <contentTrack>_locmaf; strip the suffix to find the content track.
	assetTrackName := strings.TrimSuffix(trackName, internal.LocmafTrackSuffix)
	ct := asset.GetTrackByName(assetTrackName)
	if ct == nil {
		slog.Error("track not found", "track", trackName)
		return
	}
	now := time.Now().UnixMilli()
	currGroupNr := internal.CurrMoQGroupNr(ct, uint64(now), internal.MoqGroupDurMS)
	groupNr := currGroupNr + 1 // Start stream on next group
	slog.Info("publishing track", "track", trackName, "group", groupNr)
	for {
		if ctx.Err() != nil {
			return
		}
		sg, err := publisher.OpenSubgroup(groupNr, 0, trackPriority(ct), moqtransport.WithEndOfGroup())
		if err != nil {
			slog.Error("failed to open subgroup", "error", err)
			return
		}
		mg, err := internal.GenMoQGroup(ct, groupNr, ct.SampleBatch, internal.MoqGroupDurMS, packaging)
		if err != nil {
			slog.Error("failed to generate MoQ group", "track", ct.Name, "group", groupNr, "error", err)
			abortSubgroup(ctx, sg)
			return
		}
		slog.Info("writing MoQ group", "track", ct.Name, "group", groupNr, "objects", len(mg.MoQObjects))
		err = internal.WriteMoQGroup(ctx, ct, mg, sg.WriteObject)
		if err != nil {
			slog.Error("failed to write MoQ group", "error", err)
			abortSubgroup(ctx, sg)
			return
		}
		err = sg.Close()
		if err != nil {
			slog.Error("failed to close subgroup", "error", err)
			return
		}
		slog.Debug("published MoQ group", "track", ct.Name, "group", groupNr, "objects", len(mg.MoQObjects))
		groupNr++
	}
}

// LOC Object Property IDs from draft-ietf-moq-loc-05 §2.3.
const (
	// locPropVideoFrameMarking is the LOC Video Frame Marking property
	// (§2.3.2.2): the frame marking of RFC 9626 Section 3 as a length-prefixed
	// value. It lets a receiver find the independent frames without parsing
	// the bitstream.
	locPropVideoFrameMarking = 0x09

	// locPropTimestamp is the LOC Timestamp property: microseconds since the
	// Unix epoch when no Timescale property is present.
	//
	// The codepoint has moved twice. draft-ietf-moq-loc-03 moved it from 0x06
	// to 0x0A because MOQT's Properties registry allocates 0x06 to
	// SUBGROUP_DELIVERY_TIMEOUT, which is Track scope only, so a 0x06 Object
	// Property is a malformed track from draft-18 onwards. draft-04 then moved
	// it again to 0x10, publishing a settled registry table where -03 still
	// carried "IANA, please assign" on its neighbours.
	locPropTimestamp = 0x10
)

// locFrameMarking returns the Video Frame Marking value for an Object that holds
// one whole frame: the one-byte form of RFC 9626 Section 3.2 with S (start of
// frame) and E (end of frame) set, and I set for an independent frame. D
// (discardable) stays 0, since mlmpub does not know which frames can be dropped.
func locFrameMarking(independent bool) []byte {
	const startOfFrame, endOfFrame, independentFrame = 0x80, 0x40, 0x20
	marking := byte(startOfFrame | endOfFrame)
	if independent {
		marking |= independentFrame
	}
	return []byte{marking}
}

// PublishLOCTrack publishes LOC media track data (one raw frame per object) in MoQ groups,
// pacing delivery to wall-clock time. Each object carries a LOC Timestamp property
// (draft-ietf-moq-loc-05 §2.3.1.1) with the sample presentation time in microseconds
// since the Unix epoch, and each video object also a Video Frame Marking property
// (§2.3.2.2) that marks the key frames.
func PublishLOCTrack(ctx context.Context, publisher *Publisher,
	asset *internal.Asset, trackName string) {
	ct := asset.GetTrackByName(trackName)
	if ct == nil {
		slog.Error("track not found", "track", trackName)
		return
	}
	timebase := uint64(ct.TimeScale)
	sampleDur := uint64(ct.SampleDur)
	if timebase == 0 || sampleDur == 0 {
		slog.Error("LOC: invalid track timing", "track", trackName, "timescale", timebase, "sampleDur", sampleDur)
		return
	}

	var videoConfig []byte
	switch sd := ct.SpecData.(type) {
	case *internal.AVCData:
		videoConfig = sd.GenLOCVideoConfig()
	case *internal.HEVCData:
		videoConfig = sd.GenLOCVideoConfig()
	case *internal.AV1Data:
		// nil when keyframes already carry the sequence header OBU in-band
		// (SVT-AV1/ffmpeg), otherwise the sequence header OBU to prepend.
		videoConfig = sd.GenLOCVideoConfig()
	}

	// Optional CTA-608 caption injection (no-op unless -cc608 installed an
	// enabled generator on this video track).
	captioner := newVideoCaptioner(ct)

	now := time.Now().UnixMilli()
	currGroupNr := internal.CurrMoQGroupNr(ct, uint64(now), internal.MoqGroupDurMS)
	groupNr := currGroupNr + 1 // Start stream on next group
	slog.Info("publishing LOC track", "track", trackName, "group", groupNr)
	for {
		if ctx.Err() != nil {
			return
		}
		// Every object on this stream carries a LOC Timestamp property, and
		// draft-18 puts the PROPERTIES bit in the subgroup header rather than
		// per object, so it has to be declared when the stream is opened.
		sg, err := publisher.OpenSubgroup(groupNr, 0, trackPriority(ct),
			moqtransport.WithObjectProperties(), moqtransport.WithEndOfGroup())
		if err != nil {
			slog.Error("failed to open subgroup", "error", err)
			return
		}
		startNr, endNr := internal.CalcLOCGroupRange(ct, groupNr, internal.MoqGroupDurMS)
		// A LOC group is one wall-clock second, so groupNr is the caption clock
		// anchor in whole seconds. ccSched is nil (no splicing) when captions
		// are off.
		ccSched := captioner.schedule(int64(groupNr), startNr, endNr)
		slog.Info("writing LOC group", "track", ct.Name, "group", groupNr, "objects", endNr-startNr)
		objectID := uint64(0)
		for sampleNr := startNr; sampleNr < endNr; sampleNr++ {
			if ctx.Err() != nil {
				abortSubgroup(ctx, sg)
				return
			}
			_, origNr := ct.CalcSample(sampleNr)
			sample := ct.Samples[origNr]
			// Splice the frame's CTA-608 envelope before the (optional)
			// videoConfig prepend, so the decoder configuration (AVC/HEVC
			// parameter sets, AV1 sequence header OBU) stays ahead of the
			// captions, which in turn stay ahead of the picture data.
			data := captioner.spliceFrame(sample.Data, ccSched, sampleNr, startNr)

			sampleTime := sampleNr * sampleDur
			objTimeMS := int64(sampleTime * 1000 / timebase)
			waitMS := objTimeMS - time.Now().UnixMilli()
			if waitMS > 0 {
				select {
				case <-ctx.Done():
					abortSubgroup(ctx, sg)
					return
				case <-time.After(time.Duration(waitMS) * time.Millisecond):
				}
			}

			var payload []byte
			if videoConfig != nil && sample.IsSync() {
				payload = make([]byte, 0, len(videoConfig)+len(data))
				payload = append(payload, videoConfig...)
				payload = append(payload, data...)
			} else {
				payload = data
			}

			// Compute sampleTime * 1_000_000 / timebase without uint64 overflow.
			// sampleTime can reach ~1.8e15 for wall-clock-anchored live streams, so a
			// naive multiply overflows; split into quotient and fractional microseconds.
			timestampUs := (sampleTime/timebase)*1_000_000 + (sampleTime%timebase)*1_000_000/timebase
			properties := moqtransport.KVPList{
				{Type: locPropTimestamp, ValueVarInt: timestampUs},
			}
			if ct.ContentType == "video" {
				properties = append(properties, moqtransport.KeyValuePair{
					Type: locPropVideoFrameMarking, ValueBytes: locFrameMarking(sample.IsSync()),
				})
			}
			if _, err := sg.WriteObjectWithProperties(objectID, properties, payload); err != nil {
				slog.Error("failed to write LOC object", "track", ct.Name, "group", groupNr,
					"object", objectID, "error", err)
				abortSubgroup(ctx, sg)
				return
			}
			objectID++
		}
		if err := sg.Close(); err != nil {
			slog.Error("failed to close subgroup", "error", err)
			return
		}
		slog.Debug("published LOC group", "track", ct.Name, "group", groupNr, "objects", objectID)
		groupNr++
	}
}

// PublishSubtitleTrack publishes subtitle track data in MoQ groups, one object
// per video object, pacing each object to the wall-clock end of its chunk.
// trackName is the catalog name, which for packaging "locmaf" carries the
// LOCMAF suffix.
func PublishSubtitleTrack(ctx context.Context, publisher *Publisher, st *internal.SubtitleTrack,
	trackName, packaging string) {
	now := time.Now().UnixMilli()
	currGroupNr := internal.CurrSubtitleGroupNr(uint64(now), internal.MoqGroupDurMS)
	groupNr := currGroupNr + 1 // Start stream on next group
	slog.Info("publishing subtitle track", "track", trackName, "group", groupNr)

	for {
		if ctx.Err() != nil {
			return
		}

		sg, err := publisher.OpenSubgroup(groupNr, 0, SubtitlePriority, moqtransport.WithEndOfGroup())
		if err != nil {
			slog.Error("failed to open subgroup for subtitle", "error", err)
			return
		}

		mg, err := internal.GenSubtitleGroup(st, groupNr, internal.MoqGroupDurMS, packaging)
		if err != nil {
			slog.Error("failed to generate subtitle group", "error", err)
			abortSubgroup(ctx, sg)
			return
		}

		slog.Debug("writing MoQ subtitle group", "track", trackName, "group", groupNr, "objects", len(mg.MoQObjects))

		err = internal.WriteSubtitleGroup(ctx, mg, sg.WriteObject)
		if err != nil {
			slog.Error("failed to write subtitle MoQ group", "error", err)
			abortSubgroup(ctx, sg)
			return
		}

		err = sg.Close()
		if err != nil {
			slog.Error("failed to close subtitle subgroup", "error", err)
			return
		}

		slog.Debug("published subtitle MoQ group", "track", trackName, "group", groupNr)
		groupNr++
	}
}

func tupleEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i, t := range a {
		if t != b[i] {
			return false
		}
	}
	return true
}
