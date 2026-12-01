# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with this repository.

## Project Overview

moqlivemock is a Go-based MoQ (Media over QUIC) live streaming mock implementation. It provides:

- **mlmpub**: A publisher that serves live media content over MoQ Transport
- **mlmsub**: A subscriber that receives and processes media streams

## Architecture

### LOCMAF Codec Module

- LOCMAF encode/decode comes from `github.com/Eyevinn/locmaf` (the reusable
  codec module; one packaging version at a time, reported by `locmaf.Version`).
  See `docs/LOCMAF.md`; the normative spec is the IETF draft
  draft-einarsson-moq-locmaf

### MoQ Transport Dependency

Uses `github.com/Eyevinn/moqtransport`, on **draft-22 and draft-18**, picked
per session by ALPN (`Session.Version()`). Drafts 14 and 16 are gone:
draft-17 changed the varint encoding, moved SETUP onto a pair of
unidirectional streams and gave every request its own bidirectional stream, so
nothing of the older wire format survives.

The negotiated protocol identifier is the whole of version negotiation from
draft-17 on — SETUP carries no version field — so `moqtransport.SupportedALPNs()`
is the single source for both the QUIC ALPN list and the WebTransport
subprotocol list. Do not hard-code `moqt-18` or `moqt-22` anywhere;
`internal.DraftALPNs` turns a `-draft`/`DRAFT` value into the list to offer.

Consequences worth knowing:

- There is no UNSUBSCRIBE, UNANNOUNCE or ANNOUNCE_CANCEL. A request lasts as
  long as its stream, and ending that stream is the message. A publisher learns
  a subscriber has gone from `Subscription.Context()` being cancelled.
- Extension headers are now Object Properties, with a registry and per-property
  scope. The LOC Timestamp property is **0x10** (draft-ietf-moq-loc-05). It has
  moved twice: 0x06 was unusable because MOQT allocates it to
  SUBGROUP_DELIVERY_TIMEOUT, which is Track scope only, so a 0x06 Object
  Property makes the track malformed; draft-03 moved it to 0x0A and draft-04
  moved it again to 0x10 as the registry table settled. Check the draft before
  assuming this one. Video objects also carry Video Frame Marking (**0x09**,
  draft-ietf-moq-loc-05 §2.3.2.2), the one-byte RFC 9626 §3.2 form: `0xE0` on a
  key frame, `0xC0` otherwise.
- The PROPERTIES bit lives in the subgroup header and covers every Object on
  the stream, so a subgroup carrying properties must be opened with
  `moqtransport.WithObjectProperties()`.

Where the drafts differ for moqlivemock:

- Draft-22 has no joining FETCH. A subscriber joins at the current group with
  `WithFilter(NextObject())` plus `WithFill(FillRange(RelativeStart(1)))`, and
  reads the fill from `RemoteTrack.Fill()`; mlmsub's catalog join does this.
  A publisher serves fills with `Session.FillHandler`: mlmpub serves only the
  catalog (media is generated from the next group on), and mlmrel serves a
  fill from its group cache or with a FETCH of the same range upstream.
- FETCH ranges are a `LocationFilter`, inclusive at both ends on both drafts.
  `FetchRequest.Range(largest, has)` resolves one against the publisher's
  Largest Object.
- Tests that should cover both drafts use `testconn.PairALPN`; `Pair` speaks
  the first of `moqtransport.SupportedALPNs()`, which is draft-22.

### Multi-Namespace Architecture

mlmpub serves one or more namespaces. The CMSF namespaces carry a unified
catalog (draft-ietf-moq-msf-02, `"version": "draft-02"`) filtered by protection type; LOC uses an MSF
catalog; moq-mi is catalogless.

A Track Namespace is a **tuple**, not a string (draft-18 Section 2.4.1), and a
relay matches a prefix one field at a time. The names below are written with
`/` between fields, which is also how MSF writes a namespace in a catalog; the
two forms round-trip through `internal.NamespaceTuple` / `NamespaceString`.
Never send a slash-bearing string as a single field — it matches no prefix.

The leading `mlm` field names the publisher, so one SUBSCRIBE_NAMESPACE for
`("mlm")` covers all of mlmpub's namespaces on a relay carrying many
publishers. `-nsprefix` sets it (default `mlm`; empty publishes unprefixed).
The interop namespace `("moq-test", "interop")` is never prefixed —
moq-interop-runner addresses it by that exact tuple.

Discovery is pull-based: mlmpub announces nothing unprompted and answers
SUBSCRIBE_NAMESPACE with the namespaces under the requested prefix. mlmrel
does the same downstream and asks its own upstream via `HandleUpstream`.

CMSF (unified CMAF + LOCMAF catalog):
- `mlm/cmsf/clear` — always present, clear (unencrypted) tracks
- `mlm/cmsf/drm-{scheme}` — when `-drmpath` is set, commercial DRM tracks (`_drm` suffix)
- `mlm/cmsf/eccp-{scheme}` — when `-kid`/`-iv` are set, ClearKey/ECCP tracks (`_eccp` suffix)

