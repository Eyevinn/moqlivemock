# moqlivemock

![Test](https://github.com/Eyevinn/moqlivemock/workflows/Go/badge.svg)
[![Coverage Status](https://coveralls.io/repos/github/Eyevinn/moqlivemock/badge.svg?branch=main)](https://coveralls.io/github/Eyevinn/moqlivemock?branch=main)
[![GoDoc](https://godoc.org/github.com/Eyevinn/moqlivemock?status.svg)](http://godoc.org/github.com/Eyevinn/moqlivemock)
[![license](https://img.shields.io/github/license/Eyevinn/moqlivemock.svg)](https://github.com/Eyevinn/moqlivemock/blob/master/LICENSE)

moqlivemock is a simple media test service for [MOQ Transport][moqt]
and the [MSF][MSF]/[CMSF][CMSF] streaming format by providing a server which
publishes an asset with wall-clock synchronized multi-bitrate video,
audio tracks, and dynamically-generated subtitle tracks (WVTT and STPP),
as well as a client that can receive these streams and even multiplex
video and audio for playback with ffplay like `mlmsub -muxout - | ffplay -`.

Video tracks use `avc1` (H.264) and `hvc1` (HEVC) sample descriptors with
parameter sets stored in the init segment, which is required for FairPlay
DRM support in Safari 26.4+.

The input media is 10s of video and audio which is then disassembled
into frames. One or more frames are then combined into a MoQ object as a CMAF chunk.
How many frames are combined is configurable via the `-audiobatch` and `-videobatch` options.

Subtitles are generated on the fly and delivered as 1s groups with one object
per video object, so at the video frame rate (25 fps for the test content). Each
object is a CMAF chunk covering the same interval as the video object, published
when that interval ends, so text reaches the player with the latency of the
picture it belongs to.

### Wall-clock alignment

All streams are aligned to UTC wall-clock time at two levels:

1. **The 10-second asset loop** is aligned to UTC modulo 10 seconds.
   The first sample of the clip maps to epoch times where `seconds % 10 == 0`.
   This means every subscriber joining at the same wall-clock time receives
   the same content, regardless of when the publisher was started.
2. **MoQ groups** are aligned to full UTC seconds. Each group number is
   `Unix_epoch_ms / 1000`, so group boundaries fall on exact second boundaries.
   Audio is typically not compatible with integral seconds, so minimal
   displacement is applied without accumulated drift over time.

In addition to CMSF, mlmpub also announces an [LOC][LOC] (Low Overhead
Container) namespace and a [moq-mi][moq-mi] (MoQ Media Interop) namespace. Each
CMSF catalog additionally offers a LOCMAF (Low Overhead CMAF) variant of every
track. See the [Namespaces](#namespaces) section below for details.

This project uses [moqtransport][moqtransport] for the MoQ transport layer and
speaks [MOQT][moqt] draft-22 (`moqt-22`) and draft-18 (`moqt-18`), the two
drafts the interop events target. Drafts 14 and 16 are gone: draft-17 changed
the variable-length integer encoding, moved SETUP onto a pair of unidirectional
streams and gave every request its own bidirectional stream, so nothing of the
older wire format survives.

From draft-17 the negotiated protocol identifier *is* the version negotiation —
SETUP carries no version field — for both native QUIC (TLS ALPN) and
WebTransport (subprotocol). mlmpub and mlmrel accept either draft, and mlmsub
and mlmtest offer both, draft-22 first, unless `-draft` (or `DRAFT` for
mlmtest, which also takes the interop runner's `draft-22` spelling) names one.
A peer that offers no identifier they speak cannot be spoken to at all, rather
than falling back.

## Namespaces

mlmpub serves one or more namespaces depending on the configured packaging
and protection modes. Each CMSF/MSF namespace has its own catalog containing
only the relevant tracks; moq-mi is catalogless and uses fixed track names by
convention.

| Namespace | Packaging | Condition | Track suffix | Description |
|-----------|-----------|-----------|--------------|-------------|
| `mlm/cmsf/clear` | CMSF (CMAF chunks) | Always | *(none)* | Unencrypted tracks |
| `mlm/cmsf/drm-{scheme}` | CMSF (CMAF chunks) | `-drmpath` set | `_drm` | Commercial DRM (Widevine/PlayReady/FairPlay via CPIX) |
| `mlm/cmsf/eccp-{scheme}` | CMSF (CMAF chunks) | `-kid`/`-iv` set | `_eccp` | ClearKey/ECCP (explicit key over HTTP) |
| `mlm/msf/clear` | LOC ([draft-ietf-moq-loc][LOC]) | Always | *(none)* | AVC/HEVC/AV1 video + AAC/Opus audio, clear only |
| `mlm/moq-mi/clear` | moq-mi ([draft-cenzano-moq-media-interop][moq-mi]) | When asset has AVC + AAC-LC/Opus | *(none)* | Catalogless, fixed track names `video0` / `audio0` |
| `moq-test/interop` | — | Always | — | The [moq-interop-runner][interop-runner] test namespace. Never carries the publisher prefix: the runner addresses it as this exact tuple |

### Namespaces are tuples

A Track Namespace is an ordered set of fields, not a string
([draft-ietf-moq-transport][moqt] Section 2.4.1), and a relay matches a prefix
one field at a time. `mlm/cmsf/clear` is therefore the three fields
`("mlm", "cmsf", "clear")`; written with slashes it is the same form MSF uses
for the `namespace` member of a catalog, and the two round-trip.

The leading field names the publisher, so a subscriber behind a relay carrying
many publishers can ask for all of mlmpub's namespaces with one
SUBSCRIBE_NAMESPACE for the prefix `("mlm")` — and two mlmpub instances on the
same relay can be told apart. `-nsprefix` sets it (default `mlm`); an empty
`-nsprefix` publishes the namespaces unprefixed.

### Discovery

mlmpub does not announce its namespaces unprompted. A peer finds out what is on
offer by sending SUBSCRIBE_NAMESPACE, which mlmpub answers with every namespace
under the requested prefix; an empty prefix asks for all of them. This is what
a relay is obliged to do for its own subscribers, and doing the same in the
publisher means a prefix filter behaves identically whether a client is talking
to mlmpub directly or through a relay.

`mlmsub -discover` lists what a peer has:

```sh
go run ./cmd/mlmsub -addr localhost:4443 -discover
```

There is **no separate `locmaf/*` namespace**. The `mlm/cmsf/*` catalogs are
unified: each rendition is listed twice — as a CMAF track (`packaging: "cmaf"`)
and as a LOCMAF track `<name>_locmaf` (`packaging: "locmaf"`) sharing one
init-data entry. See [LOCMAF](#locmaf-within-the-cmsf-namespaces) below.

Both DRM and ECCP can be active simultaneously — they use independent encryption keys
and produce separate sets of protected tracks.

Subtitle tracks are only included in the CMSF namespaces; LOC and moq-mi carry
video and audio only. Like the media tracks, each subtitle track is listed as a
CMAF track and a LOCMAF track `<name>_locmaf`.

### LOC (`mlm/msf/clear`)

The LOC namespace uses MSF with `packaging=loc` per
[draft-ietf-moq-msf-02][MSF] and [draft-ietf-moq-loc][LOC]. Objects carry
raw codec bitstream — AVC as length-prefixed NALUs and AAC as raw frames —
without any container framing.

Every Object carries the LOC Timestamp property (0x10) in microseconds since
the Unix epoch. Every video Object also carries the Video Frame Marking
property (0x09), the one-byte frame marking of [RFC 9626][RFC9626] Section 3.2:
`0xE0` on a key frame and `0xC0` on any other frame. A receiver can thus find
the key frames without parsing the bitstream.

On the subscriber side, `mlmsub` reframes LOC video (length-prefixed NALUs
→ AnnexB) and LOC audio (raw AAC → ADTS) so the output can be piped directly
to ffplay. Only AAC-LC (`mp4a.40.2`) is supported for LOC audio at the
moment; HE-AAC and other object types are rejected.

### moq-mi (`mlm/moq-mi/clear`)

The moq-mi namespace implements
[draft-cenzano-moq-media-interop][moq-mi]. It has no catalog: the subscriber
uses fixed track names (`video0`, `audio0`) and parses per-object moqmi
extension headers to learn the media type and codec metadata. Payloads are
the codec bitstream as defined by moqmi (AVCC length-prefixed NALUs for
video, raw frames for AAC/Opus) and are written through unchanged by `mlmsub`
— this namespace is intended for interop testing, not direct ffplay playback.

### LOCMAF (within the CMSF namespaces)

LOCMAF (Low Overhead CMAF) is a compact CMAF packaging in which only the
non-derivable `moof` fields are sent on the wire; the receiver reconstructs
standard CMAF media fragments so the normal CMAF playback path is reused
unchanged. LOCMAF is **not** a separate namespace: within each `mlm/cmsf/*` catalog
every rendition is offered both as a CMAF track `<name>` (`packaging: "cmaf"`)
and as a LOCMAF track `<name>_locmaf` (`packaging: "locmaf"`), listed as
alternates in the same `altGroup`. The two variants share one init-data entry
(the raw CMAF init segment) referenced by `initRef`. Because all fields needed
for playback — including per-sample encryption metadata — are carried, the
LOCMAF variant is offered for the encrypted `mlm/cmsf/drm-{scheme}` and
`mlm/cmsf/eccp-{scheme}` catalogs too (`<name>_drm_locmaf` / `<name>_eccp_locmaf`).

The codec is **not** implemented in this repository. Encode/decode comes from
the reusable Go module
[github.com/Eyevinn/locmaf](https://github.com/Eyevinn/locmaf), and each
`locmaf` track advertises the packaging version from `locmaf.Version`
(currently **0.4**) as the `version` key of its `packagingMetadata`
(`"packagingMetadata": "version=0.4"`). `mlmpub` encodes each chunk with
`locmaf.EncodeCanonical`; `mlmsub` expands received Objects back to CMAF with
`locmaf.Decode` + `locmaf.ReconstructCanonical` and skips `locmaf` tracks of
any other version, including 0.3 tracks, which signal their version in the
older `locmafVersion` field. One packaging version is supported at a time —
v0.2 remains reachable at the `locmaf-v0.2` tag.

The normative wire format is specified by the IETF draft
[draft-einarsson-moq-locmaf](https://datatracker.ietf.org/doc/draft-einarsson-moq-locmaf/);
see [`docs/LOCMAF.md`](docs/LOCMAF.md) for how moqlivemock uses the module. The
reference test-asset generator (golden-vector corpus) and the round-trip
fidelity/overhead tool live in the `locmaf` module's CLI, alongside the codec.

## Session setup

After session establishment the client discovers the namespaces it is
interested in with SUBSCRIBE_NAMESPACE, or subscribes to a known one directly.
For CMSF and LOC namespaces the client retrieves the catalog track first, then
subscribes to the media tracks listed in that catalog. For moq-mi there is no
catalog, so the client subscribes directly to the fixed track names.

By default the client joins the catalog track at its current group, per
[draft-ietf-moq-msf-02][MSF] §5, so it gets the latest catalog group aligned
to the live edge in a single round-trip. On draft-22 that is a SUBSCRIBE that
starts at the Next Object and carries a fill of the current group; on draft-18,
which has no fills, a SUBSCRIBE plus a relative joining FETCH at offset 0. The
`mlmsub -catalog-mode` flag selects the strategy: `joining` (default),
`subscribe` (legacy plain SUBSCRIBE), or `fetch` (legacy standalone FETCH).

The client reads catalogs of MSF `draft-02` and `draft-01` (also written `"1"`)
and refuses any other version. It applies a delta update to the catalog of its
group, and ignores catalog objects of a group older than the catalog in effect.
A track that declares a `namespace` is subscribed to under it rather than the
catalog's. A LOC track may carry each object in a subgroup of its own
(draft-02's `object` stream mapping), so the client puts LOC objects back in
order, and gives up on a missing one once 32 later objects wait.

The bundled `mlmsub` client connects to a single namespace (default:
`mlm/cmsf/clear`, configurable via `-namespace`, whose `/` separates the fields
of the namespace tuple). It subscribes to the first video and audio track
from the catalog or tracks that match `-videoname`, `-audioname`.
For subtitles, see below.

## Subtitle Tracks

The publisher generates subtitle tracks dynamically, showing UTC timestamp and group number.
Two subtitle formats are supported:

- **WVTT** (WebVTT in CMAF) - codec: `wvtt`
- **STPP** (TTML in CMAF) - codec: `stpp.ttml.im1t`

By default, one Swedish WVTT track (`subs_wvtt_sv`) and one English STPP track (`subs_stpp_en`) are created.
You can configure multiple languages:

```shell
# Multiple languages for both formats
./mlmpub -subswvtt "en,sv,de" -subsstpp "en,fr"

# Only WVTT subtitles
./mlmpub -subswvtt "en,sv" -subsstpp ""

# No subtitles
./mlmpub -subswvtt "" -subsstpp ""
```

Subtitle track names follow the pattern `subs_wvtt_{lang}` and `subs_stpp_{lang}`,
each with a LOCMAF variant `subs_wvtt_{lang}_locmaf` and `subs_stpp_{lang}_locmaf`.

A subtitle object covers one video object, 40 ms at 25 fps, and a cue lasts
900 ms of every second. A cue keeps its true `begin` in every chunk and is given
its `end` only in the chunk where it ends, so an unchanged cue is restated byte
for byte, and the restatement is marked redundant (`sample_has_redundancy`).
WVTT cues carry a `vsid` box with the UTC second they announce as source ID.

### Paint-model subtitles (experimental)

`-subsstpc` and `-subswvtc` add the paint-model variants of STPP and WVTT from
[Eyevinn/paint-model-subtitles](https://github.com/Eyevinn/paint-model-subtitles),
with the same cues:

```shell
./mlmpub -subsstpc en -subswvtc sv
```

The first chunk of each group is complete. A later chunk that restates the
previous one is an 8-byte no-change box instead (`ttmn` for STPC, `vttn` for
WVTC), and a changed STPC chunk carries only the TTML `<body>` in a `ttmb` box,
which the receiver splices into the head of the group's first document.
`-subsstpcbody=false` sends full documents instead. The tracks are
`subs_stpc_{lang}` (codec `stpc`) and `subs_wvtc_{lang}` (codec `wvtc`), each
also as `_locmaf`, and are off by default: the 4CCs `stpc`, `wvtc`, `ttmn`,
`ttmb` and `vttn` are placeholders that are not registered with MP4RA.

Wire bitrate per track, as measured on the generated groups and advertised in
the catalog (25 fps test content):

| Track | CMAF | LOCMAF |
|---|---|---|
| `stpp` | 317 kbit/s | 296 kbit/s |
| `stpc` | 38 kbit/s | 17 kbit/s |
| `wvtt` | 35 kbit/s | 14 kbit/s |
| `wvtc` | 25 kbit/s | 4.5 kbit/s |

To receive subtitles with the mlmsub subscriber:

```shell
# Subscribe to WVTT subtitles
./mlmsub -subsout subs.mp4 -subsname wvtt

# Subscribe to a specific language
./mlmsub -subsout subs_sv.mp4 -subsname subs_wvtt_sv
```

mlmsub expands a `_locmaf` subtitle track back to CMAF before writing it.

## In-band CTA-608 Captions

With `-cc608`, the publisher injects auto-generated CTA-608 CC1 captions into
the video elementary stream itself, so they travel inside the coded frames
rather than as a separate track:

```shell
./mlmpub -cc608
```

One self-contained caption is generated per MoQ group (one wall-clock second),
with the UTC time on row 13 (white) and the group number on row 14 (yellow) — the
same self-describing clock as the subtitle tracks, which makes caption timing
directly verifiable against the picture.

### Caption mode

`-cc608mode` selects how the caption reaches the screen, covering all three
CTA-608 presentation styles. Every mode keeps every group independent: a group's
whole caption is derivable from that group's samples alone, so a subscriber
joining at an arbitrary group is correct immediately.

| `-cc608mode` | On screen | Frame it lands on (25 fps, 1 s group) |
|---|---|---|
| `paint-on` (default) | Screen clears on the group's first frame, then the caption grows two characters per frame and stands for the rest of the group | first characters at frame 4, complete at frame 17 |
| `roll-up2`, `roll-up3`, `roll-up4` | Types onto the base row the same way, but scrolls the window up before each line instead of clearing the screen. The digit is the window size (RU2/RU3/RU4); bare `roll-up` means `roll-up2` | first characters at frame 5, complete at frame 19 |
| `pop-on` | Built invisibly, then the whole caption flips on at once — the classic broadcast style | nothing until frame 18, then displayed into the *next* group |

```shell
./mlmpub -cc608                       # paint-on
./mlmpub -cc608 -cc608mode roll-up3   # roll-up, 3-row window
./mlmpub -cc608 -cc608mode pop-on     # classic pop-on
```

Paint-on is the default because a MoQ group is one second and carries exactly one
cue, so the visible transition decides the display interval. Its caption is
displayed over the second it names; pop-on's build drains one byte pair per frame,
so the flip lands three-quarters through the group and the caption reading
`GRP n` is mostly on screen during group *n+1*. Aligning pop-on would mean
spending the previous group's frames on this group's build (go-608's
`WithFlipAtCueStart`), which is exactly the cross-group dependency that low
latency and independent groups rule out. The progressive typing doubles as a
liveness tell.

Roll-up animates like paint-on and finishes two frames later, the cost of the
extra carriage return it sends per line. Two details are worth knowing:

* **The window size changes the wire, not the picture.** With one cue per group
  and the window reset at each group's first frame, only the two rows a group
  writes for itself are ever filled, so `roll-up2`, `roll-up3` and `roll-up4`
  display identically here. What differs is the RU2/RU3/RU4 mode code the
  decoder receives, which is the point for exercising a decoder against all
  three.
* **The window is reset per group, not carried.** go-608 can carry a roll-up
  window across units (`WithRollUpCarry`), which is how broadcast roll-up fills
  to its full depth — but the displayed rows would then depend on the preceding
  groups, and a subscriber joining mid-stream would see a partly filled window.
  moqlivemock always resets, keeping groups independent in display as well as in
  data.

All three video codecs carry the captions, in every packaging (CMAF, LOCMAF,
LOC and moq-mi — note that moq-mi video is AVC-only) and including the encrypted
namespaces, where the captions are injected before encryption and so ride inside
the ciphertext:

| Codec | Carriage |
|-------|----------|
| AVC (`avc1`/`avc3`) | `user_data_registered_itu_t_t35` SEI NAL unit before the first VCL NALU |
| HEVC (`hvc1`/`hev1`) | prefix-SEI NAL unit before the first VCL NALU |
| AV1 (`av01`) | `metadata_itu_t_t35` OBU before the first frame OBU |

The `cc_data()` payload and its T.35/GA94 header are identical in all three;
only the envelope differs. Captions are generated by
[Eyevinn/go-608](https://github.com/Eyevinn/go-608).

When (and only when) `-cc608` is set, the MSF/CMSF catalogs advertise the
captions on each video track with an `accessibility` descriptor
(`urn:scte:dash:cc:cea-608:2015`, value `CC1=eng`). The catalogless `moq-mi`
namespace has nowhere to signal this, so its captions are in-band only.

## Requirements

* Go 1.25 or later

## Installation and Usage

As usual with Go, run

```shell
go mod tidy
```

to get up and running.

There are three commands

* `mlmpub` is the server and publisher
* `mlmsub` is the client and subscriber
* `mlmtest` is an interop test client for the [moq-interop-runner][interop-runner]

The content used is in the `assets/test10s` directory, and was
generated using the tools in `utils/contentgen`.

To run the system, first start the publisher

```shell
cd cmd/mlmpub
go run .
```

You can also build the binary and then run it

```shell
cd cmd/mlmpub
go build .
./mlmpub
```

You can also specify options for the publisher:

```shell
./mlmpub -audiobatch 4 -videobatch 2
```

In another shell, start the subscriber and choose if the video, the audio,
or a muxed combination should be output, e.g.

```shell
cd cmd/mlmsub
go run . -muxout - | ffplay -
```

or build it similarly to `mlmpub` before you run it. This time with some other options

```shell
cd cmd/mlmsub
go build .
./mlmsub -videoname 600 -audioname scale -loglevel debug -muxout - | ffplay -
```

to directly play with ffplay.
There are more options to change the loglevel, choose track etc.

The subscriber will connect to the publisher and start receiving
video and audio frames if some tracks are selected.

`-addr` picks the transport from its scheme: `moqt://host[:port][/path]`, or a
bare `host[:port]`, connects over native QUIC, and `https://host[:port]/path`
over WebTransport (mlmpub serves it at `/moq`). Over native QUIC the URL's path
and authority are sent in SETUP, so a relay that routes on the path can be
reached directly, e.g. `-addr moqt://cdn.moq.dev/anon`.

### Use with Eyevinn's browser player

The browser player [warp-player][warp-player] has been created to match the
mlmpub publisher. It will subscribe to and read a catalog.
One can then choose video and audio tracks and start playing synchronized
video and audio with configurable latency.

For that to work, one either need certificates or use of the fingerprint mechanism.

#### Using mkcert (recommended for development)

One way to do that is with mkcert:

```sh
> mkcert -key-file key.pem -cert-file cert.pem localhost 127.0.0.1 ::1
> mkcert -install
> go run . -cert cert.pem -key key.pem
```

#### Using certificate fingerprint

For browsers that support WebTransport certificate fingerprints (e.g., Chrome),
you can use self-signed certificates without installing them. This is especially
useful when running the server locally.

**Run mlmpub with fingerprint support**:
```sh
> go run . -sideport 8081
```

This will automatically generate a WebTransport-compatible certificate with:
- ECDSA algorithm (not RSA)
- 14-day validity (WebTransport maximum)
- Self-signed

Alternatively, you can use your own certificate (e.g., generated with the included `generate-webtransport-cert.sh` script):
```sh
cd cmd/mlmpub
./generate-webtransport-cert.sh
go run . -cert cert-fp.pem -key key-fp.pem -sideport 8081
```

This will:
- Start the MoQ server on port 4443 (default address is `0.0.0.0:4443`, listening on all interfaces)
- Start an HTTP side server on port 8081 serving `/fingerprint`, `/clearkey` and `/metrics`
- Validate that the certificate meets WebTransport requirements

The warp-player can then connect using:
- Server URL: `https://localhost:4443/moq` or `https://127.0.0.1:4443/moq`
- Fingerprint URL: `http://localhost:8081/fingerprint` or `http://127.0.0.1:8081/fingerprint`

**Notes**:
- The side server is disabled by default (`-sideport 0`).
  Enable it when using certificate fingerprints, ClearKey/ECCP encryption or [metrics](#metrics).
- If no certificate files are provided, mlmpub will generate WebTransport-compatible certificates automatically.

### Using DRM

moqlivemock supports two independent content protection modes that can run simultaneously:

#### ClearKey / ECCP (explicit key)

Use `-kid`, `-iv`, and optionally `-cenckey` flags. If no cenc key is provided, the
key-id is used as the key. The ClearKey license endpoint is served at `/clearkey` on
the side server, so `-sideport` must be set. For production behind a reverse proxy,
use `-laurl` to specify the external license URL announced in the catalog.

`/clearkey` serves the configured content key — `-cenckey` when set, otherwise the
key-id — for the configured `-kid`, and answers 404 for any other key-id. `-kid`
and `-cenckey` may therefore differ.

```sh
# Local development
go run . -kid 39112233445566778899aabbccddeeff -iv 41112233445566778899aabbccddeeff -scheme cbcs -sideport 8081

# Behind a reverse proxy (e.g. Caddy forwarding /clearkey → localhost:8081/clearkey)
go run . -kid 39112233445566778899aabbccddeeff -iv 41112233445566778899aabbccddeeff -scheme cbcs \
         -sideport 8081 -laurl https://moqlivemock.demo.osaas.io/clearkey
```

This serves the `mlm/cmsf/eccp-cbcs` namespace with tracks like `video_400kbps_avc_eccp` (each also offered as a `_locmaf` variant).

#### Commercial DRM (CPIX)

Use `-drmpath` pointing to a config JSON file in the same format as `assets/testdrm/drm_config_test.json`.
Supported systems: Widevine, PlayReady, FairPlay.

```sh
go run . -drmpath ../../assets/testdrm/drm_config_test.json
```

This serves the `mlm/cmsf/drm-{scheme}` namespace with tracks like `video_400kbps_avc_drm` (each also offered as a `_locmaf` variant).

#### Both simultaneously

Both modes can be active at the same time, each with independent encryption keys:

```sh
go run . -drmpath ../../assets/drm/drm_config.json \
         -kid 39112233445566778899aabbccddeeff -iv 41112233445566778899aabbccddeeff -scheme cbcs \
         -sideport 8081 -laurl https://moqlivemock.demo.osaas.io/clearkey
```

This serves three CMSF namespaces: `mlm/cmsf/clear`, `mlm/cmsf/drm-cbcs`, and `mlm/cmsf/eccp-cbcs`. Each catalog carries both the CMAF and the LOCMAF (`_locmaf`) track variants.

#### Subscriber examples

The subscriber uses information from the catalog to make license requests,
so no extra flags are needed except choosing the right namespace and track names:

```sh
# Clear content (default namespace)
go run . -muxout - | ffplay -

# ECCP-protected content
go run . -namespace mlm/cmsf/eccp-cbcs -videoname _eccp -audioname _eccp -muxout - | ffplay -

# DRM-protected content
go run . -namespace mlm/cmsf/drm-cbcs -videoname _drm -audioname _drm -muxout - | ffplay -

# LOC packaging — AVC reframed to AnnexB, AAC reframed to ADTS
go run . -namespace mlm/msf/clear -videoout video.h264 -audioout audio.aac
ffplay video.h264
ffplay audio.aac

# moq-mi packaging — raw moqmi payloads written through unchanged
go run . -namespace mlm/moq-mi/clear -videoout video0.bin -audioout audio0.bin

# LOCMAF variant (inside mlm/cmsf/clear) — select the _locmaf tracks
go run . -namespace mlm/cmsf/clear -videoname _avc_locmaf -audioname _aac_locmaf -muxout - | ffplay -
```

### LOCMAF test assets and round-trip tooling

The reference test-asset generator (golden-vector corpus) and the round-trip
fidelity/overhead tool moved out of this repository together with the codec.
They now live in the `locmaf` CLI in the
[github.com/Eyevinn/locmaf](https://github.com/Eyevinn/locmaf) module; see that
repository for usage.

## Metrics

With `-sideport`, mlmpub serves Prometheus metrics at `/metrics` on the side server:

| Metric | Labels | Value |
|--------|--------|-------|
| `mlmpub_clients_today` | | client addresses that have got a media or subtitle track since midnight UTC |
| `mlmpub_feature_clients_today` | `packaging`, `protection` | the same, for tracks with a packaging and protection |
| `mlmpub_sessions_active`, `mlmpub_sessions_total` | `version`, `transport` | MoQ sessions, now and in total |
| `mlmpub_subscriptions_active` | `namespace`, `track` | subscriptions now to media and subtitle tracks |
| `mlmpub_subscriptions_total` | `namespace`, `track` | accepted subscriptions, including to catalogs |
| `mlmpub_requests_rejected_total` | `type`, `reason` | rejected requests |
| `mlmpub_objects_sent_total`, `mlmpub_bytes_sent_total` | `packaging`, `media` | media and subtitle objects sent, and their payload bytes |

- `packaging` is `cmaf`, `locmaf`, `loc` or `moqmi`, `protection` is `none`, `drm` or `eccp`, and `media` is `video`,
  `audio` or `subtitles`.
- A client is an IP address, so people behind the same address count as one. mlmpub keeps only hashes of the addresses
  for these counts, and only until midnight UTC. A restart starts the count of the day again.
- The usual Go runtime and process metrics are there too.

[moqlivemock-usage.json](deployment/grafana/moqlivemock-usage.json) is a Grafana dashboard for these metrics. Import it
and choose a Prometheus data source that scrapes `/metrics`. Prometheus keeps data for 15 days by default. Start it with,
for example, `--storage.tsdb.retention.time=400d` to follow the usage for longer.

## QUIC / WebTransport Configuration

Since `quic-go` v0.59.0 and `webtransport-go` v0.10.0, the QUIC config must enable
`EnableStreamResetPartialDelivery` in addition to `EnableDatagrams`. Without it,
WebTransport connections will fail with `ERR_METHOD_NOT_SUPPORTED` in the browser.

For WebTransport servers, `webtransport.ConfigureHTTP3Server(h3Server)` must also be
called before serving connections. This sets the `ENABLE_WEBTRANSPORT` HTTP/3 setting
that browsers require during the WebTransport handshake.

Example QUIC config:

```go
&quic.Config{
    EnableDatagrams:                  true,
    EnableStreamResetPartialDelivery: true,
}
```

### Stream priorities

mlmpub gives each kind of track its own publisher priority, lower first: the
catalog 0, audio and subtitles 64, and video 128. Over raw QUIC, moqtransport
hands these to quic-go (v0.62.0 and later) as RFC 9218 urgencies below those
of the control and request streams, so when the link is short the catalog goes
first and audio and subtitles go ahead of video. mlmrel keeps each object's
priority when it forwards it.

The reduction takes the top two bits of a priority, so priorities 64 apart are
always scheduled apart and closer ones may not be. Subscriber priority is not
used. WebTransport sessions, and so browser playback, are not scheduled yet:
webtransport-go has no stream priority to pass them to.

## Development

Use plain Go environment, with go 1.25 or later.
The Makefile helps out with some tasks.

## Contributing

See [CONTRIBUTING](CONTRIBUTING.md)

## License

This project is licensed under the MIT License, see [LICENSE](LICENSE).
Some code is based on [moqtransport][moqtransport which is also licensed under MIT]

# Support

Join our [community on Slack](http://slack.streamingtech.se) where you can post any questions regarding any of our open source projects. Eyevinn's consulting business can also offer you:

- Further development of this component
- Customization and integration of this component into your platform
- Support and maintenance agreement

Contact [sales@eyevinn.se](mailto:sales@eyevinn.se) if you are interested.

# About Eyevinn Technology

[Eyevinn Technology](https://www.eyevinntechnology.se) is an independent consultant firm specialized in video and streaming. Independent in a way that we are not commercially tied to any platform or technology vendor. As our way to innovate and push the industry forward we develop proof-of-concepts and tools. The things we learn and the code we write we share with the industry in [blogs](https://dev.to/video) and by open sourcing the code we have written.

Want to know more about Eyevinn and how it is to work here. Contact us at work@eyevinn.se!

[moqt]: https://datatracker.ietf.org/doc/draft-ietf-moq-transport/
[MSF]: https://datatracker.ietf.org/doc/html/draft-ietf-moq-msf-02
[CMSF]: https://datatracker.ietf.org/doc/html/draft-ietf-moq-cmsf-00
[LOC]: https://datatracker.ietf.org/doc/draft-ietf-moq-loc/
[RFC9626]: https://www.rfc-editor.org/rfc/rfc9626
[moq-mi]: https://datatracker.ietf.org/doc/html/draft-cenzano-moq-media-interop
[moqtransport]: https://github.com/Eyevinn/moqtransport
[warp-player]: https://github.com/Eyevinn/warp-player
[interop-runner]: https://github.com/englishm/moq-interop-runner
