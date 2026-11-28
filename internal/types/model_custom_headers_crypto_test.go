package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// CustomHeaders can carry gateway credentials (Authorization, X-API-Key,
// session cookies). Value must encrypt them without mutating the live config,
// and Scan must return them as plaintext to the request path.
func TestModelParametersCustomHeaderSecretsEncrypted(t *testing.T) {
	withAESKey(t, testAESKey32)
	params := ModelParameters{
		CustomHeaders: map[string]string{
			"Authorization": "Bearer header-secret",
			"X-API-Key":     "header-api-key",
			"X-Trace-Id":    "trace-123",
		},
	}

	raw, err := params.Value()
	require.NoError(t, err)
	encoded := string(raw.([]byte))
	assert.NotContains(t, encoded, "Bearer header-secret")
	assert.NotContains(t, encoded, "header-api-key")
	assert.Contains(t, encoded, `"X-Trace-Id":"trace-123"`, "non-secret headers stay readable")
	assert.Equal(t, "Bearer header-secret", params.CustomHeaders["Authorization"],
		"Value must not rewrite the caller's map with ciphertext")

	var stored map[string]any
	require.NoError(t, json.Unmarshal(raw.([]byte), &stored))
	headers := stored["custom_headers"].(map[string]any)
	assert.NotEmpty(t, headers["Authorization"])

	var loaded ModelParameters
	require.NoError(t, loaded.Scan(raw.([]byte)))
	assert.Equal(t, "Bearer header-secret", loaded.CustomHeaders["Authorization"])
	assert.Equal(t, "header-api-key", loaded.CustomHeaders["X-API-Key"])
	assert.Equal(t, "trace-123", loaded.CustomHeaders["X-Trace-Id"])
}

func TestModelParametersCustomHeadersAcceptLegacyPlaintext(t *testing.T) {
	withAESKey(t, testAESKey32)
	legacy := []byte(`{"custom_headers":{"Authorization":"Bearer legacy","X-Trace-Id":"t"}}`)

	var loaded ModelParameters
	require.NoError(t, loaded.Scan(legacy))
	assert.Equal(t, "Bearer legacy", loaded.CustomHeaders["Authorization"])
	assert.Equal(t, "t", loaded.CustomHeaders["X-Trace-Id"])
}