Each rendition appears twice in a CMSF catalog: a CMAF track `<name>`
(`packaging: "cmaf"`) and a LOCMAF track `<name>_locmaf`
(`packaging: "locmaf"`, `packagingMetadata: "version=<locmaf.Version>"`, currently "version=0.4"), as alternates in the same
altGroup. Because LOCMAF init data is the raw CMAF init segment, both
variants reference one shared entry in the catalog `initDataList` via `initRef`
(draft-ietf-moq-msf-02). The serve path (`pub.PublishTrack`) picks the encoding
per track and strips the `_locmaf` suffix to resolve the underlying content
track.

Follow-up (not implemented): draft-ietf-moq-msf-02 §5.5/§12.1 define an OPTIONAL
`MSF_COMPRESSION` property to compress the catalog object payload. Catalogs are
emitted uncompressed today, which is fully conformant; the shared-init dedup
already removes most of the redundancy compression targets.

### LOCMAF specification versioning

One LOCMAF packaging version is supported at a time — the one implemented by
the `github.com/Eyevinn/locmaf` module and reported by `locmaf.Version`
(currently `"0.4"`, signaled as the `version` key of the track's
`packagingMetadata`; up to 0.3 the `locmafVersion` track field carried it);
v0.2 remains reachable at the `locmaf-v0.2` tag. The
normative spec is the IETF Internet-Draft
[draft-einarsson-moq-locmaf](https://datatracker.ietf.org/doc/draft-einarsson-moq-locmaf/);
see `docs/LOCMAF.md` for how moqlivemock uses the codec. The packaging version
and the IETF draft revision advance independently — cite the
version-independent draft URL, not a pinned revision.

LOC (raw codec frames, one per object) and moq-mi (catalogless):
- `mlm/msf/clear` — LOC packaging (AVC, HEVC, and AV1 video + AAC/Opus audio)
- `mlm/moq-mi/clear` — moq-mi packaging with fixed track names `video0` / `audio0`

### Subtitle Tracks

Subtitles are dynamically generated (not loaded from files), showing UTC time
and group number, as WVTT (WebVTT in CMAF) or STPP (TTML in CMAF), plus the
experimental paint-model STPC and WVTC (`-subsstpc`, `-subswvtc`; unregistered
4CCs, so off by default). A subtitle group has one CMAF chunk per video object
(`SubtitleCadence`, taken from the first video track), each sent when its
interval ends; the paint-model tracks send a restating chunk as a `ttmn`/`vttn`
box and a changed STPC chunk as a body-only `ttmb`. Every subtitle track is
also published as LOCMAF (`_locmaf`). The boxes come from mp4ff (v0.57.0 and
later).

Track naming: `subs_wvtt_{lang}`, `subs_stpp_{lang}`, `subs_wvtc_{lang}`,
`subs_stpc_{lang}`, each also with the `_locmaf` suffix

### Content Protection

ClearKey/ECCP (explicit `-kid`/`-iv` flags) and commercial DRM (a CPIX config
via `-drmpath`) are two independent modes: both are optional and both can be
active at the same time, in which case a rendition is published three times.

Track naming: clear tracks have no suffix, DRM tracks get `_drm`, ECCP tracks get `_eccp`.

### Video Codecs

Video tracks use `avc1` (H.264), `hvc1` (HEVC), and `av01` (AV1) sample
descriptors. AVC/HEVC store parameter sets (SPS/PPS for AVC, VPS/SPS/PPS for
HEVC) in the init segment rather than inlining them in each sample; this is
required for FairPlay DRM compatibility in Safari 26.4+. AV1 similarly carries
its decoder configuration (the sequence header OBU) in the `av1C` box of the
init segment (`internal/media.go` `AV1Data`, built via mp4ff's
`SetAV1Descriptor`). AV1 is offered through the CMSF namespaces (CMAF + LOCMAF variants) and the LOC
`mlm/msf/clear` namespace. For LOC the `av01` codec string is kept as-is (unlike
AVC/HEVC which switch to `avc3`/`hev1`) because the sequence header OBU already
travels in each keyframe temporal unit; `AV1Data.GenLOCVideoConfig` returns nil
when keyframes are self-contained and the sequence header OBU to prepend
otherwise. AV1 test assets are generated by `utils/contentgen` in low-delay CBR
mode (I/P only, no reordering).
Encryption works for AV1 too — the protection path is codec-agnostic and mp4ff
implements the AV1 CENC binding (only tile data encrypted, OBU headers clear),
so ClearKey/ECCP (`cenc`/`cbcs`) and commercial DRM all produce `_eccp`/`_drm`
AV1 tracks that round-trip correctly.

### Interop Testing (mlmtest)

`mlmtest` is an interop test client for [moq-interop-runner](https://github.com/englishm/moq-interop-runner).
It connects to a server/relay and runs protocol-level test cases against every
draft the build speaks, outputting TAP v14 results.
`go run ./cmd/mlmtest -l` lists the test cases.

moq-interop-runner drives it through environment variables rather than flags:

```bash
RELAY_URL=moqt://relay:443 TESTCASE=setup-only TLS_DISABLE_VERIFY=1 go run ./cmd/mlmtest
```

The URL's scheme picks the transport: `moqt://` is native QUIC, with the URL's
authority and path sent as the AUTHORITY and PATH setup options, and `https://`
is WebTransport. Both go through `internal.RelayURL`, as do mlmsub's `-addr`
and mlmrel's `-upstream`.

