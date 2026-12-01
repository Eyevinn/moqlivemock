package sub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/Eyevinn/locmaf"
	"github.com/Eyevinn/moqlivemock/internal"
	"github.com/Eyevinn/moqlivemock/internal/qlogfilter"
	"github.com/Eyevinn/moqtransport"
	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/mengelbart/qlog"
)

// Handler handles MoQ subscriber sessions. It subscribes to a catalog,
// selects tracks, and reads media data.
type Handler struct {
	Namespace    []string
	Outs         map[string]io.Writer
	Logfh        io.Writer
	VideoName    string
	AudioName    string
	SubsName     string
	UseFetch     bool     // Deprecated: equivalent to CatalogMode == "fetch"
	CatalogMode  string   // "joining" (default), "subscribe", or "fetch"
	AcceptAny    bool     // Accept any announced namespace
	Discover     bool     // Discovery mode: list namespaces and exit
	CatalogTrack string   // Catalog track name (default "catalog")
	Protocols    []string // Application protocols offered to the peer (ALPN / WT subprotocol)
	// QlogFilter selects which qlog events reach Logfh; nil writes them all.
	// Build one with qlogfilter.ParseClasses.
	QlogFilter func(qlog.Event) bool
	// Path and Authority are the PATH and AUTHORITY setup options, which a
	// client sends over native QUIC when the URL it dialled has them
	// (internal.RelayURL). Empty sends neither.
	Path      string
	Authority string

	catalog    *internal.Catalog
	mux        *CmafMux
	cenc       *CENC
	locWriters map[string]interface{ Write([]byte) error } // LOC output writers keyed by media type
}

// RunWithConn sets up the mux (if Outs["mux"] is set) and runs the subscriber
// session on the given connection.
func (h *Handler) RunWithConn(ctx context.Context, conn moqtransport.Connection) error {
	if h.Outs["mux"] != nil {
		h.mux = NewCmafMux(h.Outs["mux"])
	}
	if h.CatalogTrack == "" {
		h.CatalogTrack = "catalog"
	}
	if h.Discover {
		return h.runDiscover(ctx, conn)
	}
	if IsMoqMINamespace(h.Namespace) {
		h.handleMoqMI(ctx, conn)
	} else {
		h.handle(ctx, conn)
	}
	<-ctx.Done()
	slog.Info("end of RunWithConn")
	return ctx.Err()
}

func (h *Handler) runDiscover(ctx context.Context, conn moqtransport.Connection) error {
	session, err := h.startSession(ctx, conn)
	if err != nil {
		return fmt.Errorf("session init: %w", err)
	}
	// Ask, rather than wait to be told. A relay owes PUBLISH_NAMESPACE only to
	// subscribers that sent SUBSCRIBE_NAMESPACE (Section 8.4), so listening
	// alone discovers nothing behind one; an origin publisher that volunteers
	// its namespaces still reaches the handler set up in startSession.
	sub, err := session.SubscribeNamespace(ctx, nil)
	if err != nil {
		slog.Info("peer took no namespace subscription, listening for announcements instead",
			"error", err)
		<-ctx.Done()
		return nil
	}
	defer func() {
		if err := sub.Close(); err != nil {
			slog.Debug("failed to close namespace subscription", "error", err)
		}
	}()
	slog.Info("connected, subscribed to all namespaces...")
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev := <-sub.Namespaces():
			if ev.Available {
				slog.Info("discovered namespace", "namespace", ev.Namespace)
			} else {
				slog.Info("namespace withdrawn", "namespace", ev.Namespace)
			}
		}
	}
}

func (h *Handler) getPublishNamespaceHandler() moqtransport.PublishNamespaceHandler {
	return moqtransport.PublishNamespaceHandlerFunc(func(r *moqtransport.PublishNamespaceRequest) {
		namespace := r.Namespace()
		if h.AcceptAny || h.Discover {
			slog.Info("discovered namespace", "namespace", namespace)
			if err := r.Accept(); err != nil {
				slog.Error("failed to accept announcement", "error", err)
			}
			return
		}
		if !tupleEqual(namespace, h.Namespace) {
			slog.Warn("got unexpected announcement namespace",
				"received", namespace, "expected", h.Namespace)
			if err := r.Reject(moqtransport.RequestErrorUninterested, "non-matching namespace"); err != nil {
				slog.Error("failed to reject announcement", "error", err)
			}
			return
		}
		if err := r.Accept(); err != nil {
			slog.Error("failed to accept announcement", "error", err)
		}
	})
}

