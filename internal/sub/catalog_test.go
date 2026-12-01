package sub

import (
	"testing"

	"github.com/Eyevinn/moqlivemock/internal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func trackNames(cat *internal.Catalog) []string {
	var names []string
	for _, tr := range cat.Tracks {
		names = append(names, tr.Name)
	}
	return names
}

// TestApplyCatalogObject follows a catalog track through its Groups
// (draft-ietf-moq-msf-02 Section 5): Object 0 of a Group is independent, the
// Objects after it are delta updates to it, and an older Group is ignored.
func TestApplyCatalogObject(t *testing.T) {
	h := &Handler{Namespace: []string{"mlm", "msf", "clear"}}
	const (
		full  = `{"version":"draft-02","tracks":[{"name":"video","packaging":"loc","isLive":true}]}`
		add   = `{"generatedAt":2,"deltaUpdate":[{"op":"add","tracks":[{"name":"audio","packaging":"loc","isLive":true}]}]}`
		full2 = `{"version":"draft-02","tracks":[{"name":"video2","packaging":"loc","isLive":true}]}`
	)

	require.Error(t, h.applyCatalogObject(3, 1, []byte(add), "catalog"), "a delta update needs its group's catalog")
	assert.Nil(t, h.currentCatalog())

	require.NoError(t, h.applyCatalogObject(3, 0, []byte(full), "catalog"))
	require.NoError(t, h.applyCatalogObject(3, 1, []byte(add), "catalog update"))
	assert.Equal(t, []string{"video", "audio"}, trackNames(h.currentCatalog()))

	require.Error(t, h.applyCatalogObject(3, 2, []byte(add), "catalog update"), "audio exists already")
	assert.Equal(t, []string{"video", "audio"}, trackNames(h.currentCatalog()), "a rejected update changes nothing")

	require.Error(t, h.applyCatalogObject(4, 0, []byte(`{"version":"draft-03","tracks":[]}`), "catalog"))
	assert.Equal(t, []string{"video", "audio"}, trackNames(h.currentCatalog()))

	require.NoError(t, h.applyCatalogObject(4, 0, []byte(full2), "catalog"))
	assert.Equal(t, []string{"video2"}, trackNames(h.currentCatalog()))
	require.NoError(t, h.applyCatalogObject(3, 0, []byte(full), "catalog"), "an older group is ignored")
	require.NoError(t, h.applyCatalogObject(3, 3, []byte(add), "catalog"), "as are its deltas")
	assert.Equal(t, []string{"video2"}, trackNames(h.currentCatalog()))
	require.Error(t, h.applyCatalogObject(5, 1, []byte(add), "catalog"), "a delta of a group never seen")
}

func TestTrackNamespace(t *testing.T) {
	h := &Handler{Namespace: []string{"mlm", "cmsf", "clear"}}
	assert.Equal(t, []string{"mlm", "cmsf", "clear"}, h.trackNamespace(&internal.Track{Name: "video"}),
		"a track without a namespace inherits the catalog's")
	assert.Equal(t, []string{"other", "ns"}, h.trackNamespace(&internal.Track{Name: "video", Namespace: "other/ns"}),
		"a declared namespace replaces the catalog's")
}
