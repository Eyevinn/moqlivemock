package internal

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const catalogNS = "example.com/conference"

func TestValidateCatalogNamespace(t *testing.T) {
	for _, ns := range []string{"a", "example.com/live/channel1", strings.Repeat("f/", 31) + "f"} {
		assert.NoError(t, ValidateCatalogNamespace(ns), ns)
	}
	for _, ns := range []string{"", "/a", "a/", "a//b", "/", strings.Repeat("f/", 32) + "f"} {
		assert.Error(t, ValidateCatalogNamespace(ns), ns)
	}
}

func TestParseCatalog(t *testing.T) {
	for _, version := range SupportedMSFVersions {
		payload := `{"version":"` + version + `","tracks":[{"name":"video","packaging":"loc","isLive":true}]}`
		cat, err := ParseCatalog([]byte(payload), catalogNS)
		require.NoError(t, err, version)
		assert.Equal(t, version, cat.Version)
		require.Len(t, cat.Tracks, 1)
	}

	cat, err := ParseCatalog([]byte(`{"version":"draft-02","isComplete":true,"tracks":[]}`), catalogNS)
	require.NoError(t, err, "a broadcast that has ended has an empty tracks array")
	assert.True(t, cat.IsComplete)

	invalid := map[string]string{
		"unsupported version":   `{"version":"draft-03","tracks":[]}`,
		"numeric version":       `{"version":2,"tracks":[]}`,
		"no version":            `{"tracks":[]}`,
		"no tracks":             `{"version":"draft-02"}`,
		"delta update":          `{"generatedAt":1,"deltaUpdate":[{"op":"remove","tracks":[{"name":"a"}]}]}`,
		"track without name":    `{"version":"draft-02","tracks":[{"packaging":"loc"}]}`,
		"empty name":            `{"version":"draft-02","tracks":[{"name":""}]}`,
		"empty namespace":       `{"version":"draft-02","tracks":[{"name":"a","namespace":""}]}`,
		"empty namespace field": `{"version":"draft-02","tracks":[{"name":"a","namespace":"x//y"}]}`,
		"namespace not string":  `{"version":"draft-02","tracks":[{"name":"a","namespace":["x"]}]}`,
		"duplicate name":        `{"version":"draft-02","tracks":[{"name":"a"},{"name":"a"}]}`,
		"duplicate after inheriting": `{"version":"draft-02","tracks":[{"name":"a"},` +
			`{"name":"a","namespace":"` + catalogNS + `"}]}`,
		"not JSON": `catalog`,
	}
	for desc, payload := range invalid {
		_, err := ParseCatalog([]byte(payload), catalogNS)
		assert.Error(t, err, desc)
	}

	_, err = ParseCatalog([]byte(`{"version":"draft-02","tracks":`+
		`[{"name":"a"},{"name":"a","namespace":"other/ns"}]}`), catalogNS)
	assert.NoError(t, err, "the same name in two namespaces is two Full Track Names")
}

func TestIsDeltaUpdate(t *testing.T) {
	assert.True(t, IsDeltaUpdate([]byte(`{"generatedAt":1,"deltaUpdate":[]}`)))
	assert.False(t, IsDeltaUpdate([]byte(`{"version":"draft-02","tracks":[]}`)))
	assert.False(t, IsDeltaUpdate([]byte(`not json`)))
}

// conferenceCatalog is the catalog the delta updates of
// draft-ietf-moq-msf-02 Sections 5.6.4 and 5.6.5 change: a video track in the
// catalog's namespace, and one in example.com/custom to clone.
func conferenceCatalog(t *testing.T) *Catalog {
	t.Helper()
	cat, err := ParseCatalog([]byte(`{
		"version": "draft-02",
		"generatedAt": 1746104600000,
		"tracks": [
			{"name": "video-1080", "packaging": "loc", "isLive": true, "role": "video",
			 "codec": "av01.0.08M.10.0.110.09", "width": 1920, "height": 1080,
			 "framerate": 30, "bitrate": 1500000, "renderGroup": 1},
			{"name": "video-1080", "namespace": "example.com/custom", "packaging": "loc",
			 "isLive": true, "role": "video", "codec": "av01.0.08M.10.0.110.09",
			 "width": 1920, "height": 1080, "framerate": 30, "bitrate": 1500000},
			{"name": "audio", "packaging": "loc", "isLive": true, "role": "audio",
			 "codec": "opus", "samplerate": 48000, "channelConfig": "2", "bitrate": 32000}
		]}`), catalogNS)
	require.NoError(t, err)
	return cat
}