// startSession creates and runs a MoQ subscriber session on the given connection,
// returning the running session on success.
func (h *Handler) startSession(ctx context.Context, conn moqtransport.Connection) (*moqtransport.Session, error) {
	session := &moqtransport.Session{
		PublishNamespaceHandler: h.getPublishNamespaceHandler(),
		Implementation:          "Eyevinn/moqlivemock",
		Path:                    h.Path,
		Authority:               h.Authority,
		Qlogger: qlogfilter.Wrap(qlog.NewQLOGHandler(h.Logfh, "MoQ QLOG", "MoQ QLOG",
			conn.Perspective().String(), moqtransport.QlogSchema), h.QlogFilter),
	}
	if err := session.Run(ctx, conn); err != nil {
		return nil, err
	}
	slog.Info("MoQ session established", "version", session.Version())
	return session, nil
}

func (h *Handler) handle(ctx context.Context, conn moqtransport.Connection) {
	session, err := h.startSession(ctx, conn)
	if err != nil {
		slog.Error("MoQ Session initialization failed", "error", err)
		err = conn.CloseWithError(0, "session initialization error")
		if err != nil {
			slog.Error("failed to close connection", "error", err)
		}
		return
	}

	mode := h.CatalogMode
	if h.UseFetch {
		mode = "fetch"
	}
	if mode == "" {
		mode = "joining"
	}
	switch mode {
	case "joining":
		err = h.joiningCatalog(ctx, session, h.Namespace)
	case "subscribe":
		err = h.subscribeToCatalog(ctx, session, h.Namespace)
	case "fetch":
		err = h.fetchCatalog(ctx, session, h.Namespace)
	default:
		err = fmt.Errorf("unknown catalog mode %q (want joining, subscribe, or fetch)", mode)
	}
	if err != nil {
		slog.Error("failed to retrieve catalog", "error", err, "mode", mode)
		err = conn.CloseWithError(0, "internal error")
		if err != nil {
			slog.Error("failed to close connection", "error", err)
		}
		return
	}
	videoTrack := ""
	audioTrack := ""
	subsTrack := ""
	isLOC := false
	for i := range h.catalog.Tracks {
		track := &h.catalog.Tracks[i]
		if track.Packaging == "loc" {
			isLOC = true
		}

		// Resolve the init data the track references in the catalog
		// InitDataList. Empty for LOC tracks (in-band config).
		initData, _ := h.catalog.InitDataFor(track)

		var protectedMoov *mp4.MoovBox
		if track.Packaging == "locmaf" {
			// A LOCMAF track ships uncompressed CMAF init in the catalog —
			// no translation needed downstream, but we still need to
			// extract the moov for CENC tracks so the decrypt pipeline can
			// pick up the tenc defaults / KID.
			//
			// Only a track of the packaging version the locmaf module
			// implements is usable, and one that signals no version must
			// not be subscribed to. Skip any other, so that the catalog's
			// other packagings of the same source stay selectable.
			if v, ok := track.LocmafPackagingVersion(); !ok || v != locmaf.Version {
				slog.Warn("skipping LOCMAF track of unsupported version", "track", track.Name,
					"version", v, "supported", locmaf.Version)
				continue
			}
			if len(track.ContentProtectionRefIDs) > 0 {
				init, perr := parseCMAFInit(initData)
				if perr != nil {
					slog.Error("failed to parse LOCMAF init", "error", perr)
					return
				}
				protectedMoov = init.Moov
			}
		}

		// If track is encrypted, the init data needs to be adjusted
		if len(track.ContentProtectionRefIDs) > 0 {
			if h.cenc == nil {
				h.cenc = &CENC{
					DecryptInfo: make(map[string]mp4.DecryptInfo),
				}
			}
			if protectedMoov != nil {
				if h.cenc.ProtectedMoov == nil {
					h.cenc.ProtectedMoov = make(map[string]*mp4.MoovBox)
				}
				h.cenc.ProtectedMoov[track.Name] = protectedMoov
			}
			decrypted, derr := h.decryptInit(track, initData)
			if derr != nil {
				slog.Error("failed to decrypt init data", "error", derr)
			} else {
				initData = decrypted
			}
		}
		// Select video track
		if track.Role == "video" {
			if h.VideoName != "" {
				if videoTrack == "" && strings.Contains(track.Name, h.VideoName) {
					videoTrack = track.Name
					slog.Info("selected video track based on substring match", "trackName", track.Name, "substring", h.VideoName)
				}
			} else if videoTrack == "" {
				videoTrack = track.Name
			}

			if videoTrack == track.Name {
				if track.Packaging == "loc" {
					// LOC: set up AnnexB video writer
					if h.Outs["video"] != nil {
						h.initLOCWriter("video", &LOCVideoWriter{W: h.Outs["video"]})
					}
					if h.mux != nil {
						slog.Warn("LOC-to-fMP4 mux not supported, use -videoout/-audioout for LOC")
					}
				} else {
					// CMAF: write init segment and set up mux
					if h.Outs["video"] != nil {
						err = unpackWrite(initData, h.Outs["video"])
						if err != nil {
							slog.Error("failed to write init data", "error", err)
						}
					}
					if h.mux != nil {
						err = h.mux.AddInit(initData, "video")
						if err != nil {
							slog.Error("failed to add init data", "error", err)
						}
					}
				}
			}
		}

		// Select audio track
		if track.Role == "audio" {
			if h.AudioName != "" {
				if audioTrack == "" && strings.Contains(track.Name, h.AudioName) {
					audioTrack = track.Name
					slog.Info("selected audio track based on substring match", "trackName", track.Name, "substring", h.AudioName)
				}
			} else if audioTrack == "" {
				audioTrack = track.Name
			}

			if audioTrack == track.Name {
				if track.Packaging == "loc" {
					// LOC: set up audio writer based on codec
					if h.Outs["audio"] != nil {
						if strings.HasPrefix(track.Codec, "mp4a") {
							sr := 0
							if track.SampleRate != nil {
								sr = *track.SampleRate
							}
							aacW, aacErr := NewLOCAACWriter(h.Outs["audio"], track.Codec, sr, track.ChannelConfig)
							if aacErr != nil {
								slog.Error("failed to create LOC AAC writer", "error", aacErr)
							} else {
								h.initLOCWriter("audio", aacW)
							}
						} else {
							// Opus or other: raw output
							h.initLOCWriter("audio", &LOCOpusWriter{W: h.Outs["audio"]})
						}
					}
					if h.mux != nil {
						slog.Warn("LOC-to-fMP4 mux not supported, use -videoout/-audioout for LOC")
					}
				} else {
					// CMAF: write init segment and set up mux
					if h.Outs["audio"] != nil {
						err = unpackWrite(initData, h.Outs["audio"])
						if err != nil {
							slog.Error("failed to write init data", "error", err)
						}
					}
					if h.mux != nil {
						err = h.mux.AddInit(initData, "audio")
						if err != nil {
							slog.Error("failed to add init data", "error", err)
						}
					}
				}
			}
		}

		// Select subtitle track (wvtt or stpp codec)
		if track.Role == "subtitle" {
			if h.SubsName != "" {
				if subsTrack == "" && strings.Contains(track.Name, h.SubsName) {
					subsTrack = track.Name
					slog.Info("selected subtitle track based on substring match", "trackName", track.Name, "substring", h.SubsName)
				}
			} else if subsTrack == "" && h.Outs["subs"] != nil {
				subsTrack = track.Name
			}

			if subsTrack == track.Name && h.Outs["subs"] != nil {
				err = unpackWrite(initData, h.Outs["subs"])
				if err != nil {
					slog.Error("failed to write subtitle init data", "error", err)
				}
			}
		}
	}
	if isLOC {
		slog.Info("catalog uses LOC packaging")
	}
	if videoTrack != "" {
		_, err := h.subscribeAndRead(ctx, session, h.Namespace, videoTrack, "video")
		if err != nil {
			slog.Error("failed to subscribe to video track", "error", err)
			err = conn.CloseWithError(0, "internal error")
			if err != nil {
				slog.Error("failed to close connection", "error", err)
			}
			return
		}
	}
	if audioTrack != "" {
		_, err := h.subscribeAndRead(ctx, session, h.Namespace, audioTrack, "audio")
		if err != nil {
			slog.Error("failed to subscribe to audio track", "error", err)
			err = conn.CloseWithError(0, "internal error")
			if err != nil {
				slog.Error("failed to close connection", "error", err)
			}
			return
		}
	}
	if subsTrack != "" {
		_, err := h.subscribeAndRead(ctx, session, h.Namespace, subsTrack, "subs")
		if err != nil {
			slog.Error("failed to subscribe to subtitle track", "error", err)
			err = conn.CloseWithError(0, "internal error")
			if err != nil {
				slog.Error("failed to close connection", "error", err)
			}
			return
		}
	}
	if audioTrack == "" && videoTrack == "" && subsTrack == "" {
		slog.Error("no matching tracks found")
		err = conn.CloseWithError(0, "no matching tracks found")
		if err != nil {
			slog.Error("failed to close connection", "error", err)
		}
		return
	}
	<-ctx.Done()
}

