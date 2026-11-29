package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/gin-gonic/gin"
)

// Go's http.Redirect writes the Location URL into an HTML body. The OIDC
// callback hands the browser its tokens in that URL, so an access log that
// keeps redirect bodies keeps the session.
func TestLoggerDoesNotLogRedirectBodies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var logBuf bytes.Buffer
	logger.SetOutput(&logBuf)
	t.Cleanup(func() { logger.SetOutput(os.Stdout) })

	r := gin.New()
	r.Use(Logger())
	r.GET("/api/v1/auth/oidc/callback", func(c *gin.Context) {
		c.Redirect(http.StatusFound, "/#oidc_result="+"b3BhcXVlLXRva2Vu")
	})

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/oidc/callback", nil))

	out := logBuf.String()
	if strings.Contains(out, "oidc_result") || strings.Contains(out, "b3BhcXVlLXRva2Vu") {
		t.Fatalf("redirect body reached the access log: %s", out)
	}
	if !strings.Contains(out, "/api/v1/auth/oidc/callback") || !strings.Contains(out, "302") {
		t.Fatalf("the access log must still record the redirect's path and status: %s", out)
	}
}
