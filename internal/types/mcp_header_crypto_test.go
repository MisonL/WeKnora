package types

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPHeadersValueEncryptsSensitiveHeaders(t *testing.T) {
	withAESKey(t, testAESKey32)
	headers := MCPHeaders{
		"Authorization":   "Bearer header-secret",
		"X-API-Key":       "header-api-key",
		"X-Request-Token": "header-token",
		"X-Client-Secret": "header-secret-value",
		"Accept":          "application/json",
		"X-Trace-ID":      "trace-1",
	}

	raw, err := headers.Value()
	require.NoError(t, err)

	encoded := string(raw.([]byte))
	for _, secret := range []string{
		"header-secret", "header-api-key", "header-token", "header-secret-value",
	} {
		assert.NotContains(t, encoded, secret)
	}
	assert.Contains(t, encoded, "enc:v1:")
	assert.Contains(t, encoded, `"Accept":"application/json"`)
	assert.Contains(t, encoded, `"X-Trace-ID":"trace-1"`)

	// The caller's map must stay plaintext for the live request path.
	assert.Equal(t, "Bearer header-secret", headers["Authorization"])

	var loaded MCPHeaders
	require.NoError(t, loaded.Scan(raw.([]byte)))
	assert.Equal(t, "Bearer header-secret", loaded["Authorization"])
	assert.Equal(t, "header-api-key", loaded["X-API-Key"])
	assert.Equal(t, "header-token", loaded["X-Request-Token"])
	assert.Equal(t, "header-secret-value", loaded["X-Client-Secret"])
	assert.Equal(t, "application/json", loaded["Accept"])
	assert.Equal(t, "trace-1", loaded["X-Trace-ID"])
}

func TestMCPHeadersScanAcceptsLegacyPlaintext(t *testing.T) {
	withAESKey(t, testAESKey32)
	legacy := MCPHeaders{"Authorization": "Bearer legacy", "Accept": "application/json"}
	raw, err := json.Marshal(legacy)
	require.NoError(t, err)

	var loaded MCPHeaders
	require.NoError(t, loaded.Scan(raw))
	assert.Equal(t, "Bearer legacy", loaded["Authorization"])
	assert.Equal(t, "application/json", loaded["Accept"])
}

func TestMCPAuthConfigCustomHeadersEncrypted(t *testing.T) {
	withAESKey(t, testAESKey32)
	cfg := &MCPAuthConfig{
		APIKey: "auth-api-key",
		CustomHeaders: map[string]string{
			"Authorization":    "Bearer custom-secret",
			"X-API-Key":        "custom-api-key",
			"X-Refresh-Token":  "custom-token",
			"X-Signing-Secret": "custom-signing-secret",
			"X-Tenant-Header":  "tenant-7",
		},
	}

	raw, err := cfg.Value()
	require.NoError(t, err)
	encoded := string(raw.([]byte))
	for _, secret := range []string{
		"custom-secret", "custom-api-key", "custom-token", "custom-signing-secret",
	} {
		assert.NotContains(t, encoded, secret)
	}
	assert.Contains(t, encoded, `"X-Tenant-Header":"tenant-7"`, "non-sensitive custom headers are not encrypted")
	assert.Equal(t, "Bearer custom-secret", cfg.CustomHeaders["Authorization"], "Value must not mutate the live config")

	var loaded MCPAuthConfig
	require.NoError(t, loaded.Scan(raw.([]byte)))
	assert.Equal(t, "auth-api-key", loaded.APIKey)
	assert.Equal(t, "Bearer custom-secret", loaded.CustomHeaders["Authorization"])
	assert.Equal(t, "custom-api-key", loaded.CustomHeaders["X-API-Key"])
	assert.Equal(t, "custom-token", loaded.CustomHeaders["X-Refresh-Token"])
	assert.Equal(t, "custom-signing-secret", loaded.CustomHeaders["X-Signing-Secret"])
	assert.Equal(t, "tenant-7", loaded.CustomHeaders["X-Tenant-Header"])
}

func TestMCPAuthConfigCustomHeadersLegacyPlaintext(t *testing.T) {
	withAESKey(t, testAESKey32)
	legacy := []byte(`{"custom_headers":{"Authorization":"Bearer legacy","X-Trace":"abc"}}`)

	var loaded MCPAuthConfig
	require.NoError(t, loaded.Scan(legacy))
	assert.Equal(t, "Bearer legacy", loaded.CustomHeaders["Authorization"])
	assert.Equal(t, "abc", loaded.CustomHeaders["X-Trace"])
}

