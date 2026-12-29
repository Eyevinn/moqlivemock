package pub

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Eyevinn/moqtransport"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/Eyevinn/moqlivemock/internal"
	"github.com/Eyevinn/moqlivemock/internal/testconn"
)

// TestMetrics runs a session against a Handler and checks what it counts.
func TestMetrics(t *testing.T) {
	asset, err := internal.LoadAsset("../../assets/test10s", 1, 1)
	require.NoError(t, err)
	require.NoError(t, asset.AddSubtitleTracks([]string{"en"}, nil))
	const (
		video    = "video_400kbps_avc"
		audio    = "audio_monotonic_128kbps_aac"
		subtitle = "subs_wvtt_en"
	)
	cmsf := []string{"mlm", "cmsf", "clear"}
	loc := []string{"mlm", "msf", "clear"}
	mi := []string{"mlm", "moq-mi", "clear"}
	cmsfCatalog, err := asset.GenCMAFCatalogEntry("mlm/cmsf/clear", internal.ProtectionNone, 0)
	require.NoError(t, err)
	locCatalog, err := asset.GenLOCCatalogEntry(0)
	require.NoError(t, err)
	namespaces := []NamespaceEntry{
		{Namespace: cmsf, Catalog: cmsfCatalog, Packaging: "cmaf"},
		{Namespace: loc, Catalog: locCatalog, Packaging: "loc"},
		{Namespace: mi, Packaging: "moqmi", MoqMITracks: MoqMITrackMap{"video0": video, "audio0": audio}},
	}

	for _, alpn := range moqtransport.SupportedALPNs() {
		t.Run(alpn, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := NewMetrics(prometheus.NewRegistry(), namespaces)
				h := &Handler{Namespaces: namespaces, Asset: asset, Logfh: io.Discard, Metrics: m}
				sConn, cConn := testconn.PairALPN(alpn)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				go h.Handle(internal.ContextWithClientIP(ctx, "192.0.2.1"), sConn)
				client := &moqtransport.Session{}
				require.NoError(t, client.Run(t.Context(), cConn))

				tracks := []struct {
					namespace                    []string
					track, packaging, mediaLabel string
				}{
					{cmsf, video, "cmaf", "video"},
					{cmsf, video + "_locmaf", "locmaf", "video"},
					{cmsf, subtitle, "cmaf", "subtitles"},
					{loc, audio, "loc", "audio"},
					{mi, "video0", "moqmi", "video"},
				}
				type key struct{ packaging, media string }
				var mu sync.Mutex // Protects got.
				got := map[key][2]float64{}
				for _, tr := range tracks {
					remote, err := client.Subscribe(t.Context(), tr.namespace, tr.track)
					require.NoError(t, err)
					k := key{tr.packaging, tr.mediaLabel}
					go func() {
						for {
							obj, err := remote.ReadObject(t.Context())
							if err != nil {
								return
							}
							mu.Lock()
							v := got[k]
							got[k] = [2]float64{v[0] + 1, v[1] + float64(len(obj.Payload))}
							mu.Unlock()
						}
					}()
				}
				_, err := client.Subscribe(t.Context(), cmsf, "catalog")
				require.NoError(t, err)
				_, err = client.Subscribe(t.Context(), interopNamespace, "chosen-by-the-client")
				require.NoError(t, err)
				for _, wrong := range []struct {
					namespace []string
					track     string
				}{{[]string{"no", "such"}, "x"}, {cmsf, "x"}, {mi, "catalog"}} {
					_, err = client.Subscribe(t.Context(), wrong.namespace, wrong.track)
					require.Error(t, err)
				}
				_, err = client.Fetch(t.Context(), cmsf, video,
					moqtransport.AbsoluteRange(moqtransport.Location{Group: 1}, moqtransport.Location{Group: 1}))
				require.Error(t, err)
				time.Sleep(3500 * time.Millisecond)
				synctest.Wait()

				mu.Lock()
				defer mu.Unlock()
				value := func(c prometheus.Collector) float64 { return testutil.ToFloat64(c) }
				require.Equal(t, 1.0, value(m.sessions.WithLabelValues(alpn, "quic")))
				require.Equal(t, 1.0, value(m.sessionsActive.WithLabelValues(alpn, "quic")))
				for _, tr := range tracks {
					ns := internal.NamespaceString(tr.namespace)
					require.Equal(t, 1.0, value(m.subs.WithLabelValues(ns, tr.track)), tr.track)
					require.Equal(t, 1.0, value(m.subsActive.WithLabelValues(ns, tr.track)), tr.track)
					k := key{tr.packaging, tr.mediaLabel}
					require.Positive(t, got[k][0], "%v", k)
					require.Equal(t, got[k][0], value(m.objects.WithLabelValues(k.packaging, k.media)), "%v", k)
					require.Equal(t, got[k][1], value(m.bytes.WithLabelValues(k.packaging, k.media)), "%v", k)
				}
				require.Equal(t, 1.0, value(m.subs.WithLabelValues("mlm/cmsf/clear", "catalog")))
				require.Equal(t, 1.0, value(m.subs.WithLabelValues("moq-test/interop", "any")))
				require.Equal(t, 1.0, value(m.rejected.WithLabelValues("subscribe", "unknown_namespace")))
				require.Equal(t, 1.0, value(m.rejected.WithLabelValues("subscribe", "unknown_track")))
				require.Equal(t, 1.0, value(m.rejected.WithLabelValues("subscribe", "no_catalog")))
				require.Equal(t, 1.0, value(m.rejected.WithLabelValues("fetch", "not_catalog")))
				require.NoError(t, testutil.CollectAndCompare(m.clients, strings.NewReader(`
# HELP mlmpub_clients_today Number of client addresses that have got a media or subtitle track since midnight UTC.
# TYPE mlmpub_clients_today gauge
mlmpub_clients_today 1
`), "mlmpub_clients_today"))

				_ = cConn.CloseWithError(0, "")
				_ = sConn.CloseWithError(0, "")
				time.Sleep(2 * time.Second)
				synctest.Wait()
				require.Zero(t, value(m.sessionsActive.WithLabelValues(alpn, "quic")))
				for _, tr := range tracks {
					ns := internal.NamespaceString(tr.namespace)
					require.Zero(t, value(m.subsActive.WithLabelValues(ns, tr.track)), tr.track)
				}
			})
		})
	}
}