func TestApplyDelta(t *testing.T) {
	base := conferenceCatalog(t)

	// draft-ietf-moq-msf-02 Section 5.6.4.
	cat, err := base.ApplyDelta([]byte(`{
		"generatedAt": 1746104606044,
		"deltaUpdate": [
			{"op": "update", "tracks": [{"parentName": "video-1080", "bitrate": 4000000}]},
			{"op": "add", "tracks": [{"name": "slides", "packaging": "loc", "isLive": true,
				"role": "video", "codec": "av01.0.08M.10.0.110.09", "width": 1920,
				"height": 1080, "framerate": 15, "bitrate": 750000, "renderGroup": 1}]},
			{"op": "clone", "tracks": [{"parentName": "video-1080",
				"parentNamespace": "example.com/custom", "name": "video-720",
				"width": 1280, "height": 720, "bitrate": 600000}]}
		]}`), catalogNS)
	require.NoError(t, err)
	require.Len(t, cat.Tracks, 5)
	assert.Equal(t, int64(1746104606044), *cat.GeneratedAt)
	assert.Equal(t, "draft-02", cat.Version)
	assert.Nil(t, cat.DeltaUpdate)

	updated := cat.Tracks[0]
	assert.Equal(t, "video-1080", updated.Name)
	assert.Empty(t, updated.Namespace)
	assert.Equal(t, 4000000, *updated.Bitrate, "update overrides the field it declares")
	assert.Equal(t, 1920, *updated.Width, "and keeps the others")

	assert.Equal(t, 1500000, *cat.Tracks[1].Bitrate, "update of a name in the catalog's namespace only")
	assert.Equal(t, "slides", cat.Tracks[3].Name)

	clone := cat.Tracks[4]
	assert.Equal(t, "video-720", clone.Name)
	assert.Equal(t, "example.com/custom", clone.Namespace, "a clone inherits its parent's namespace")
	assert.Equal(t, 1280, *clone.Width)
	assert.Equal(t, 600000, *clone.Bitrate)
	assert.Equal(t, "av01.0.08M.10.0.110.09", clone.Codec)
	assert.InDelta(t, 30.0, *clone.Framerate, 0)
	assert.Empty(t, clone.ParentName, "parentName is not a field of the track")

	assert.Len(t, base.Tracks, 3, "the catalog applied to is left as it was")
	assert.Equal(t, 1500000, *base.Tracks[0].Bitrate)

	// draft-ietf-moq-msf-02 Section 5.6.5, adapted to tracks that exist.
	cat, err = cat.ApplyDelta([]byte(`{
		"generatedAt": 1746104606045,
		"deltaUpdate": [{"op": "remove", "tracks": [{"name": "video-1080"}, {"name": "slides"}]}]
		}`), catalogNS)
	require.NoError(t, err)
	var names []string
	for _, tr := range cat.Tracks {
		names = append(names, tr.Namespace+"|"+tr.Name)
	}
	assert.Equal(t, []string{"example.com/custom|video-1080", "|audio", "example.com/custom|video-720"}, names)
}

func TestApplyDeltaRejects(t *testing.T) {
	base := conferenceCatalog(t)
	// delta wraps operations in a delta update that is valid otherwise.
	delta := func(ops string) string { return `{"generatedAt":1,"deltaUpdate":[` + ops + `]}` }
	invalid := map[string]string{
		"not a delta": `{"version":"draft-02","tracks":[]}`,
		"other root field": `{"version":"draft-02","generatedAt":1,"deltaUpdate":` +
			`[{"op":"remove","tracks":[{"name":"audio"}]}]}`,
		"no generatedAt":    `{"deltaUpdate":[{"op":"remove","tracks":[{"name":"audio"}]}]}`,
		"no operations":     delta(``),
		"unknown operation": delta(`{"op":"rename","tracks":[{"name":"audio"}]}`),
		"add existing":      delta(`{"op":"add","tracks":[{"name":"audio","packaging":"loc"}]}`),
		"add existing by explicit namespace": delta(`{"op":"add","tracks":` +
			`[{"name":"audio","namespace":"` + catalogNS + `"}]}`),
		"add without name":      delta(`{"op":"add","tracks":[{"packaging":"loc"}]}`),
		"add bad namespace":     delta(`{"op":"add","tracks":[{"name":"x","namespace":"a//b"}]}`),
		"remove unknown":        delta(`{"op":"remove","tracks":[{"name":"slides"}]}`),
		"remove with a field":   delta(`{"op":"remove","tracks":[{"name":"audio","isLive":false}]}`),
		"update unknown":        delta(`{"op":"update","tracks":[{"parentName":"slides","bitrate":1}]}`),
		"update without parent": delta(`{"op":"update","tracks":[{"bitrate":1}]}`),
		"update onto existing":  delta(`{"op":"update","tracks":[{"parentName":"audio","name":"video-1080"}]}`),
		"clone unknown parent":  delta(`{"op":"clone","tracks":[{"parentName":"slides","name":"x"}]}`),
		"clone without name":    delta(`{"op":"clone","tracks":[{"parentName":"audio"}]}`),
		"clone to existing":     delta(`{"op":"clone","tracks":[{"parentName":"audio","name":"video-1080"}]}`),
		"second operation fails": delta(`{"op":"remove","tracks":[{"name":"audio"}]},` +
			`{"op":"update","tracks":[{"parentName":"audio","bitrate":1}]}`),
	}
	for desc, payload := range invalid {
		_, err := base.ApplyDelta([]byte(payload), catalogNS)
		assert.Error(t, err, desc)
	}
	assert.Len(t, base.Tracks, 3, "a rejected delta update leaves the catalog as it was")
}
