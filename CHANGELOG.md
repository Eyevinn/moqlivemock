# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.21.0] - 2027-01-02

mlmpub serves Prometheus metrics, with a Grafana dashboard. mlmrel can sit in front of a
publisher on a public address without letting others publish through it, and passes on groups
that were cut short as resets. The dependency updates fix the advisories that govulncheck
reports for v0.20.1. Pair it with warp-player v0.18.1, as v0.20.1.

### Added

- mlmrel `-upstream-only` takes namespaces only from the `-upstream` publisher, so that a public relay does not
  let any client publish through it.
- systemd service for mlmrel next to mlmpub, on UDP port 4443. `update-certs.sh` restarts it too, and
  `make build-linux` builds it.
- mlmpub serves Prometheus metrics at `/metrics` on the side server (`-sideport`): clients per day, sessions,
  subscriptions, rejected requests and data sent, with a Grafana dashboard in `deployment/grafana/`.

### Changed

- Builds on moqtransport v0.17.1, quic-go v0.66.0 and webtransport-go v0.14.0 (the Eyevinn fork, rebased).
- Bumped `golang.org/x/net` to v0.64.0 and `github.com/beevik/etree` to v1.7.1 (GO-2026-7051, GO-2026-6815/6816/6817).
- mlmpub sets the END_OF_GROUP bit on all media and subtitle subgroups, so a FIN tells that the group is complete.

### Fixed

- mlmpub and mlmrel reset a subgroup that is cut short, instead of ending it with a FIN as if it were complete.
- mlmsub no longer crashes when `-muxout` is used with `-subsname`. Subtitles go to `-subsout` only.
- mlmrel ends subscriptions and fetches of a malformed track with MALFORMED_TRACK instead of INTERNAL_ERROR.
- mlmrel resets a proxied FETCH or fill that the publisher reset, instead of ending it as if it were complete.
  Fixed by moqtransport v0.17.1.

## [0.20.1] - 2026-12-01

mlmpub signals ClearKey (ECCP) with the DASH-IF Clear Key system ID: pair it with
warp-player v0.18.1, as v0.18.0 does not play its ECCP namespaces. CMSF catalogs no
longer signal an empty `certURL`, and mlmsub reads ClearKey entries with either ID.

### Changed

- mlmpub signals ClearKey (ECCP) with the DASH-IF Clear Key system ID `e2719d58-…` instead of the W3C Common
  SystemID `1077efec-…`, which stays in the `pssh` box. Pair it with warp-player v0.18.1, which accepts both IDs.

### Fixed

- mlmpub's CMSF catalogs leave out `certURL` (and `laURL`) for a DRM system that has none, instead of
  signaling an empty `{}` that is not a valid URL object.
- mlmsub accepts both ClearKey system IDs, and finds a track's ClearKey entry by `refID` rather than by position.

## [0.20.0] - 2026-12-01

mlmpub's catalogs follow MSF draft-02 and LOCMAF packaging version 0.4, which a player
has to read: pair it with warp-player v0.18.0, as v0.17.0 rejects them. mlmsub receives
draft-02 catalogs, delta updates and LOC tracks in either stream mapping, and CMSF Opus
now plays in browsers.

### Changed

- MSF and CMSF catalogs follow [MSF draft-02][msf-02] and signal `"version": "draft-02"`.
  A player that accepts only `draft-01` catalogs rejects them.
