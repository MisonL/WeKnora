package rerank

import (
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/api/volcengineknowledge"
	modelruntime "github.com/Tencent/WeKnora/internal/models/runtime"
	"github.com/Tencent/WeKnora/internal/utils"
)

const (
	volcengineRerankDefaultModel       = volcengineknowledge.DefaultModel
	volcengineRerankDefaultRegion      = volcengineknowledge.DefaultRegion
	volcengineRerankDefaultInstruction = volcengineknowledge.DefaultInstruction
)

func newVolcengineClient(config *RerankerConfig, resolved *modelruntime.Resolved) (api.Reranker, error) {
	secret := strings.TrimSpace(config.AppSecret)
	if secret == "" {
		secret = config.ExtraConfig["secret_key"]
	}
	if secret == "" {
		return nil, fmt.Errorf("access key and secret key are required for Volcengine rerank")
	}
	if strings.HasPrefix(secret, utils.EncPrefix) {
		return nil, fmt.Errorf("secret key could not be decrypted (SYSTEM_AES_KEY missing or rotated): re-enter the Volcengine Secret Key")
	}
	return volcengineknowledge.New(
		volcengineknowledge.Config{
			AccessKey:   config.APIKey,
			SecretKey:   secret,
			BaseURL:     resolved.BaseURL,
			Model:       resolved.RemoteModel,
			Region:      config.ExtraConfig["region"],
			Instruction: config.ExtraConfig["instruction"],
			Client: newRerankHTTPClient(
				30 * time.Second,
			),
		},
	)
}