// TestMetricsLabelsAreBounded: a client cannot add time series with names it
// makes up.
func TestMetricsLabelsAreBounded(t *testing.T) {
	m := NewMetrics(prometheus.NewRegistry(), nil)
	before := testutil.CollectAndCount(m.rejected)
	require.Positive(t, before)
	for reqType, reasons := range rejections {
		for _, reason := range reasons {
			m.reject(reqType, reason)
		}
	}
	require.Equal(t, before, testutil.CollectAndCount(m.rejected))
}

func TestDailyClients(t *testing.T) {
	now := time.Date(2026, 12, 29, 23, 59, 0, 0, time.UTC)
	d := newDailyClients()
	d.now = func() time.Time { return now }
	cmaf, eccp := feature{"cmaf", "none"}, feature{"cmaf", "eccp"}
	d.add("192.0.2.1", cmaf)
	d.add("192.0.2.1", cmaf)
	d.add("192.0.2.1", eccp)
	d.add("2001:db8::1", cmaf)
	expect := func(want string) {
		t.Helper()
		require.NoError(t, testutil.CollectAndCompare(d, strings.NewReader(want)))
	}
	const allHeader = `
# HELP mlmpub_clients_today Number of client addresses that have got a media or subtitle track since midnight UTC.
# TYPE mlmpub_clients_today gauge
mlmpub_clients_today `
	expect(`
# HELP mlmpub_feature_clients_today Number of client addresses that have got ` +
		`a track with a packaging and protection since midnight UTC.
# TYPE mlmpub_feature_clients_today gauge
mlmpub_feature_clients_today{packaging="cmaf",protection="eccp"} 1
mlmpub_feature_clients_today{packaging="cmaf",protection="none"} 2
` + allHeader + "2\n")

	now = now.Add(time.Minute)
	expect(allHeader + "0\n")

	d.maxEntries = 3
	for _, ip := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"} {
		d.add(ip, cmaf)
	}
	require.Equal(t, 3, d.entries)
}