// applyCatalog parses a catalog object payload, stores it as the current
// catalog, logs it, and writes it to the "catalog" output if configured.
func (h *Handler) applyCatalog(payload []byte, label string) error {
	var cat internal.Catalog
	if err := json.Unmarshal(payload, &cat); err != nil {
		return err
	}
	h.catalog = &cat
	if slog.Default().Enabled(context.Background(), slog.LevelInfo) {
		fmt.Fprintf(os.Stderr, "%s: %s\n", label, h.catalog.String())
	}
	if w := h.Outs["catalog"]; w != nil {
		indented, err := json.MarshalIndent(h.catalog, "", "  ")
		if err != nil {
			return err
		}
		if _, err := w.Write(append(indented, '\n')); err != nil {
			return err
		}
	}
	return nil
}

// afterLocation reports whether object o lies strictly after loc in
// (group, object) order.
func afterLocation(o *moqtransport.Object, loc moqtransport.Location) bool {
	if o.GroupID != loc.Group {
		return o.GroupID > loc.Group
	}
	return o.ObjectID > loc.Object
}

// catalogReader is where the catalog's current Group comes from when
// joining: a FETCH response or a draft-22 fill. Both read the same way.
type catalogReader interface {
	ReadObject(ctx context.Context) (*moqtransport.FetchObject, error)
	Close() error
}

