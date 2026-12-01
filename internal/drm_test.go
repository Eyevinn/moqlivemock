package internal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseCENCflagsClearKeySystemIDs checks that the ECCP ClearKey entry is
// signaled with the DASH-IF Clear Key system ID, while its pssh box keeps the
// W3C Common SystemID with the KID.
func TestParseCENCflagsClearKeySystemIDs(t *testing.T) {
	const kid = "39112233-4455-6677-8899-aabbccddeeff"
	drm, err := ParseCENCflags("cbcs", "39112233445566778899aabbccddeeff", "", "41112233445566778899aabbccddeeff",
		"http://localhost:8081/clearkey")
	require.NoError(t, err)
	require.Len(t, drm.ContentProtections, 1)
	ds := drm.ContentProtections[0].DRMSystem
	require.NotNil(t, ds)
	assert.Equal(t, ClearKeySystemID, ds.SystemID)
	assert.True(t, IsClearKeySystemID(ds.SystemID))

	data, err := base64.RawStdEncoding.DecodeString(ds.Pssh)
	require.NoError(t, err)
	box, err := mp4.DecodeBox(0, bytes.NewReader(data))
	require.NoError(t, err)
	pssh, ok := box.(*mp4.PsshBox)
	require.True(t, ok)
	assert.Equal(t, CommonSystemID, pssh.SystemID.String())
	require.Len(t, pssh.KIDs, 1)
	assert.Equal(t, kid, pssh.KIDs[0].String())
}

// TestConfigureDRMFromFileOmitsEmptyURLs checks that a DRM system without a
// certificate URL (Widevine in the test config) signals no certURL, rather
// than an empty URL object, while the others keep theirs.
func TestConfigureDRMFromFileOmitsEmptyURLs(t *testing.T) {
	drm, err := ConfigureDRMFromFile("../assets/testdrm/drm_config_test.json")
	require.NoError(t, err)

	certURLs := map[string]string{}
	for _, cp := range drm.ContentProtections {
		ds := cp.DRMSystem
		require.NotNil(t, ds)
		require.NotNil(t, ds.LaURL, "laURL for %s", ds.SystemID)
		assert.NotEmpty(t, ds.LaURL.URL, "laURL for %s", ds.SystemID)
		if ds.CertURL != nil {
			assert.NotEmpty(t, ds.CertURL.URL, "certURL for %s", ds.SystemID)
			certURLs[ds.SystemID] = ds.CertURL.URL
		}
	}
	assert.NotContains(t, certURLs, drmSystemIDs["widevine"])
	assert.Equal(t, "https://na-fps.ezdrm.com/demo/video/eleisure.cer", certURLs[drmSystemIDs["fairplay"]])

	data, err := json.Marshal(drm.ContentProtections)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "{}")
}
