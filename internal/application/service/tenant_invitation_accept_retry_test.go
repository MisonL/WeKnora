package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// flakyAddMemberService fails AddMember a configurable number of times before
// delegating to the real membership service.
type flakyAddMemberService struct {
	interfaces.TenantMemberService
	failures int
}

func (s *flakyAddMemberService) AddMember(
	ctx context.Context, userID string, tenantID uint64, role types.TenantRole, invitedBy *string,
) (*types.TenantMember, error) {
	if s.failures > 0 {
		s.failures--
		return nil, errors.New("transient membership write failure")
	}
	return s.TenantMemberService.AddMember(ctx, userID, tenantID, role, invitedBy)
}

// A transient AddMember failure must leave the invitation pending so the
// invitee can retry. The old ordering marked the invitation accepted first,
// consuming it while the user never joined the workspace.
func TestInvitationAcceptRetryAfterAddMemberFailure(t *testing.T) {
	invRepo := newFakeInvitationRepo()
	memberSvc, _ := newServiceWithRepo()
	flaky := &flakyAddMemberService{TenantMemberService: memberSvc, failures: 1}
	svc := NewTenantInvitationService(invRepo, flaky, nil)
	ctx := context.Background()

	inv, err := svc.Create(ctx, 1, "u-bob", types.TenantRoleContributor, nil, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := svc.Accept(ctx, inv.ID, "u-bob"); err == nil {
		t.Fatal("first accept must surface the membership write failure")
	}

	row, err := invRepo.GetByID(ctx, inv.ID)
	if err != nil {
		t.Fatalf("load invitation: %v", err)
	}
	if row.Status != types.TenantInvitationStatusPending {
		t.Fatalf("invitation status = %q, want pending after a failed accept", row.Status)
	}

	member, err := svc.Accept(ctx, inv.ID, "u-bob")
	if err != nil {
		t.Fatalf("retry accept: %v", err)
	}
	if member == nil || member.UserID != "u-bob" || member.TenantID != 1 {
		t.Fatalf("unexpected membership after retry: %+v", member)
	}
	row, _ = invRepo.GetByID(ctx, inv.ID)
	if row.Status != types.TenantInvitationStatusAccepted {
		t.Fatalf("invitation status = %q, want accepted", row.Status)
	}
	got, _ := memberSvc.GetMembership(ctx, "u-bob", 1)
	if got == nil {
		t.Fatal("membership row missing after retry")
	}
}

// flakyRevertRepo fails the first N attempts to hand a claimed invitation back
// to pending, standing in for a transient database error on the compensation
// write that follows a failed AddMember.
type flakyRevertRepo struct {
	*fakeInvitationRepo
	failures int
}

func (r *flakyRevertRepo) RevertAcceptedToPending(ctx context.Context, id uint64) error {
	if r.failures > 0 {
		r.failures--
		return errors.New("transient claim-release failure")
	}
	return r.fakeInvitationRepo.RevertAcceptedToPending(ctx, id)
}

// When the membership write and the compensation write both fail, the
// invitation stays claimed. The invitee's retry must finish the interrupted
// accept instead of reporting "no longer pending" forever; the completed row
// must still be distinguishable from an accepted invitation whose member was
// later removed.
func TestInvitationAcceptRetriesAfterTheClaimReleaseAlsoFails(t *testing.T) {
	base := newFakeInvitationRepo()
	repo := &flakyRevertRepo{fakeInvitationRepo: base, failures: 1}
	memberSvc, _ := newServiceWithRepo()
	flaky := &flakyAddMemberService{TenantMemberService: memberSvc, failures: 1}
	svc := NewTenantInvitationService(repo, flaky, nil)
	ctx := context.Background()

	inv, err := svc.Create(ctx, 1, "u-bob", types.TenantRoleContributor, nil, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := svc.Accept(ctx, inv.ID, "u-bob"); err == nil {
		t.Fatal("first accept must surface the membership write failure")
	}
	row, err := base.GetByID(ctx, inv.ID)
	if err != nil {
		t.Fatalf("load invitation: %v", err)
	}
	if row.Status != types.TenantInvitationStatusAccepted || row.RespondedAt != nil {
		t.Fatalf("interrupted claim = status %q responded_at %v, want accepted with no completion time",
			row.Status, row.RespondedAt)
	}

	member, err := svc.Accept(ctx, inv.ID, "u-bob")
	if err != nil {
		t.Fatalf("retry accept after the failed release: %v", err)
	}
	if member == nil || member.UserID != "u-bob" {
		t.Fatalf("unexpected membership after retry: %+v", member)
	}
	row, _ = base.GetByID(ctx, inv.ID)
	if row.Status != types.TenantInvitationStatusAccepted {
		t.Fatalf("status = %q, want accepted", row.Status)
	}
	if row.RespondedAt == nil {
		t.Fatal("a completed accept must record responded_at")
	}
}

// An invitation accepted successfully and later revoked by removing the member
// must not be turned back into a membership by a stale accept retry.
func TestInvitationAcceptDoesNotReAddACompletedMember(t *testing.T) {
	base := newFakeInvitationRepo()
	memberSvc, _ := newServiceWithRepo()
	svc := NewTenantInvitationService(base, memberSvc, nil)
	ctx := context.Background()

	inv, err := svc.Create(ctx, 1, "u-bob", types.TenantRoleContributor, nil, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := svc.Accept(ctx, inv.ID, "u-bob"); err != nil {
		t.Fatalf("accept: %v", err)
	}
	if err := memberSvc.RemoveMember(ctx, "u-bob", 1); err != nil {
		t.Fatalf("remove member: %v", err)
	}
	if _, err := svc.Accept(ctx, inv.ID, "u-bob"); !errors.Is(err, ErrInvitationNotPending) {
		t.Fatalf("second accept = %v, want ErrInvitationNotPending", err)
	}
	if member, _ := memberSvc.GetMembership(ctx, "u-bob", 1); member != nil {
		t.Fatalf("removed member was re-added: %+v", member)
	}
}

// revokeRacingRepo simulates the admin's revoke committing between Accept's
// read and its conditional claim.
type revokeRacingRepo struct {
	*fakeInvitationRepo
}

func (r *revokeRacingRepo) ClaimPendingForAccept(
	ctx context.Context, id uint64,
) error {
	if err := r.fakeInvitationRepo.MarkStatusIfPending(
		ctx, id, types.TenantInvitationStatusRevoked, time.Now()); err != nil {
		return err
	}
	return gormErrRecordNotFound
}

// A revoke that lands first must win outright: the accept must not create a
// membership the administrator just withdrew.
func TestInvitationAcceptLosesToAConcurrentRevoke(t *testing.T) {
	base := newFakeInvitationRepo()
	racing := &revokeRacingRepo{fakeInvitationRepo: base}
	memberSvc, _ := newServiceWithRepo()
	svc := NewTenantInvitationService(racing, memberSvc, nil)
	ctx := context.Background()

	inv, err := svc.Create(ctx, 1, "u-bob", types.TenantRoleContributor, nil, "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	if _, err := svc.Accept(ctx, inv.ID, "u-bob"); !errors.Is(err, ErrInvitationNotPending) {
		t.Fatalf("accept = %v, want ErrInvitationNotPending", err)
	}
	if member, _ := memberSvc.GetMembership(ctx, "u-bob", 1); member != nil {
		t.Fatalf("membership %+v must not exist after the revoke won", member)
	}
	row, _ := base.GetByID(ctx, inv.ID)
	if row.Status != types.TenantInvitationStatusRevoked {
		t.Fatalf("invitation status = %q, want revoked", row.Status)
	}
}