// fillWait bounds the wait for a catalog fill. A relay that does not serve
// fills may open no fill stream at all, and then nothing would end the wait.
const fillWait = 3 * time.Second

// joiningCatalog retrieves the catalog the spec-recommended way (MSF draft-01
// §5): a SUBSCRIBE for what is published from now on, plus the current Group
// up to the live edge. The latter is object 0 of the current group, the full
// catalog, and any deltas after it. The SUBSCRIBE then carries subsequent
// updates.
//
// Draft-18 asks for the current Group with a relative Joining FETCH (offset
// 0). Draft-22 has no Joining FETCH: the SUBSCRIBE starts at the Next Object
// and carries a fill of the current Group (draft-22 Section 3.5), which
// arrives on a stream of its own. A fill that fails, or does not come, is
// replaced by a standalone FETCH of the same Group.
//
// Objects at or before the subscription's largest location are already
// covered by the FETCH or fill and are skipped on the subscription, which
// also dedupes a publisher that replays object 0 there.
func (h *Handler) joiningCatalog(ctx context.Context, s *moqtransport.Session, namespace []string) error {
	draft18 := s.Version() == moqtransport.Version18
	var opts []moqtransport.SubscribeOption
	if !draft18 {
		opts = append(opts, moqtransport.WithFilter(moqtransport.NextObject()),
			moqtransport.WithFill(moqtransport.FillRange(moqtransport.RelativeStart(1))))
	}
	rs, err := s.Subscribe(ctx, namespace, h.CatalogTrack, opts...)
	if err != nil {
		return err
	}
	largest, hasLargest := rs.LargestObject()
	if !hasLargest {
		_ = rs.Close()
		return fmt.Errorf("catalog subscription reported no content; cannot join it")
	}

	var applied int
	if draft18 {
		// The namespace and track are the subscription's: naming it is the
		// whole point, and the publisher derives the range from its Joining
		// Location so the fetch and the subscription are contiguous.
		var fs *moqtransport.FetchStream
		if fs, err = s.FetchRelative(ctx, rs, 0); err == nil {
			applied, err = h.readCatalogGroup(ctx, fs, "joining fetch")
		}
	} else {
		fillCtx, cancel := context.WithTimeout(ctx, fillWait)
		applied, err = h.readCatalogGroup(fillCtx, rs.Fill(), "fill")
		cancel()
		if err != nil || applied == 0 {
			slog.Warn("catalog fill brought no catalog, fetching its group instead",
				"error", err, "group", largest.Group)
			var fs *moqtransport.FetchStream
			fs, err = s.Fetch(ctx, namespace, h.CatalogTrack,
				moqtransport.AbsoluteRange(moqtransport.Location{Group: largest.Group}, largest))
			if err == nil {
				applied, err = h.readCatalogGroup(ctx, fs, "fetch")
			}
		}
	}
	if err == nil && applied == 0 {
		err = fmt.Errorf("the catalog's current group holds no catalog")
	}
	if err != nil {
		_ = rs.Close()
		return err
	}

	// Continue reading catalog updates on the subscription, skipping anything
	// already covered by the FETCH (location <= largest).
	go func() {
		defer func() { _ = rs.Close() }()
		for {
			o, rerr := rs.ReadObject(ctx)
			if rerr != nil {
				if rerr != io.EOF {
					slog.Debug("catalog subscription ended", "error", rerr)
				}
				return
			}
			if !afterLocation(o, largest) {
				slog.Debug("skipping catalog object already covered by fetch",
					"groupID", o.GroupID, "objectID", o.ObjectID)
				continue
			}
			if aerr := h.applyCatalog(o.Payload, "catalog update"); aerr != nil {
				slog.Error("failed to apply catalog update", "error", aerr)
				continue
			}
			slog.Info("received catalog update",
				"groupID", o.GroupID, "objectID", o.ObjectID, "payloadLength", len(o.Payload))
		}
	}()
	return nil
}

