package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// The events route is authenticated against the PATH session (ownership plus
// the signed handle). A body session_id that differs must be refused, otherwise
// a visitor holding their own handle could relay an event as any other session
// in the same channel.
func TestEmbedRelayWebhookEventRejectsBodySessionMismatch(t *testing.T) {
	ch := embedChatTestChannel()
	body := `{"type":"message_sent","session_id":"some-other-session","content":"hi"}`
	c, w := embedChatRequest(t, strings.NewReader(body), ch)
	c.Request.Method = http.MethodPost
	c.Params = append(c.Params, gin.Param{Key: "session_id", Value: embedChatTestSessionID})

	h := newEmbedChatTestHandler(ch)
	h.EmbedRelayWebhookEvent(c)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body: %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "must match the path") {
		t.Fatalf("body = %s, want a session mismatch error", w.Body.String())
	}
}

// A body that repeats the path session is accepted for older clients.
func TestEmbedRelayWebhookEventAcceptsMatchingBodySession(t *testing.T) {
	ch := embedChatTestChannel()
	body := `{"type":"message_sent","session_id":"` + embedChatTestSessionID + `","content":"hi"}`
	c, w := embedChatRequest(t, strings.NewReader(body), ch)
	c.Request.Method = http.MethodPost
	c.Params = append(c.Params, gin.Param{Key: "session_id", Value: embedChatTestSessionID})

	h := newEmbedChatTestHandler(ch)
	h.EmbedRelayWebhookEvent(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
}
