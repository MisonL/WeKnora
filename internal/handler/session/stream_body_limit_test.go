package session

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// StopSession is reachable anonymously through the embed route, and its only
// field is a short message id. Without a cap, a visitor can make the process
// buffer the whole body the proxy forwards.
func TestStopSessionRejectsOversizedBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &Handler{}
	r := gin.New()
	r.POST("/sessions/:session_id/stop", h.StopSession)

	body := `{"message_id":"` + strings.Repeat("x", int(stopSessionMaxBodyBytes)+4096) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/sessions/s-1/stop", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	r.ServeHTTP(w, req)

	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, body = %s; want 413", w.Code, w.Body.String())
	}
}