// readCatalogGroup drains a FETCH response or fill, applying each catalog
// Object in turn: object 0 of a group is the full catalog and anything after
// it a delta. It closes r, and reports how many it applied.
func (h *Handler) readCatalogGroup(ctx context.Context, r catalogReader, via string) (int, error) {
	defer func() { _ = r.Close() }()
	applied := 0
	for {
		o, err := r.ReadObject(ctx)
		if errors.Is(err, moqtransport.ErrFetchComplete) {
			return applied, nil
		}
		if err != nil {
			return applied, fmt.Errorf("%s: reading catalog: %w", via, err)
		}
		if o.EndOfRange != 0 {
			// A gap the publisher chose to mark rather than fill.
			slog.Debug("catalog "+via+" reported a gap", "upTo", o.GroupID, "object", o.ObjectID)
			continue
		}
		if err := h.applyCatalog(o.Payload, "catalog ("+via+")"); err != nil {
			return applied, err
		}
		applied++
		slog.Info("fetched catalog via "+via,
			"groupID", o.GroupID, "objectID", o.ObjectID, "payloadLength", len(o.Payload))
	}
}

func (h *Handler) subscribeToCatalog(ctx context.Context, s *moqtransport.Session, namespace []string) error {
	rs, err := s.Subscribe(ctx, namespace, h.CatalogTrack)
	if err != nil {
		return err
	}
	o, err := rs.ReadObject(ctx)
	if err != nil {
		rs.Close()
		if err == io.EOF {
			return nil
		}
		return err
	}

	slog.Info("received catalog",
		"groupID", o.GroupID,
		"subGroupID", o.SubgroupID,
		"payloadLength", len(o.Payload),
	)
	slog.Debug("raw catalog payload", "data", string(o.Payload))
	err = json.Unmarshal(o.Payload, &h.catalog)
	if err != nil {
		slog.Warn("failed to parse catalog as CMSF, dumping raw", "error", err, "raw", string(o.Payload))
		rs.Close()
		// Still write raw catalog to output
		if h.Outs["catalog"] != nil {
			_, _ = h.Outs["catalog"].Write(o.Payload)
			_, _ = h.Outs["catalog"].Write([]byte("\n"))
		}
		return err
	}
	if slog.Default().Enabled(context.Background(), slog.LevelInfo) {
		fmt.Fprintf(os.Stderr, "catalog: %s\n", h.catalog.String())
	}
	if h.Outs["catalog"] != nil {
		indented, err := json.MarshalIndent(h.catalog, "", "  ")
		if err != nil {
			slog.Error("failed to marshal catalog", "error", err)
		} else {
			_, err = h.Outs["catalog"].Write(indented)
			if err != nil {
				slog.Error("failed to write catalog", "error", err)
			}
			_, err = h.Outs["catalog"].Write([]byte("\n"))
			if err != nil {
				slog.Error("failed to write catalog newline", "error", err)
			}
		}
	}

	// Continue reading catalog updates in background
	go func() {
		defer func() { _ = rs.Close() }()
		for {
			o, err := rs.ReadObject(ctx)
			if err != nil {
				if err != io.EOF {
					slog.Debug("catalog subscription ended", "error", err)
				}
				return
			}
			var cat internal.Catalog
			err = json.Unmarshal(o.Payload, &cat)
			if err != nil {
				slog.Error("failed to unmarshal catalog update", "error", err)
				continue
			}
			h.catalog = &cat
			slog.Info("received catalog update",
				"groupID", o.GroupID,
				"subGroupID", o.SubgroupID,
				"payloadLength", len(o.Payload),
			)
			if slog.Default().Enabled(context.Background(), slog.LevelInfo) {
				fmt.Fprintf(os.Stderr, "catalog update: %s\n", h.catalog.String())
			}
			if h.Outs["catalog"] != nil {
				indented, err := json.MarshalIndent(&cat, "", "  ")
				if err != nil {
					slog.Error("failed to marshal catalog update", "error", err)
				} else {
					_, err = h.Outs["catalog"].Write(indented)
					if err != nil {
						slog.Error("failed to write catalog update", "error", err)
					}
					_, err = h.Outs["catalog"].Write([]byte("\n"))
					if err != nil {
						slog.Error("failed to write catalog update newline", "error", err)
					}
				}
			}
		}
	}()

	return nil
}