- mlmsub reads only `draft-02` and `draft-01` catalogs, applies delta updates (with draft-02's `update`), subscribes
  to a track under its own `namespace`, and puts LOC objects back in order for draft-02's `object` stream mapping.
- LOCMAF packaging version 0.4 (locmaf v0.3.0, draft-einarsson-moq-locmaf-02): `locmaf` tracks signal it as
  `"packagingMetadata": "version=0.4"` instead of `locmafVersion`, and carry the `mfhd` sequence number.
- mp4ff v0.64.0.
- mlmsub skips a `locmaf` track of another version, or one without a version, instead of ending the session.

### Fixed

- CMSF catalogs give Opus tracks the codecs string `opus`, not the sample entry type `Opus`, which browsers
  refuse for an MSE SourceBuffer.
- mlmsub decodes each LOCMAF object against the state of its own group, so groups that interleave on arrival
  decode right, and it skips an object it cannot decode instead of ending the track.
- mlmrel caps each subscriber's queue in bytes too (`-queue-mib`, default 16), so large
  objects cannot pile up for a slow subscriber; one that falls further behind skips to the next group.

## [0.19.1] - 2026-11-13

mlmrel caps the memory its group cache holds and no longer loses Objects for a
subscriber accepted just as a group starts. On moqtransport v0.15.2, a publisher can
no longer crash a receiver with one Object header.

### Fixed

- mlmrel caps its cache per track (`-cache-mib`, default 64) and in total
  (`-cache-total-mib`, default 512), so a group that never ends cannot exhaust memory (#172).
- mlmrel forwards everything after its SUBSCRIBE_OK to a new subscriber. One accepted
  just as a group started could miss the rest of the group before.
- A publisher could crash mlmrel, mlmsub or mlmtest with one Object header declaring a huge
  length, and a peer could grow mlmpub's or mlmrel's memory by skipping a Request ID (#173).
  Fixed by moqtransport v0.15.2.

## [0.19.0] - 2026-11-05

mlmpub marks every LOC video object with the Video Frame Marking property. On
moqtransport v0.15.1, every subscription gets a Track Alias of its own, so mlmpub
and mlmrel no longer mix up the Objects of two subscriptions to one track.

### Added

- mlmpub puts the LOC Video Frame Marking property (0x09) on every LOC video
  object, so receivers can find the key frames without parsing the bitstream.

### Changed

- Bumped `golang.org/x/net` v0.62.0, `golang.org/x/crypto` v0.58.0 and
  `golang.org/x/text` v0.43.0 (11 advisories, none reachable from moqlivemock).

### Fixed

- mlmpub and mlmrel gave two subscriptions to one track on a session the same
  Track Alias, so Objects reached the wrong subscription or were lost. Fixed by
  moqtransport v0.15.1.

## [0.18.0] - 2026-11-02

mlmpub, mlmsub, mlmtest and mlmrel speak MOQT draft-22 alongside draft-18, on
moqtransport v0.15.0, and on draft-22 the catalog is joined with a fill. mlmrel
routes requests for a namespace under an announced one, and keeps a namespace
that several publishers announce until the last of them withdraws it.

### Added

- MOQT draft-22 alongside draft-18, on moqtransport v0.15.0. mlmsub and mlmtest
  offer both and pin one with `-draft`/`DRAFT`, which now also takes `draft-22`.
- On draft-22, mlmsub joins the catalog with a fill instead of a joining FETCH;
  mlmpub serves catalog fills and mlmrel serves fills from its cache or upstream.

### Fixed

- mlmrel rejected a SUBSCRIBE or FETCH whose namespace extends an announced one.
  It now routes it to the publisher of the longest announced prefix.
- mlmrel dropped a namespace announced by two publishers when one of them
  withdrew it. The namespace now lasts until its last publisher leaves.
- mlmtest withdraws its namespace before closing a publisher session, so a
  relay that notices a closed session late, such as imquic, does not refuse the
  next test case's announcement.

## [0.17.0] - 2026-10-22

mlmtest, mlmsub and mlmrel now reach relays that route on the path, such as
cdn.moq.dev, over both native QUIC and WebTransport, and a relay that refuses a
session is reported at once with its reason. mlmpub generates media in less than
half the time, and encrypted AV1 tracks leave the right bytes in the clear. The
paint-model subtitle init segments gain a `ttma` box, and mlmsub `-addr` accepts
`moqt://` URLs.

### Changed

- mlmpub generates CMAF and LOCMAF media in less than half the time, with about
  a sixth of the allocations.
- mp4ff v0.60.0. The paint-model `stpc` and `wvtc` sample entries now carry a
  `ttma` box with a 5 s maximum period of activation.

### Fixed

- Encrypted AV1 tracks left the wrong bytes in the clear. Each MoQ group is now
  encrypted as one sequence, and av1C holds the keyframes' sequence header.
- mlmsub and mlmrel could not open a WebTransport session to any public relay
  (moq-rs, cdn.moq.dev, Cloudflare, moxygen) because the client sent the draft-15
  `webtransport-h3` token; they now send the legacy token those relays accept.
  The webtransport-go fork is rebased onto upstream v0.13.0.
- mlmpub kept a subscriber's session after its connection closed, and mlmtest
  reported a relay that refused the session as a timeout. moqtransport v0.14.1.
- mlmtest, mlmsub `-addr` and mlmrel `-upstream` now send a `moqt://` URL's path
  and authority in SETUP, which cdn.moq.dev requires; mlmsub accepts `moqt://`
  URLs, and mlmtest uses WebTransport for `https://` ones.

## [0.16.1] - 2026-09-30

Safari has not been able to play from mlmpub since v0.13.0: the WebTransport
server did not advertise the stream and data limits that Safari enforces, so
the player stalled before the MoQ SETUP. Nothing else changed, so this is a
straight upgrade from v0.16.0.

### Fixed

- Safari could open no WebTransport stream to mlmpub or mlmrel, so MOQ Player
  stalled before the MoQ SETUP. The server now advertises its stream and data
  limits.

## [0.16.0] - 2026-09-29

Subtitles reach the player with the latency of the picture they belong to, and
over raw QUIC the catalog, audio and subtitles go ahead of video when the link
is short. A subtitle group now holds one object per video object rather than
one per second, and each subtitle format has its own altGroup. Go 1.26 is now
required.

### Added

- Experimental paint-model subtitle tracks `subs_stpc_{lang}` and
  `subs_wvtc_{lang}` (`-subsstpc`, `-subswvtc`, `-subsstpcbody`), off by default.
- A `_locmaf` variant and a measured catalog `bitrate` for every subtitle track.

### Changed

- mlmpub and mlmrel schedule raw-QUIC streams by publisher priority: catalog 0,
  audio and subtitles 64, video 128 (all were 128).
- quic-go v0.62.0 and moqtransport v0.14.0, for stream priorities. Go 1.26 is
  now required, also in the mlmrel and mlmtest images.
- mp4ff v0.57.0.
- Subtitle groups carry one CMAF chunk per video object, each sent when its
  interval ends, instead of one object per second. Each format has its own
  altGroup.
- `-version` shows the version Go embeds from the git tag and commit, also in
  the Docker images; `internal/version.go` and the Makefile `-ldflags` are gone.

### Fixed

- `make build` skipped a program whose name matched a stray binary in the
  repository root: the program targets were not phony.

## [0.15.1] - 2026-09-21

A loop-duration overflow kept assets longer than about 50s from loading at all,
and mislooped the audio of some that did load. Nothing else changed, so this is
a straight upgrade from v0.15.0.

### Fixed

- Assets longer than about 50s were rejected with "not compatible with loop
  duration", or looped their audio far too early. `setLoopDuration` compared
  `Duration * 1000` with `loopDurMS * TimeScale` in uint32, and both products
  leave that range early: at 47.7s for a 90kHz video track and at 89.5s for a
  48kHz audio track. A wrapped video product mismatched and failed the load; a
  wrapped audio product still compared as long enough, but set a `LoopDur` of
  about 51s on a 230s asset, so the audio restarted 4.5 times per video loop.
  The arithmetic is in uint64 now, and the altGroup index no longer poses as a
  MoQ group in the code or in the error messages ([#143][issue-143]).

## [0.15.0] - 2026-09-16

Track Namespaces are tuples, and namespace discovery is something a peer asks
for rather than something it is told. Both are wire changes, and both are
breaking.

A namespace is an ordered set of fields ([draft-ietf-moq-transport-18][moqt-d18]
Section 2.4.1) matched a field at a time, so the old single field `cmsf/clear`
never matched the prefix `("cmsf")`. The content namespaces are now
`("mlm", "cmsf", "clear")` and friends, with `-nsprefix` naming the leading
publisher field so one SUBSCRIBE_NAMESPACE covers a whole publisher on a shared
relay. `("moq-test", "interop")` keeps no prefix -- the interop runner addresses
it by that exact tuple.

mlmpub no longer announces anything unprompted; it answers SUBSCRIBE_NAMESPACE.
mlmrel announces only to peers that asked and asks its own upstream, which is
what lets a relay sit in front of another relay at all. A subscriber that only
listens now sees nothing until it asks -- which fails quietly, like the
draft-18 change before it.

### Added

- **mlmrel**, a MoQ Transport relay. It accepts publisher and subscriber
  sessions over raw QUIC and WebTransport on one port, takes any announced
  namespace, deregisters it on withdrawal or session end, and answers a
  SUBSCRIBE for an unknown namespace with a prompt REQUEST_ERROR. A SUBSCRIBE
  for an announced namespace is forwarded to the announcing session and its
  objects relayed with group/subgroup/object IDs, priorities, statuses,
  object properties and the END_OF_GROUP bit preserved. Subgroups end
  downstream exactly as they ended upstream -- a FIN as a FIN, a reset as a
  reset -- via moqtransport v0.12.0's SubgroupEndEvents. SUBSCRIBE_OK
  metadata, rejections, PUBLISH_DONE and unsubscribes propagate in both
  directions. `-upstream` dials a
  publisher (mlmpub) so the relay can sit between mlmpub and mlmsub. A
  SUBSCRIBE for a namespace nobody has announced is held for the
  subscriber's RENDEZVOUS_TIMEOUT, capped by `-max-rendezvous`, and answered
  DOES_NOT_EXIST at once without one, as draft-18 Section 10.2.6 asks. All
  six moq-interop-runner relay test cases pass.

  One upstream subscription per (namespace, track) is fanned out to any
  number of subscribers through a cache of recent groups (`-cache-groups`),
  which also gives a late joiner a group-aligned start; a subscriber that
  cannot keep up has its open subgroups reset and skips ahead at a group
  boundary instead of stalling the upstream read loop (`-queue`), and the
  upstream subscription is dropped a linger (`-linger`) after the last
  subscriber leaves. FETCHes are served from the cache when it fully covers
  the range -- recent media groups become fetchable through the relay even
  though mlmpub serves only the catalog via FETCH -- and proxied upstream
  otherwise, so mlmsub's default joining-FETCH catalog flow works unchanged
  behind the relay. SUBSCRIBE_NAMESPACE is answered with replay and live
  updates, and is the only way a peer is told about a namespace.
  New package `internal/relay`.
- `-qlog-events` on mlmpub, mlmsub and mlmrel. qlog has no levels -- every
  event is written unconditionally -- so verbosity control means selecting
  event classes: `all` (the default, unchanged behavior) or a comma-separated
  subset of `control`, `datagram`, `fetch`, `object`, `stream`. Selecting
  `control,stream` reduces a media session's qlog from a record per object to
  the control-plane story. Implemented as a pre-serialization event filter:
  moqtransport v0.12.0's `Session.Qlogger` is an interface, so
  `internal/qlogfilter` wraps the logger and drops unselected events before
  any JSON exists, and the pub, sub and relay handlers take the predicate as
  a `QlogFilter` field.
- `-loglevel` on mlmpub, matching mlmsub and mlmrel.
- `Dockerfile.mlmrel` and `entrypoint-relay.sh`: an mlmrel image for the
  moq-interop-runner's relay role, following its conventions (`MOQT_ROLE`,
  `MOQT_PORT`, `MOQT_CERT`, `MOQT_KEY`, `MOQT_MLOG_DIR`; non-root, `ss`-based
  health check), published by CI as `ghcr.io/eyevinn/mlmrel` like mlmtest.
  The qlog goes into the mlog directory when the container can write there,
  and to stderr otherwise.

### Fixed

- mlmrel: an upstream that went away was never noticed, so the relay never
  redialled it. A session's context is not cancelled when the connection dies
  under it -- moqtransport's accept loops see the error and return -- so
  `relay.Handle` now watches the connection as well, and `runUpstream` gets
  its session back to redial. Every downstream session is released the same
  way, instead of a vanished peer staying registered forever.
- mlmrel: `-upstream` now keeps the connection alive (10s keepalive). A
  relay's upstream carries no traffic while nobody is subscribed, and the
  connection died at the peer's 30s idle timeout, taking every upstream
  announcement with it; the relay then sat with an empty namespace table.
- mlmrel: a SUBSCRIBE the relay cannot accept -- one carrying a filter type
  draft-18 does not define, as moxygen's `LargestGroup` (250) is -- is now
  answered with REQUEST_ERROR NOT_SUPPORTED instead of being left open until
  the subscriber gives up.
- mlmrel: `-upstream-timeout` (default 5s) bounds the wait for the upstream's
  answer to a forwarded SUBSCRIBE or proxied FETCH; when it expires the
  downstream request is rejected with TIMEOUT. Without it a publisher that
  never answers -- imquic's test client in the subscribe-before-announce
  case is one -- left the subscriber hanging for as long as it cared to wait.
- mlmrel: a subscriber whose attach raced the end of its track -- the
  upstream finishing between the subscription resolving the shared track and
  registering with it -- joined a dead track and never received PUBLISH_DONE,
  leaving the downstream subscription accepted but silent. The track's end is
  now recorded under the same lock as registration, so a late attacher serves
  its backlog and closes with the recorded end.
- `internal/testconn`: the in-memory `moqtransport.Connection` pair from the
  integration tests, promoted to a package so relay tests (and future ones)
  can share it.

### Changed

- **Namespaces are discovered by asking, not by being told.** mlmpub opened a
  PUBLISH_NAMESPACE toward every session that connected, and mlmrel re-announced
  every namespace it knew to every session it had. Section 6.1 makes
  SUBSCRIBE_NAMESPACE the in-band discovery mechanism and Section 8.4 obliges a
  relay to forward PUBLISH_NAMESPACE only to *matching* subscribers -- ones that
  asked. Announcing to everyone cost a bidirectional stream per session and
  namespace, plus an answer from each peer, for something none of them
  requested, and it made a subscriber's namespace filter meaningless.

  mlmpub now answers SUBSCRIBE_NAMESPACE with the namespaces matching the
  requested prefix and pushes nothing. mlmrel announces only to its namespace
  subscribers, and asks its own upstream (`HandleUpstream`) instead of waiting
  to be told -- without which a conformant upstream, one that answers only what
  it is asked, left the relay with an empty table and nothing to route, so
  relay-behind-relay could not work. mlmsub's `-discover` asks too, falling
  back to listening when the peer answers NOT_SUPPORTED.

  A namespace learned from a namespace subscription is withdrawn by
  NAMESPACE_DONE rather than by a PUBLISH_NAMESPACE request, so an
  announcement's `request` may now be nil.

  This is a breaking change for any subscriber that only listens: it will see
  no namespaces until it sends SUBSCRIBE_NAMESPACE.
- **Namespaces are real tuples, under an `mlm` publisher prefix.** mlmpub
  announced `cmsf/clear` as a single namespace field containing a slash.
  Section 2.4.1 of draft-18 makes a Track Namespace an ordered set of fields
  and Section 8.4 matches it one field at a time, so that one field never
  matched the prefix `("cmsf")` -- a relay or namespace subscriber could only
  ask for the whole string or for everything. The namespaces are now
  `("mlm", "cmsf", "clear")` and friends, and `-nsprefix` (default `mlm`)
  sets the leading field so a subscriber behind a relay carrying many
  publishers can ask for one publisher with a single SUBSCRIBE_NAMESPACE, and
  two mlmpub instances on one relay can be told apart. The interop namespace
  `("moq-test", "interop")` is deliberately never prefixed: moq-interop-runner
  addresses it by that exact tuple.

  `internal.NamespaceTuple` / `NamespaceString` are the one mapping between
  the slash-joined string form -- what MSF puts in a catalog's `namespace`
  member, what `-namespace` takes, what logs show -- and the wire tuple. A
  CMSF catalog names each track's namespace as a string, and that string is
  now built from the tuple actually announced, prefix included, so the two
  cannot drift.

  This is a breaking change on the wire: mlmsub's `-namespace` default is now
  `mlm/cmsf/clear` and splits on `/` rather than whitespace, and a subscriber
  asking for `cmsf/clear` as one field no longer matches.
- **moqtransport v0.13.0** ("RENDEZVOUS_TIMEOUT on SUBSCRIBE"): exposes the
  subscriber's RENDEZVOUS_TIMEOUT, which mlmrel now honors instead of holding
  every SUBSCRIBE for an unannounced namespace for a fixed time.
- **moqtransport v0.12.0** ("receive-side fixes for relays"). The bump lets
  mlmrel forward the real end of every subgroup instead of inferring ends
  from group numbering, closes two fast-end delivery races the relay tests
  had to pace around (their paced-publisher workaround is gone -- the abrupt
  publisher is now the standing regression test), and guarantees that
  objects on data streams overtaken by PUBLISH_DONE reach the subscriber.
- The dual raw-QUIC/WebTransport listener and the server TLS-config setup
  moved from `cmd/mlmpub` into `internal` (`RunMoQServer`, `ServerTLSConfig`)
  so `mlmpub` and `mlmrel` share them. The WebTransport endpoint now hangs on
  a dedicated `http.ServeMux` instead of `http.DefaultServeMux`.

## [0.14.0] - 2026-08-31

MoQ Transport draft-18, and drafts 14 and 16 are gone. From draft-17 the ALPN
is the whole of version negotiation, so this release talks to draft-18 peers
and to nothing else -- `v0.13.x` remains the line for draft-14/16. The LOC
Timestamp Object Property also moves to `0x10` to follow
[draft-ietf-moq-loc-04][loc-04].

Both changes are wire changes, and both fail quietly rather than loudly: a
draft-16 peer cannot complete the ALPN handshake at all, and a peer on an older
LOC draft simply finds no timestamp where it expects one.

### Changed

- **Migrated to MoQ Transport draft-18** (`moqtransport` v0.11.1). Drafts 14 and
  16 are no longer supported: from draft-17 the ALPN is the whole of version
  negotiation, so `mlmsub`/`mlmtest` offer `moqt-18` only and `-draft` accepts
  18. Sessions take a context and typed request handlers, announcements are
  streams whose closing replaces UNANNOUNCE, and a publisher now sees a
  subscriber leave -- publish loops end on the subscription's context rather
  than the session's. `InitialMaxRequestID` is gone with MAX_REQUEST_ID.
- **The LOC Timestamp Object Property moves from `0x06` to `0x10`**, per
  [draft-ietf-moq-loc-04][loc-04]. `0x06` became unusable under draft-18: MOQT's
  Properties registry allocates it to SUBGROUP_DELIVERY_TIMEOUT, which is Track
  scope only, so a `0x06` Object Property makes the track malformed and the
  subscription is refused. draft-16 had no scope rule for extension headers, so
  the collision was silently tolerated until the new parser enforced it.
  The codepoint moved twice on the way: draft-03 assigned `0x0A` and draft-04
  reassigned it to `0x10` as the registry table settled. `0x0A` was briefly on
  `main` and in no release, so only a build from that window speaks it.
- The ALPN lists are no longer hard-coded -- `moqtransport.SupportedALPNs` is the
  single source, and `mlmtest`'s table runs over it rather than a literal list.
- moq-mi header construction moves in from `moqtransport` to `internal/moqmi`.
  It builds H.264 and AAC metadata properties, which is one application's
  packaging rather than anything a transport should know about.

### Fixed

- **qlog no longer writes whole Object payloads** (`moqtransport` v0.11.1).
  They are capped at 20 bytes, with `object_payload_length` still reporting the
  true size, which shrinks a publisher's qlog by roughly 25x.
- `mlmpub -h` now describes the qlog accurately: always written, cannot be
  turned off, and which flag names the file.
- The joining-fetch catalog path drains the whole response. The old code read a
  single object because `moqtransport` had no fetch-complete signal to stop on;
  `ErrFetchComplete` is that signal, so deltas after object 0 are no longer
  dropped.
- `-qlog` selects the file it names. Both commands opened the default file
  regardless, so `-qlog somewhere.json` wrote to `mlmpub.log`/`mlmsub.log`
  instead. A file that cannot be opened is now an error rather than a nil
  writer.

## [0.13.0] - 2026-08-06

AV1 video and in-band CTA-608 captions. AV1 (`av01`) is served across the CMSF
namespaces and LOC, encrypted variants included, and `mlmpub -cc608` injects
CC1 captions into the video elementary stream itself for all three codecs, in
every packaging, riding inside the ciphertext where the namespace is encrypted.
`-cc608mode` selects the presentation style — paint-on by default, so a
caption is displayed over the second it names without any group depending on
its neighbours.

### Added

- **AV1 (`av01`) support.** `mlmpub` now serves AV1 video tracks in the CMSF
  namespaces (both CMAF and LOCMAF variants) and the LOC `msf/clear` namespace,
  including ClearKey/ECCP (`cenc`/`cbcs`) and commercial DRM protected variants.
  The decoder configuration is read from the `av1C` box via `mp4ff` (the new
  `AV1Data` codec type); for LOC the `av01` codec string is kept as-is (no
  `avc3`/`hev1`-style rewrite) because the sequence header OBU travels in the
  keyframe temporal units.
- AV1 test assets at 400/600/900 kbps in `assets/test10s`, generated by
  `utils/contentgen` with SVT-AV1 in low-delay CBR mode (I/P only, no
  reordering) so they match the AVC/HEVC structure.
- A `Codec:` overlay line (now the first overlay line) burned into all generated
  test video by `utils/contentgen`, selectable via its `-codecs h264,h265,av1`
  flag.
- **In-band CTA-608 captions**, via a new `mlmpub -cc608` flag (default off).
  One self-contained pop-on CC1 caption per MoQ group carries the UTC clock on
  row 13 and the group number on row 14, generated with
  [`Eyevinn/go-608`](https://github.com/Eyevinn/go-608). All three video codecs
  are covered — AVC and HEVC in an SEI NAL unit before the first VCL NALU, AV1
  in a `metadata_itu_t_t35` OBU before the first frame OBU — in every packaging
  (CMAF, LOCMAF, LOC and moq-mi, whose video is AVC-only) and in the encrypted
  namespaces, where the captions are spliced in before encryption and so ride
  inside the ciphertext.
  When the flag is set, the MSF/CMSF catalogs advertise the captions on each
  video track with an `accessibility` descriptor
  (`urn:scte:dash:cc:cea-608:2015`, `CC1=eng`); catalogless `moq-mi` signals
  nothing and is in-band only.
- **`mlmpub -cc608mode paint-on|pop-on|roll-up2|roll-up3|roll-up4`** (default
  `paint-on`, and bare `roll-up` means `roll-up2`) selects how an in-band CTA-608
  caption reaches the screen, covering all three CTA-608 presentation styles.
  Measured at 25 fps in a 25-frame group:
  - `paint-on` clears the screen on the group's first frame and then grows the
    caption two characters per frame, so it is displayed over the second it names:
    the first characters land on frame 4 and the caption is complete on frame 17.
  - `roll-up2/3/4` type onto the base row the same way but scroll the window up
    before each line, finishing two frames later (frames 5 and 19) — the cost of
    the extra carriage return per line. The digit is the window size. Because a
    group holds one cue and the window is reset per group, the three sizes differ
    in the RU2/RU3/RU4 mode code on the wire but display identically, which is
    what makes them useful for exercising a decoder.
  - `pop-on` builds the caption invisibly and flips it on whole, on frame 18,
    leaving the caption reading `GRP n` on screen mostly during group *n+1*.

  Every mode keeps each group independent — a group's whole caption comes from
  that group's samples alone — which is why paint-on is the default and why
  neither of go-608's cross-unit options is used: `WithFlipAtCueStart` would put a
  pop-on group's build in its predecessor, and `WithRollUpCarry` would leave a
  roll-up group's upper rows holding its predecessor's lines ([#118][issue-118]).

### Changed

- Bumped `github.com/Eyevinn/moqtransport` to v0.10.0. A dependency release with
  no library API change: `quicmoq` and `webtransportmoq` are untouched, and it
  carries the same webtransport-go and quic-go versions moqlivemock had already
  moved to.
- Bumped the `github.com/Eyevinn/webtransport-go` fork to v0.12.0 and
  `github.com/quic-go/quic-go` to v0.61.0. v0.12.0 renames
  `webtransport.Dialer` to `webtransport.Transport`, and
  draft-ietf-webtrans-http3-16 now requires the QUIC RESET_STREAM_AT extension,
  so listeners set `EnableStreamResetPartialDelivery`.
- Bumped `github.com/Eyevinn/mp4ff` to v0.55.0 for the AV1 API
  (`SequenceHeader`, `SetAV1Descriptor`, the AV1 CENC binding, and the
  CTA-608 metadata-OBU helpers).
- Bumped `github.com/Eyevinn/go-608` to v0.9.0 for AV1 CTA-608 carriage and its
  now-exported sample splice, which replaces moqlivemock's local copy. v0.8.0
  makes a unit's number and start time independent inputs
  (`generate.BuildUnitCues` takes a `generate.Unit`), so the caption content
  function now reads the group number from `Unit.Nr` instead of deriving it from
  the cue timestamp. Neither v0.9.0 change reaches moqlivemock: its captions come
  from the package's own `cc608.DefaultContent`, not go-608's default `Config`
  whose UTC line shortened to time-of-day, and the stricter `generate.NumCues`
  still yields one cue for a one-second MoQ group at every broadcast rate. v0.9.0
  additionally offers paint-on and roll-up caption generation, both now reachable
  through `-cc608mode` (see above).
- Regenerated the AVC and HEVC `assets/test10s` tracks so they also carry the
  new codec overlay line.
- Bumped `golang.org/x/text` to v0.39.0, which resolves GO-2026-5970, and
  `golang.org/x/crypto` to v0.52.0.

### Fixed

- `mlmpub`'s `/clearkey` license endpoint served the requested KID back as the
  content key, ignoring `-cenckey`. Any run that set `-cenckey` therefore
  published content encrypted with the real key while handing players the KID,
  so EME decrypted with the wrong key and the decoder failed on the first
  packet. It now serves the configured content key, base64url-encoded per the
  EME ClearKey request format, and answers 404 for a KID it has no key for
  instead of echoing it ([#122][issue-122]).
- Catalog track order within a group is now ranked by codec — video AVC, then
  HEVC, then AV1; audio AAC, then Opus, then AC-3 — instead of by the raw codec
  string, with an unrecognised codec sorting last rather than displacing a known
  one. Bitrate-ascending order within a codec is unchanged. Both lists were
  sorted on the full string, so the first entry of each was an accident of the
  alphabet: `av01` sorts before `avc1`, and audio was ordered on bitrate alone.
  That matters because receivers default to the first track of a type, and both
  accidental defaults were the narrowest choice — AV1 carries CTA-608 in a
  metadata OBU rather than an SEI NAL unit, so a receiver that reads captions
  from SEI plays the rendition but can never caption it, and AC-3 is decoded by
  neither Firefox nor a WebCodecs pipeline.

## [0.12.0] - 2026-07-06

Catalog retrieval now uses a relative joining FETCH, aligned to the live edge.
LOCMAF packaging also advanced to v0.3 and moved to the external
`Eyevinn/locmaf` module.

### Added

- `mlmsub -catalog-mode` flag selecting how the catalog is retrieved:
  `joining` (default), `subscribe` (legacy), or `fetch` (legacy standalone). The
  default fetches the MSF/CMSF catalog via SUBSCRIBE plus a relative joining
  FETCH (offset 0) per [draft-ietf-moq-msf-01][msf-01] §5, so the client gets the
  latest catalog group in a single round-trip.
- Publisher-side joining FETCH resolution: the catalog object is served from a
  FETCH when the requested range covers `{0,0}`.

### Changed

- Bumped `github.com/Eyevinn/moqtransport` to v0.9.0, which adds the
  publisher-side joining FETCH support this feature depends on.
- Bumped `github.com/quic-go/webtransport-go` to the Eyevinn v0.11.0 fork and
  `github.com/quic-go/quic-go` to v0.60.0; the fork sends/accepts the legacy
  `WEBTRANSPORT_MAX_SESSIONS` codepoint and emits the full WebTransport SETTINGS
  bundle itself, so the manual workarounds in `mlmpub`/`mlmsub` are removed.
- **LOCMAF** packaging advanced to **v0.3** and moved out of this repository:
  encode/decode now comes from the reusable
  [`github.com/Eyevinn/locmaf`](https://github.com/Eyevinn/locmaf) module
  (v0.1.1, tracking the published `draft-einarsson-moq-locmaf-01`) — element
  types with `genBox`/`rawBoxes`, MOQT vi64 varints, full
  32-bit sample flags, derived-only delta BMDT, and canonical
  `senc`/`saiz`/`saio` reconstruction. The catalog advertises `locmafVersion`
  from `locmaf.Version`; `mlmpub` uses `locmaf.EncodeCanonical` and `mlmsub`
  uses `locmaf.Decode` + `locmaf.ReconstructCanonical`.
- Bumped `github.com/Eyevinn/mp4ff` to the master pin (CMAF-conformant CENC
  `senc` alignment).

### Removed

- The in-tree `internal/locmafv02` codec and the `cmd/locmaf` test-asset /
  round-trip tool. Both now live in the
  [`github.com/Eyevinn/locmaf`](https://github.com/Eyevinn/locmaf) module; LOCMAF
  v0.2 remains reachable at the `locmaf-v0.2` tag. Moving the codec out
  significantly lowers this repository's own test coverage, since the codec's
  extensive unit and golden-vector tests now live with it.

## [0.11.1] - 2026-06-08

Interop robustness: the test client can no longer hang during MoQ SETUP, and the
WebTransport client no longer silently downgrades to draft-14.

### Fixed

- `mlmtest` interop client no longer hangs when a relay completes the QUIC/ALPN
  handshake but never finishes the MoQ SETUP exchange (observed against
  moq-rs-draft-16). Each test case's deadline now bounds setup via
  `Session.RunContext`, so a stuck peer fails the test cleanly instead of
  blocking indefinitely ([moq-interop-runner#70][interop-70])

### Changed

- `mlmsub` no longer silently downgrades to draft-14 over WebTransport: when the
  peer omits the `WT-Protocol` response header and only draft-16+ subprotocols
  were offered, the session refuses to fall back to in-band draft-14 negotiation
  (via `Session.Protocols`) rather than mis-negotiating ([moxygen#173][moxygen-173])
- Bumped `github.com/Eyevinn/moqtransport` to v0.8.2, which provides
  `Session.RunContext` and `Session.Protocols` and pulls `golang.org/x/net`
  v0.55.0 transitively

## [0.11.0] - 2026-06-04

MSF/CMSF catalogs migrated to draft-01, with CMAF and LOCMAF unified into a
single catalog (LOCMAF v0.2 only).

### Changed

- Migrated MSF/CMSF catalogs to [draft-ietf-moq-msf-01][msf-01]: initialization
  data is moved off the track into a shared catalog-level `initDataList`
  referenced by `initRef`, the catalog `version` is now a JSON string, and
  delta catalog updates use the `deltaUpdate` operation-array form
- Catalog `version` now signals `"draft-01"` per draft-ietf-moq-msf-01 §5.1.1,
  which recommends the `"draft-XX"` convention for IETF Internet-Draft releases
- The `cmsf/*` namespaces now carry a single unified catalog that lists each
  rendition in both CMAF and LOCMAF packaging as alternates in the same
  `altGroup`. Because LOCMAF v0.2 init data is the raw CMAF init segment, both
  variants share one `initDataList` entry via `initRef`

### Removed

- LOCMAF v0.1 removed entirely: the codec library, the `cmd/locmaf` reference
  tooling, and the v0.1 publish/subscribe paths. The packaging string
  `"locmaf"` now unambiguously means v0.2
- The separate `locmaf/*` namespaces are retired, folded into the unified
  `cmsf/*` catalogs

## [0.10.0] - 2026-06-02

LOCMAF v0.2 wire codec aligned with the IETF draft, running side-by-side
with v0.1.

### Added

- LOCMAF v0.2 wire codec (`internal/locmafv02`): a renumbered, independent
  implementation of the LOCMAF packaging specified by the IETF draft
  [draft-einarsson-moq-locmaf](https://datatracker.ietf.org/doc/draft-einarsson-moq-locmaf/).
  Runs side-by-side with the v0.1 codec. The v0.2 catalog ships a raw,
  uncompressed CMAF Header (no `moov` compression); only the `moof` is
  encoded as LOCMAF full/delta property blocks. Wire-format `locmafVersion`
  is `"0.2"`. `prft`, `styp`, and `emsg` field carriage are not yet
  emitted by mlmpub, but those are additive (new reserved field IDs) and
  land under the same `"0.2"` version
- LOCMAF v0.2 namespaces in mlmpub: `locmaf-v0.2/clear` (always),
  `locmaf-v0.2/drm-{scheme}` and `locmaf-v0.2/eccp-{scheme}`. Catalog
  `Track.Packaging` stays `"locmaf"` for both v0.1 and v0.2; `locmafVersion`
  is the discriminator
- LOCMAF v0.2 subscriber support in mlmsub: dispatches on `locmafVersion`
  (empty/`"0.1"` → v0.1 codec, `"0.2"` → v0.2 codec) and decodes full
  and delta moofs back into standard CMAF fragments for the mux/video/audio
  outputs. Includes ECCP (ClearKey) decrypt support via the `senc`/`saio`/
  `saiz` round-trip
- `run_mlmpub_fingerprint.sh`: convenience script that runs mlmpub with the
  in-memory ECDSA fingerprint certificate and ClearKey/ECCP encryption for
  browser testing

### Changed

- Bumped `golang.org/x/net` to v0.55.0 (GO-2026-5026)

## [0.9.0] - 2026-05-17

LOCMAF (Low Overhead CMAF) packaging support and audio loop drift fixes.

### Added

- LOCMAF (Low Overhead CMAF) packaging: a LOC-inspired variant of CMAF that
  encodes only the non-derivable `moof`/`moov` fields as MoQT key-value pairs
  using QUIC varints. The first object of every group is a LOCMAF *full* moof
  (carries every required field); subsequent objects in the group are LOCMAF
  *delta* moofs that only carry the fields that changed since the previous
  moof. Signed fields (composition time offsets, delta differences) use
  zigzag-encoded varints. The catalog `initData` field is the LOCMAF-encoded
  `moov`, so subscribers reconstruct a valid CMAF init segment by decoding
  the LOCMAF fields and merging them into an empty CMAF template
- LOCMAF namespaces in mlmpub: `locmaf/clear` (always), `locmaf/drm-{scheme}`
  (when `-drmpath` is set) and `locmaf/eccp-{scheme}` (when `-kid`/`-iv` are
  set). LOCMAF carries all information needed to reconstruct a valid CMAF
  file and therefore supports both commercial DRM (CPIX) and ClearKey/ECCP
- LOCMAF subscriber support in mlmsub: decodes full and delta moofs against
  the LOCMAF-encoded `moov` from the catalog and rewrites a standard CMAF
  fragment for the mux/video/audio outputs
- `cmd/locmaf` test asset generator: writes a CMAF init segment, the
  matching LOCMAF init, and two LOCMAF objects (full moof + delta moof) so
  other LOCMAF implementations can test against a reference asset. Output is
  encrypted (cbcs) to exercise the encrypted-field path. Input and output
  paths are configurable via `-input` / `-out`
- `cmd/locmaf roundtrip` subcommand: encodes a fragmented MP4 through the
  LOCMAF encoder/decoder, verifies sample-level fidelity (mdat byte-equal
  and matching size / duration / effective flags / composition-time offset
  / decode time per ISO 14496-12 §8.8.8.2), and prints wire-overhead
  statistics for the init segment and per-moof. Useful for validating
  LOCMAF compression and fidelity against arbitrary fMP4 inputs
- `MoofDeltaCompressor` / `MoofDeltaDecompressor` types in `internal` that
  maintain the per-track previous-moof state used to encode and decode
  LOCMAF delta moofs
- `locmafVersion` string field on CMSF catalog `Track` entries when
  `packaging == "locmaf"`, currently `"0.1"`. Lets receivers detect that
  the encoder is ahead and fall back to a non-LOCMAF packaging rather
  than silently mis-decoding a behaviourally-changed field. Tracked by
  the `internal.LocmafVersion` constant. See `docs/LOCMAF.md` for the
  rationale and the planned stabilisation path

### Fixed

- CENC IV reuse across CMAF fragments: track per-`ContentTrack` running IV
  and chain it through successive `GenCMAFChunk` calls using mp4ff's new
  `EncryptFragment` return value (mp4ff #499)
- Audio 10s loop sources regenerated with uniform per-sample durations
  (AAC 469x1024, Opus 500x960, AC-3 313x1536), no trailing short sample,
  no `elst`, `baseMediaDecodeTime` starting at 0. `GenCMAFChunk` now
  emits `orig.Dur` instead of `t.SampleDur` so a future non-uniform
  source cannot silently produce sub-frame timing slop at the loop wrap.
  Codec cycle periods average exactly 10s wall-clock (AAC 4-loop/40s,
  Opus 1-loop/10s, AC-3 2-loop/20s); `CalcSample`'s snap-logic produces
  a drift-free `[469,469,469,468]`-style pattern with
  `1875 * 1024 == 40 * TimeScale` exactly. New `utils/contentgen/trimaudio`
  post-processor strips whole-frame encoder priming, drops the trailing
  short sample, trims to the codec's target frame count, removes the
  `elst`, and re-anchors tfdts at 0

### Changed

- Bumped mp4ff to v0.52.0 (new `EncryptFragment` signature returning the
  next IV so callers can avoid IV reuse on cenc)

## [0.8.0] - 2026-05-05

### Added

- `-discover` flag in mlmsub to list announced namespaces on a relay and exit
- `-accept-any` flag in mlmsub to accept any announced namespace (for connecting to external relays)
- `-catalog-track` flag in mlmsub to configure catalog track name (e.g. `catalog.json` for moq-dev hang format)
- Multi-element namespace support in mlmsub `-namespace` flag (space-separated, e.g. `"demo bbb"`)
- Raw catalog payload logging on parse failure for debugging non-CMSF catalog formats
- LOC namespace `msf/clear` in mlmpub: MSF catalog with `packaging=loc` per
  [draft-mzanaty-moq-loc][loc], publishing AVC video (length-prefixed NALUs,
  SPS/PPS prepended to IDR frames) and AAC/Opus audio as raw codec bitstream.
  Each LOC object carries a `Timestamp` (ID 0x06) extension header in
  microseconds since the Unix epoch
- LOC subscriber support in mlmsub: reframes AVC (length-prefixed NALUs →
  AnnexB) and AAC (raw frames → ADTS) for direct playback with ffplay.
  Only AAC-LC (`mp4a.40.2`) is supported
- moq-mi namespace `moq-mi/clear` in mlmpub: catalogless publishing per
  [draft-cenzano-moq-media-interop][moq-mi] with fixed track names
  `video0` (AVC) and `audio0` (AAC-LC preferred, Opus fallback). Each object
  carries moqmi extension headers with codec metadata and (for video) the
  AVCDecoderConfigurationRecord on the first object of each GOP
- moq-mi subscriber support in mlmsub: subscribes to fixed track names,
  parses moqmi extension headers, logs per-object metadata, and writes raw
  payloads through unchanged
- HEVC support for LOC packaging (`msf/clear` namespace) with `hev1.*`
  codec prefix per draft-ietf-moq-loc-02 §2.1.1; in-band VPS+SPS+PPS are
  length-prefixed and prepended to every IRAP frame via
  `HEVCData.GenLOCVideoConfig`
- Accurate per-packaging catalog bitrate that reflects actual wire
  footprint, differentiating clear CMAF, encrypted CMAF (cenc/cbcs), and
  LOC. `calcCmafBitrate` measures real chunk size via `GenCMAFChunk` for
  the track's batch / encryption / subsample configuration; `calcLOCBitrate`
  accounts for VPS/SPS/PPS prepended to IRAP frames and the LOC Timestamp
  extension. Both add a per-object MoQ wire-overhead constant
  (`cmafObjectOverheadBytes = 8`) modelling ObjectID, payload-length,
  extension-count and status varints per draft-ietf-moq-transport-16
- `CalcSample` exported on `ContentTrack` (previously unexported)
- `GenAVCDecoderConfigurationRecord` and `GenLOCVideoConfig` on `AVCData`
- `GenLOCVideoConfig` on `HEVCData`
- `SampleRate` / `ChannelConfig` accessors on `AACData` and `OpusData`
- Unit tests covering LOC/moq-mi writers, namespace detection, moqmi track
  map building, LOC catalog generation (AVC + HEVC), AVC/AAC/Opus metadata
  helpers, and per-packaging bitrate accuracy

### Changed

- Bumped moqtransport to v0.8.1 (moqmi extension header helpers)
- LOC AAC writer now uses `mp4ff/aac.NewADTSHeader` instead of a local
  implementation
- `GenCMAFChunk` enables mp4ff `OptimizeTrun`, promoting constant
  per-sample fields (duration, flags) into `tfhd` defaults so the `trun`
  only carries what actually varies. Per-sample audio overhead drops from
  16 B to 4 B (the variable `sample-size`); CBR codecs with constant
  sample size can drop to 0 B
- Default `-audiobatch` reduced from 2 to 1 so CMAF audio chunking matches
  LOC (one frame per object), making per-packaging wire-cost differences
  directly comparable (e.g. AAC LOC ~+4 %, CMAF clear ~+33 %,
  CMAF cenc ~+54 %)
- mlmsub WebTransport client now advertises
  `SETTINGS_WEBTRANSPORT_MAX_SESSIONS=1` (0xc671706a) on its HTTP/3 SETTINGS
  frame so it can negotiate WT against deployed `web-transport-quinn`-backed
  relays (Cloudflare's MoQ interop relay, Luke Curley's `cdn.moq.dev`,
  Lorenzo Miniero's imquic relay) that require this on the client side.
  Pulled in via a `replace` directive pointing at the patched
  `github.com/Eyevinn/webtransport-go` (branch `feat/additional-settings`);
  the replace can be dropped once an equivalent `AdditionalSettings` field
  is upstreamed in `quic-go/webtransport-go`

## [0.7.0] - 2026-04-12

MoQ Transport draft-16 support and [moq-interop-runner](https://github.com/englishm/moq-interop-runner) preparation.

### Added

- MoQ Transport draft-16 support via moqtransport v0.7.0
  - ALPN-based version negotiation (`moqt-16` for draft-16, `moq-00` for draft-14)
  - Delta-encoded parameters and version-aware message formats
  - WebTransport protocol negotiation via `WT-Available-Protocols` / `WT-Protocol` headers (per draft-16 Section 3.1)
- `mlmtest` interop test client for [moq-interop-runner][interop-runner]
  - 6 test cases: setup-only, announce-only, publish-namespace-done, subscribe-error, announce-subscribe, subscribe-before-announce
  - TAP v14 output, dual draft-14/16 support via `-draft` flag and `DRAFT` env var
  - `Dockerfile.mlmtest` and GitHub Actions workflow for GHCR publishing
- `-draft` flag in mlmsub for draft-14/16 selection
- Interop namespace `["moq-test", "interop"]` in mlmpub: accepts ANNOUNCE and SUBSCRIBE from clients, and announces it to subscribers
- Integration tests for mlmtest (all 6 test cases with both draft-14 and draft-16)
- Unit tests for pub package (interop namespace helpers)

### Changed

- Bumped moqtransport to v0.7.0 (draft-16 wire format)
- mlmpub advertises both `moqt-16` and `moq-00` ALPNs for raw QUIC
- mlmpub WebTransport server advertises `ApplicationProtocols: ["moqt-16", "moq-00"]`
- mlmsub WebTransport dialer passes ALPN based on `-draft` flag

## [0.6.1] - 2026-04-11

### Added

- Multi-namespace support: `cmsf/clear` (always), `cmsf/drm-{scheme}` (CPIX), `cmsf/eccp-{scheme}` (ClearKey)
- Independent encryption for DRM and ECCP tracks with separate keys (`_drm` and `_eccp` suffixes)
- `-laurl` flag for external ClearKey license URL (for reverse proxy deployments)
- `-sideport` flag replacing `-fingerprintport`, serving both `/fingerprint` and `/clearkey`

### Changed

- Namespace prefix changed from `moqlivemock` to `cmsf/clear` (and `cmsf/drm-*`, `cmsf/eccp-*`)
- Video tracks sorted AVC before HEVC for Widevine compatibility in Chrome
- Protected track suffix changed from `_protected` to `_drm` (commercial DRM) and `_eccp` (ClearKey)
- Default namespace in mlmsub changed to `cmsf/clear`
- `ParseCENCflags` now takes a license URL string instead of a port number

## [0.6.0] - 2026-04-11

Full [MOQ Transport draft-14][moqt-d14] compliance release.

### Added

- FETCH support for catalog retrieval as an alternative to SUBSCRIBE (`-fetchcatalog` flag in mlmsub)
- Configurable MoQ namespace via `-namespace` flag in mlmsub
- Default port (443) when no port is specified in mlmsub address
- Deterministic integration tests using in-memory transport and `synctest` (catalog, video, audio, subtitles, muxing)
- `internal/pub` package with exported publisher handler logic
- `internal/sub` package with exported subscriber handler, CMAF muxer, and DRM decryption logic
- `build-linux` Makefile target for cross-compiling mlmpub to linux/amd64
- CENC encryption support (`cenc` and `cbcs` schemes) for video and audio tracks
- ClearKey DRM with key/IV via CLI flags (`-kid`, `-cenckey`, `-iv`, `-scheme`)
- Commercial DRM support via CPIX config file (`-drmpath`), including Widevine and FairPlay
- DRM information included in the MSF/CMSF catalog

### Fixed

- Object ID delta encoding in subgroup streams per draft-14 spec (moqtransport v0.6.2)
- Inverted Unannounce condition that returned error for known namespaces (moqtransport v0.6.3)
- Safari 26.4 WebTransport support by adding newer SETTINGS codepoints
  ([warp-player#88](https://github.com/Eyevinn/warp-player/issues/88))

### Changed

- Use `role` instead of `mimeType` in catalog per CMSF/MSF spec
- Refactored `cmd/mlmpub` and `cmd/mlmsub` into thin wrappers over `internal/pub` and `internal/sub`
- Bumped Go version to 1.25
- Bumped moqtransport to v0.6.3
- Publisher goroutines now use proper context propagation instead of `context.TODO()`
- Switched video sample descriptors from `avc3`/`hev1` to `avc1`/`hvc1` to support
  FairPlay streaming in Safari 26.4+. With `avc1`/`hvc1`, parameter sets (SPS/PPS
  for AVC, VPS/SPS/PPS for HEVC) are stored in the init segment rather than
  inlined in each sample
- CI: added coverage workflow, updated Go to 1.25, aligned workflows with hi264

## [0.5.0] - 2026-01-27

### Changed

- Include SEI NAL units in AVC output
- Renamed asset files to include codec suffix (`video_*_avc.mp4`, `audio_*_aac.mp4`)
- Renamed `utils/videogen` to `utils/contentgen`
- Audio generation moved to shell scripts (`gen_audio_monotonic.sh`, `gen_audio_scale.sh`)
- Improved audio levels for monotonic and scale content (0.5s beeps with fadeout)
- Default track selection in mlmsub now prefers AVC video and AAC audio (lowest bitrate)
- Catalog aligned with [MSF/CMSF draft-00][msf-00]

### Added

- HEVC support including converted test content
- Time-aligned subtitle tracks in `stpp` and `wvtt` format
  - Listed in catalog and generated by `mlmpub`
  - Can be parsed and written to file by `mlmsub`
- `-catalogout` option in mlmsub to write received catalog JSON to file
  - Supports appending multiple catalog updates to the same file
- Opus audio codec support (CMAF packaging)
  - Bundled Opus test content in `assets/test10s`
- AC-3 and E-AC-3 (EC-3) audio codec support

### Fixed

- Track selection bug where multiple tracks matching substring caused duplicate init segments

## [0.4.0] - 2026-01-09

### Changed

- Upgraded to MoQ Transport [draft-14][moqt-d14] via [Eyevinn/moqtransport][moqtransport-eyevinn] fork
- Updated handler pattern to use separate `SubscribeHandler` for subscription handling
- Session creation now uses struct initialization with `session.Run(conn)`
- Dependencies now use published Eyevinn fork instead of local path

### Fixed

- RequestID setting in mlmsub (#19)
- MaxRequestID from server in mlmsub

## [0.3.0] - 2025-05-25

### Changed

- Catalog is now based on Github [catalog] of Feb. 28 2025
- Now follows [draft-11 of MoQ Transport][moqt-d11] via [moqtransport][moqtransport] update
- mlmsub now autodetects webtransport from `-addr` argument starting with https://

### Added

- Configuration options for `audiobatch` and `videobatch` to control how many frames should be sent in every MoQ object/CMAF chunk
- systemd service script and helpers for mlmpub
- fingerprint endpoint of mlmpub to be used with WebTransport browser clients like [warp-player][wp]
- Certificate validation and auto-generation for WebTransport-compatible certificates (ECDSA, 14-day validity)

## [0.2.0] - 2025-04-28

### Added

- utils/contentgen to generate test content
- WARP catalog generation and parsing
- wall-clock-synchronized media soursce
- multiplexing received video and audio for direct playback via ffplay
- audio track with monotonic beeps and other track with scale sequence beeps
- track selection based on name substring
- loglevel in mlmsub

### Changed

- configurable qlog destination
- application log to stderr

### Deleted

- The clock namespace and code


## [0.1.0] - 2025-04-15

### Added

- initial version of the repo

[Unreleased]: https://github.com/Eyevinn/moqlivemock/compare/v0.21.0...HEAD
[0.21.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.20.1...v0.21.0
[0.20.1]: https://github.com/Eyevinn/moqlivemock/compare/v0.20.0...v0.20.1
[0.20.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.19.1...v0.20.0
[0.19.1]: https://github.com/Eyevinn/moqlivemock/compare/v0.19.0...v0.19.1
[0.19.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.18.0...v0.19.0
[0.18.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.17.0...v0.18.0
[0.17.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.16.1...v0.17.0
[0.16.1]: https://github.com/Eyevinn/moqlivemock/compare/v0.16.0...v0.16.1
[0.16.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.15.1...v0.16.0
[0.15.1]: https://github.com/Eyevinn/moqlivemock/compare/v0.15.0...v0.15.1
[0.15.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.14.0...v0.15.0
[0.14.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.13.0...v0.14.0
[0.13.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.12.0...v0.13.0
[0.12.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.11.1...v0.12.0
[0.11.1]: https://github.com/Eyevinn/moqlivemock/compare/v0.11.0...v0.11.1
[0.11.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.10.0...v0.11.0
[0.10.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.9.0...v0.10.0
[0.9.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.8.0...v0.9.0
[0.8.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.6.1...v0.7.0
[0.6.1]: https://github.com/Eyevinn/moqlivemock/compare/v0.6.0...v0.6.1
[0.6.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/Eyevinn/moqlivemock/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/Eyevinn/moqlivemock/releases/tag/v0.1.0

[catalog]: https://moq-wg.github.io/warp-streaming-format/draft-ietf-moq-warp.html
[msf-00]: https://datatracker.ietf.org/doc/draft-ietf-moq-msf/00/
[msf-01]: https://datatracker.ietf.org/doc/draft-ietf-moq-msf/01/
[msf-02]: https://datatracker.ietf.org/doc/draft-ietf-moq-msf/02/
[loc]: https://datatracker.ietf.org/doc/html/draft-mzanaty-moq-loc
[loc-04]: https://datatracker.ietf.org/doc/draft-ietf-moq-loc/04/
[moq-mi]: https://datatracker.ietf.org/doc/html/draft-cenzano-moq-media-interop
[moqt-d11]: https://datatracker.ietf.org/doc/draft-ietf-moq-transport/11/
[moqt-d14]: https://datatracker.ietf.org/doc/draft-ietf-moq-transport/14/
[moqt-d18]: https://datatracker.ietf.org/doc/draft-ietf-moq-transport/18/
[moqtransport]: https://github.com/Eyevinn/moqtransport
[moqtransport-eyevinn]: https://github.com/Eyevinn/moqtransport
[interop-runner]: https://github.com/englishm/moq-interop-runner
[interop-70]: https://github.com/englishm/moq-interop-runner/issues/70
[issue-118]: https://github.com/Eyevinn/moqlivemock/issues/118
[issue-122]: https://github.com/Eyevinn/moqlivemock/issues/122
[issue-143]: https://github.com/Eyevinn/moqlivemock/issues/143
[moxygen-173]: https://github.com/facebookexperimental/moxygen/issues/173
[wp]: https://github.com/Eyevinn/warp-player
