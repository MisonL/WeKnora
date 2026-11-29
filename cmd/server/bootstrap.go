// Bootstrap-time hooks that run after the DI container is built but
// before the HTTP server starts listening. These are deliberately
// best-effort: any failure here only warns and does NOT abort startup.
// The reasoning is that an operator running with a misconfigured env
// var should still be able to bring the server up (and fix the issue
// from the running instance) rather than have a typo brick the deploy.
package main

import (
	"context"
	"os"
	"strings"

	"go.uber.org/dig"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// bootstrapEnvVar names the email that may be promoted to system
// administrator on registration, together with the shared secret in
// service.BootstrapSystemAdminTokenEnv.
//
// There is deliberately no startup promotion: registration does not verify
// mailbox ownership, so a stored account with a matching email proves nothing
// about who created it. Promoting it at boot would hand the platform to
// whoever claimed the address first. Promotion therefore happens only at
// sign-up, when the registrant also presents the configured token.
const bootstrapEnvVar = service.BootstrapSystemAdminEmailEnv

// runStartupBootstrap consults the env and applies any one-shot
// bootstrap actions. Currently it only handles system-admin promotion;
// future bootstrap steps (default model seeding, etc.) can be added
// here as additional dig.Invoke calls.
func runStartupBootstrap(c *dig.Container) {
	ctx := context.Background()

	// Legacy hash repair for migration 000065 placeholder rows. Invoked each
	// startup but short-circuits with a cheap EXISTS once every row is
	// backfilled (no api_key decryption on the steady-state path).
	if err := c.Invoke(func(apiKeySvc interfaces.TenantAPIKeyService) {
		if n, err := apiKeySvc.BackfillMissingKeyHashes(ctx); err != nil {
			logger.Warnf(ctx, "[bootstrap] tenant api key hash backfill failed: %v", err)
		} else if n > 0 {
			logger.Infof(ctx, "[bootstrap] backfilled %d legacy tenant api key hash(es)", n)
		}
	}); err != nil {
		logger.Warnf(ctx, "[bootstrap] failed to resolve TenantAPIKeyService: %v", err)
	}

	email := strings.TrimSpace(os.Getenv(bootstrapEnvVar))
	if email == "" {
		return
	}
	if strings.TrimSpace(os.Getenv(service.BootstrapSystemAdminTokenEnv)) == "" {
		logger.Warnf(ctx,
			"[bootstrap] %s=%s is set but %s is empty; registration will not promote anyone to system admin",
			bootstrapEnvVar, email, service.BootstrapSystemAdminTokenEnv)
	}
	logger.Infof(ctx,
		"[bootstrap] system-admin bootstrap is applied at registration: the account registering %s must also present %s",
		email, service.BootstrapSystemAdminTokenEnv)
}