func (h *Handler) fetchCatalog(ctx context.Context, s *moqtransport.Session, namespace []string) error {
	// The catalog is one object at {0, 0}. A standalone FETCH for it names
	// that Location as both ends of the range, which is inclusive.
	catalogLocation := moqtransport.Location{Group: 0, Object: 0}
	rt, err := s.Fetch(ctx, namespace, h.CatalogTrack,
		moqtransport.AbsoluteRange(catalogLocation, catalogLocation))
	if err != nil {
		return err
	}
	defer func() { _ = rt.Close() }()

	o, err := rt.ReadObject(ctx)
	if err != nil {
		if errors.Is(err, moqtransport.ErrFetchComplete) {
			return fmt.Errorf("catalog fetch returned no objects")
		}
		return err
	}

	if err := json.Unmarshal(o.Payload, &h.catalog); err != nil {
		return err
	}
	slog.Info("fetched catalog",
		"groupID", o.GroupID,
		"subGroupID", o.SubgroupID,
		"payloadLength", len(o.Payload),
	)
	if slog.Default().Enabled(context.Background(), slog.LevelInfo) {
		fmt.Fprintf(os.Stderr, "catalog: %s\n", h.catalog.String())
	}
	if h.Outs["catalog"] != nil {
		indented, err := json.MarshalIndent(h.catalog, "", "  ")
		if err != nil {
			slog.Error("failed to marshal catalog", "error", err)
		} else {
			_, err = h.Outs["catalog"].Write(indented)
			if err != nil {
				slog.Error("failed to write catalog", "error", err)
			}
			_, err = h.Outs["catalog"].Write([]byte("\n"))
			if err != nil {
				slog.Error("failed to write catalog newline", "error", err)
			}
		}
	}
	return nil
}