// Cookie is a standard authentication carrier (session=<credential>); it must
// be encrypted at rest like Authorization.
func TestCookieHeaderIsEncryptedAtRest(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", strings.Repeat("k", 32))
	h := MCPHeaders{"Cookie": "session=secret-value", "X-Trace": "plain"}
	v, err := h.Value()
	if err != nil {
		t.Fatalf("Value: %v", err)
	}
	raw, _ := v.([]byte)
	if strings.Contains(string(raw), "secret-value") {
		t.Fatalf("cookie credential written in plaintext: %s", raw)
	}
	if !strings.Contains(string(raw), "plain") {
		t.Fatalf("non-secret header must stay readable: %s", raw)
	}
}

// Env vars handed to a stdio MCP process routinely carry credentials. They
// live in the same row as encrypted headers and must not be the plaintext
// exception; non-secret process settings stay readable.
func TestMCPEnvVarsEncryptsSensitiveValues(t *testing.T) {
	withAESKey(t, testAESKey32)
	env := MCPEnvVars{
		"SERVICE_TOKEN": "env-token-secret",
		"DB_PASSWORD":   "env-password-secret",
		"MCP_API_KEY":   "env-api-key-secret",
		"LOG_LEVEL":     "debug",
	}
	raw, err := env.Value()
	require.NoError(t, err)
	encoded := string(raw.([]byte))
	for _, secret := range []string{"env-token-secret", "env-password-secret", "env-api-key-secret"} {
		assert.NotContains(t, encoded, secret)
	}
	assert.Contains(t, encoded, "enc:v1:")
	assert.Contains(t, encoded, `"LOG_LEVEL":"debug"`)
	assert.Equal(t, "env-token-secret", env["SERVICE_TOKEN"], "Value must not mutate the live config")

	var loaded MCPEnvVars
	require.NoError(t, loaded.Scan(raw.([]byte)))
	assert.Equal(t, "env-token-secret", loaded["SERVICE_TOKEN"])
	assert.Equal(t, "env-password-secret", loaded["DB_PASSWORD"])
	assert.Equal(t, "env-api-key-secret", loaded["MCP_API_KEY"])
	assert.Equal(t, "debug", loaded["LOG_LEVEL"])
}

func TestMCPEnvVarsScanAcceptsLegacyPlaintext(t *testing.T) {
	withAESKey(t, testAESKey32)
	legacy := []byte(`{"SERVICE_TOKEN":"legacy-plain","LOG_LEVEL":"info"}`)
	var loaded MCPEnvVars
	require.NoError(t, loaded.Scan(legacy))
	assert.Equal(t, "legacy-plain", loaded["SERVICE_TOKEN"])
	assert.Equal(t, "info", loaded["LOG_LEVEL"])
}

// Headers that carry credentials under names the first rule set missed must be
// encrypted too. A value written in plaintext stays readable via the lenient
// decrypt, so widening the rule set only changes what new writes store.
func TestMCPHeadersEncryptsAdditionalCredentialNames(t *testing.T) {
	withAESKey(t, testAESKey32)
	encrypted := map[string]string{
		"X-Access-Key":        "ak-value",
		"X-Private-Key":       "pk-value",
		"X-Passphrase":        "pp-value",
		"DB-Password":         "pw-value",
		"Proxy-Passwd":        "wd-value",
		"X-Credential":        "cred-value",
		"X-Session":           "session-value",
		"Set-Cookie":          "sid=value",
		"X-Aws-Session-Token": "sts-value",
	}
	headers := MCPHeaders{}
	for name, value := range encrypted {
		headers[name] = value
	}
	raw, err := headers.Value()
	require.NoError(t, err)
	encoded := string(raw.([]byte))
	for _, name := range []string{
		"X-Access-Key", "X-Private-Key", "DB-Password", "Proxy-Passwd",
		"X-Credential", "X-Session", "Set-Cookie", "X-Aws-Session-Token",
		"X-Passphrase",
	} {
		assert.NotContains(t, encoded, encrypted[name], "%s carries a credential and must be encrypted", name)
	}
	// Non-credential headers stay readable.
	headers["X-Session-Mode"] = "stateless"
	raw, err = headers.Value()
	require.NoError(t, err)
	assert.Contains(t, string(raw.([]byte)), `"X-Session-Mode":"stateless"`)

	var loaded MCPHeaders
	require.NoError(t, loaded.Scan(raw.([]byte)))
	for name, value := range encrypted {
		assert.Equal(t, value, loaded[name], "%s round-trips", name)
	}
}
