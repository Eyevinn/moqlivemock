package internal

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
