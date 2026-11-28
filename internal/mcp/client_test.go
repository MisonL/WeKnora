package mcp

import (
	"errors"
	"fmt"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/mark3labs/mcp-go/client/transport"
)

func TestAsOAuthRequired(t *testing.T) {
	t.Run("nil error", func(t *testing.T) {
		if got := asOAuthRequired(nil); got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})

	t.Run("401 with RFC 9728 metadata is treated as OAuth required", func(t *testing.T) {
		meta := "https://example.com/.well-known/oauth-protected-resource"
		err := fmt.Errorf("wrap: %w", &transport.AuthorizationRequiredError{ResourceMetadataURL: meta})
		got := asOAuthRequired(err)
		if got == nil {
			t.Fatal("expected non-nil OAuthRequiredError")
		}
		if got.MetadataURL != meta {
			t.Errorf("MetadataURL = %q, want %q", got.MetadataURL, meta)
		}
	})

	t.Run("bare 401 without metadata is NOT OAuth required", func(t *testing.T) {
		err := &transport.AuthorizationRequiredError{ResourceMetadataURL: ""}
		if got := asOAuthRequired(err); got != nil {
			t.Fatalf("got %v, want nil (bare 401 should not suggest OAuth)", got)
		}
	})

	t.Run("unrelated error is ignored", func(t *testing.T) {
		if got := asOAuthRequired(errors.New("connection refused")); got != nil {
			t.Fatalf("got %v, want nil", got)
		}
	})
}

func TestApplyAuthHeaders(t *testing.T) {
	tests := []struct {
		name string
		ac   *types.MCPAuthConfig
		want map[string]string
	}{
		{
			name: "nil config injects nothing",
			ac:   nil,
			want: map[string]string{},
		},
		{
			name: "api_key uses default X-API-Key header",
			ac:   &types.MCPAuthConfig{AuthType: types.MCPAuthAPIKey, APIKey: "k1"},
			want: map[string]string{"X-API-Key": "k1"},
		},
		{
			name: "api_key honors custom header name (e.g. raw token in Authorization)",
			ac: &types.MCPAuthConfig{
				AuthType:     types.MCPAuthAPIKey,
				APIKey:       "f7bfde",
				APIKeyHeader: "Authorization",
			},
			want: map[string]string{"Authorization": "f7bfde"},
		},
		{
			name: "bearer adds Bearer prefix",
			ac:   &types.MCPAuthConfig{AuthType: types.MCPAuthBearer, Token: "t1"},
			want: map[string]string{"Authorization": "Bearer t1"},
		},
		{
			name: "selected strategy is exclusive — stale token is not emitted",
			ac: &types.MCPAuthConfig{
				AuthType: types.MCPAuthAPIKey,
				APIKey:   "k1",
				Token:    "stale",
			},
			want: map[string]string{"X-API-Key": "k1"},
		},
		{
			name: "empty AuthType keeps legacy behavior (infer from fields)",
			ac: &types.MCPAuthConfig{
				AuthType: types.MCPAuthNone,
				APIKey:   "k1",
				Token:    "t1",
			},
			want: map[string]string{"X-API-Key": "k1", "Authorization": "Bearer t1"},
		},
		{
			name: "custom headers are always layered on top",
			ac: &types.MCPAuthConfig{
				AuthType:      types.MCPAuthBearer,
				Token:         "t1",
				CustomHeaders: map[string]string{"X-Trace": "abc"},
			},
			want: map[string]string{"Authorization": "Bearer t1", "X-Trace": "abc"},
		},
		{
			name: "oauth strategy emits no static header (handled elsewhere)",
			ac:   &types.MCPAuthConfig{AuthType: types.MCPAuthOAuth, Token: "ignored"},
			want: map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			headers := map[string]string{}
			applyAuthHeaders(headers, tt.ac)
			if len(headers) != len(tt.want) {
				t.Fatalf("header count = %d, want %d (%v)", len(headers), len(tt.want), headers)
			}
			for k, v := range tt.want {
				if headers[k] != v {
					t.Errorf("header[%q] = %q, want %q", k, headers[k], v)
				}
			}
		})
	}
}

func TestMCPTextPreview(t *testing.T) {
	got := mcpTextPreview("hello\nworld", 80)
	if got != "hello world" {
		t.Fatalf("newlines: got %q", got)
	}
	got = mcpTextPreview("一二三四五", 3)
	if got != "一二三..." {
		t.Fatalf("truncate: got %q", got)
	}
}

// A header whose value is still ciphertext (SYSTEM_AES_KEY rotated/missing)
// must be dropped before the request is built: sending ciphertext as the
// credential authenticates with garbage and looks like a wrong key upstream.
func TestApplyAuthHeadersDropsCiphertextValues(t *testing.T) {
	headers := map[string]string{}
	applyAuthHeaders(headers, &types.MCPAuthConfig{
		AuthType: types.MCPAuthAPIKey,
		APIKey:   "enc:v1:AAAA",
		CustomHeaders: map[string]string{
			"X-Session": "enc:v1:BBBB",
			"X-Trace":   "plain",
		},
	})
	if _, ok := headers["X-API-Key"]; ok {
		t.Fatal("ciphertext API key must not be sent as a header")
	}
	if _, ok := headers["X-Session"]; ok {
		t.Fatal("ciphertext custom header must not be sent")
	}
	if headers["X-Trace"] != "plain" {
		t.Fatalf("non-secret header = %q, want plain", headers["X-Trace"])
	}
}

// svc.Headers is encrypted at rest like custom_headers. A service without an
// AuthConfig took the early return and never reached the ciphertext cleanup,
// so an undecryptable header was sent upstream. The cleanup must not depend on
// AuthConfig being present.
func TestApplyAuthHeadersDropsCiphertextWhenAuthConfigAbsent(t *testing.T) {
	headers := map[string]string{"X-Session": "enc:v1:BBBB", "X-Trace": "plain"}
	applyAuthHeaders(headers, nil)

	if _, ok := headers["X-Session"]; ok {
		t.Fatal("ciphertext service header must not be sent")
	}
	if headers["X-Trace"] != "plain" {
		t.Fatalf("non-secret header = %q, want plain", headers["X-Trace"])
	}
}
