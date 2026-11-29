package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// The events route is anonymous (the publish token is public), so an unbounded
// body here is one visitor request buffering as much memory as the process will
// give it. It must stop at the small visitor cap.
func TestEmbedRelayWebhookEventCapsVisitorBody(t *testing.T) {
	ch := embedChatTestChannel()
	body := `{"type":"message_sent","content":"` + strings.Repeat("x", 1<<20) + `"}`
	counter := &countingReader{r: strings.NewReader(body)}
	c, _ := embedChatRequest(t, counter, ch)
	c.Request.Method = http.MethodPost
	c.Params = append(c.Params, gin.Param{Key: "session_id", Value: embedChatTestSessionID})

	h := newEmbedChatTestHandler(ch)
	h.EmbedRelayWebhookEvent(c)

	if counter.n > embedSmallJSONMaxBytes+4096 {
		t.Fatalf("read %d bytes, want at most cap+slack (%d)", counter.n, embedSmallJSONMaxBytes+4096)
	}
}
