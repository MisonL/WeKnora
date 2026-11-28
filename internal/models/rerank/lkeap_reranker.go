package rerank

import (
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/api/tencentlkeap"
	modelruntime "github.com/Tencent/WeKnora/internal/models/runtime"
	"github.com/Tencent/WeKnora/internal/utils"
)

// Tencent action defaults retained for existing callers.
const (
	LKEAPRerankEndpoint     = tencentlkeap.LKEAPRerankEndpoint
	LKEAPDefaultRegion      = tencentlkeap.LKEAPDefaultRegion
	LKEAPDefaultRerankModel = tencentlkeap.LKEAPDefaultRerankModel
)

// Test composition may route the action SDK to a local stand-in.
var lkeapEndpoint, lkeapScheme = LKEAPRerankEndpoint, "HTTPS"

func newLKEAPClient(config *RerankerConfig, resolved *modelruntime.Resolved) (api.Reranker, error) {
	secret := strings.TrimSpace(config.AppSecret)
	if secret == "" {
		secret = config.ExtraConfig["secret_key"]
	}
	if secret == "" {
		return nil, fmt.Errorf("secret_id and secret_key are required for LKEAP rerank (set API Key and Secret Key)")
	}
	if strings.HasPrefix(secret, utils.EncPrefix) {
		return nil, fmt.Errorf("secret key could not be decrypted (SYSTEM_AES_KEY missing or rotated): re-enter the LKEAP Secret Key")
	}
	return tencentlkeap.New(
		tencentlkeap.Config{
			SecretID:  config.APIKey,
			SecretKey: secret,
			Region:    config.ExtraConfig["region"],
			Model:     resolved.RemoteModel,
			Endpoint:  lkeapEndpoint,
			Scheme:    lkeapScheme,
		},
	)
}
