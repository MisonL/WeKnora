package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

type createEmbedChannelRepo struct {
	interfaces.EmbedChannelRepository
	created *types.EmbedChannel
}

func (r *createEmbedChannelRepo) Create(_ context.Context, ch *types.EmbedChannel) error {
	cp := *ch
	r.created = &cp
	return nil
}

func TestEmbedVisitorBindingSignature(t *testing.T) {
	const secret = "evs_test_secret"
	sig := EmbedVisitorBindingSignature(secret, "customer-a")
	if sig == "" {
		t.Fatal("signature is empty")
	}
	if err := VerifyEmbedVisitorBindingSignature(secret, "customer-a", sig); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := VerifyEmbedVisitorBindingSignature(secret, "customer-b", sig); !errors.Is(err, ErrEmbedVisitorSignatureInvalid) {
		t.Fatalf("signature for another visitor: err = %v, want ErrEmbedVisitorSignatureInvalid", err)
	}
	if err := VerifyEmbedVisitorBindingSignature("", "customer-a", sig); !errors.Is(err, ErrEmbedVisitorBindingUnavailable) {
		t.Fatalf("missing channel secret: err = %v, want ErrEmbedVisitorBindingUnavailable", err)
	}
	if err := VerifyEmbedVisitorBindingSignature(secret, "customer-a", ""); !errors.Is(err, ErrEmbedVisitorSignatureInvalid) {
		t.Fatalf("missing signature: err = %v, want ErrEmbedVisitorSignatureInvalid", err)
	}
	if err := VerifyEmbedVisitorBindingSignature(secret, "customer-a", "not-hex"); !errors.Is(err, ErrEmbedVisitorSignatureInvalid) {
		t.Fatalf("malformed signature: err = %v, want ErrEmbedVisitorSignatureInvalid", err)
	}
}

func TestEmbedChannelCreateGeneratesVisitorBindingSecret(t *testing.T) {
	repo := &createEmbedChannelRepo{}
	svc := &embedChannelService{
		repo: repo,
		agentService: &stubAgentForEmbed{
			agent: &types.CustomAgent{ID: "agent-1", TenantID: 42},
		},
	}
	enabled := true
	ch, _, err := svc.Create(context.Background(), 42, "agent-1", &types.EmbedChannel{
		Name:    "Portal",
		Enabled: enabled,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if !strings.HasPrefix(ch.VisitorBindingSecret, "evs_") {
		t.Fatalf("VisitorBindingSecret = %q, want evs_ prefix", ch.VisitorBindingSecret)
	}
	if repo.created == nil || repo.created.VisitorBindingSecret != ch.VisitorBindingSecret {
		t.Fatalf("visitor binding secret was not persisted: %#v", repo.created)
	}
}

func TestEmbedChannelUpdateRotatesVisitorBindingSecret(t *testing.T) {
	repo := &stubEmbedChannelRepo{
		ch: &types.EmbedChannel{ID: "ch-1", TenantID: 42, AgentID: "agent-1", VisitorBindingSecret: "evs_old"},
	}
	svc := &embedChannelService{repo: repo}
	rotated := "evs_new"
	if _, err := svc.Update(context.Background(), 42, "ch-1", &types.EmbedChannelUpdate{
		VisitorBindingSecret: &rotated,
	}); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if repo.ch.VisitorBindingSecret != "evs_new" {
		t.Fatalf("persisted secret = %q, want evs_new", repo.ch.VisitorBindingSecret)
	}
}