func (h *Handler) subscribeAndRead(ctx context.Context, s *moqtransport.Session, namespace []string,
	trackname, mediaType string) (close func() error, err error) {
	rs, err := s.Subscribe(ctx, namespace, trackname)
	if err != nil {
		return nil, err
	}
	track := h.catalog.GetTrackByName(trackname)
	if track == nil {
		return nil, fmt.Errorf("track %s not found", trackname)
	}
	var moov *mp4.MoovBox
	if track.Packaging == "locmaf" {
		if h.cenc != nil && h.cenc.ProtectedMoov != nil && h.cenc.ProtectedMoov[trackname] != nil {
			moov = h.cenc.ProtectedMoov[trackname]
		} else {
			initData, _ := h.catalog.InitDataFor(track)
			init, err := parseCMAFInit(initData)
			if err != nil {
				return nil, fmt.Errorf("failed to parse init data for track %s: %w", trackname, err)
			}
			moov = init.Moov
		}
	}
	go func() {
		locmafState := locmaf.NewState()
		for {
			o, err := rs.ReadObject(ctx)
			if err != nil {
				// A subscription ending is worth saying out loud. draft-18
				// gives the reason a name: PUBLISH_DONE if the publisher
				// finished, and the request's context cause otherwise.
				if done, ok := rs.PublishDone(); ok {
					slog.Info("publisher finished track", "track", trackname,
						"code", done.Code, "reason", done.Reason, "streams", done.StreamCount)
					return
				}
				slog.Info("subscription ended", "track", trackname, "error", err)
				return
			}
			locTsUs, hasLOCTs := locTimestampMicros(o.Properties)
			if o.ObjectID == 0 {
				locmafState = locmaf.NewState()
				attrs := []any{
					"track", trackname,
					"groupID", o.GroupID,
					"subGroupID", o.SubgroupID,
					"payloadLength", len(o.Payload),
				}
				if hasLOCTs {
					attrs = append(attrs, "locTimestampUs", locTsUs)
				}
				slog.Info("group start", attrs...)
			} else {
				attrs := []any{
					"track", trackname,
					"objectID", o.ObjectID,
					"groupID", o.GroupID,
					"subGroupID", o.SubgroupID,
					"payloadLength", len(o.Payload),
				}
				if hasLOCTs {
					attrs = append(attrs, "locTimestampUs", locTsUs)
				}
				slog.Debug("object", attrs...)
			}

			if track.Packaging == "locmaf" {
				o.Payload, err = decompressLocmafObject(o.Payload, moov, locmafState)
				if err != nil {
					slog.Error("failed to decompress locmaf object",
						"track", trackname,
						"groupID", o.GroupID,
						"objectID", o.ObjectID,
						"error", err)
					return
				}
				if o.Payload == nil {
					continue
				}
			}

			if h.cenc != nil {
				o.Payload, err = h.decryptPayload(o.Payload, trackname)
				if err != nil {
					slog.Error("failed to decrypt payload", "error", err)
					return
				}
			}

			// Route through LOC writers if available, otherwise CMAF path
			if lw, ok := h.locWriters[mediaType]; ok {
				err = lw.Write(o.Payload)
				if err != nil {
					slog.Error("failed to write LOC sample", "error", err)
					return
				}
			} else {
				if h.mux != nil {
					err = h.mux.MuxSample(o.Payload, mediaType)
					if err != nil {
						slog.Error("failed to mux sample", "error", err)
						return
					}
				}
				if h.Outs[mediaType] != nil {
					_, err = h.Outs[mediaType].Write(o.Payload)
					if err != nil {
						slog.Error("failed to write sample", "error", err)
						return
					}
				}
			}
		}
	}()
	cleanup := func() error {
		slog.Info("cleanup: closing subscription to track", "namespace", namespace, "trackname", trackname)
		return rs.Close()
	}
	return cleanup, nil
}

func (h *Handler) initLOCWriter(mediaType string, w interface{ Write([]byte) error }) {
	if h.locWriters == nil {
		h.locWriters = make(map[string]interface{ Write([]byte) error })
	}
	h.locWriters[mediaType] = w
}

// decompressLocmafObject expands one LOCMAF Object back to a CMAF
// chunk via the canonical reconstruction (genBoxes + moof + mdat); a
// rawBoxes Object passes through verbatim. The chunk bytes are appended
// to the caller's existing CMAF init segment downstream.
func decompressLocmafObject(payload []byte, moov *mp4.MoovBox,
	state *locmaf.State) ([]byte, error) {
	eff, raw, err := locmaf.Decode(payload, state, moov)
	if err != nil {
		return nil, err
	}
	if raw != nil {
		return append([]byte(nil), raw...), nil
	}
	return locmaf.ReconstructCanonical(moov, eff)
}

func unpackWrite(initData string, w io.Writer) error {
	initBytes, err := base64.StdEncoding.DecodeString(initData)
	if err != nil {
		return err
	}
	_, err = w.Write(initBytes)
	return err
}

func parseCMAFInit(initData string) (*mp4.InitSegment, error) {
	initDataBytes, err := base64.StdEncoding.DecodeString(initData)
	if err != nil {
		return nil, err
	}
	f, err := mp4.DecodeFileSR(bits.NewFixedSliceReader(initDataBytes))
	if err != nil {
		return nil, err
	}
	if f.Init == nil || f.Init.Moov == nil {
		return nil, fmt.Errorf("missing moov in init data")
	}
	return f.Init, nil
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
