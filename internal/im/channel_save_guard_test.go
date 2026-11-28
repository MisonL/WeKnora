package im

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A channel update carries the request's whole snapshot and is always an
// update, never an insert. If another request soft-deleted the row while this
// one was in flight, the save must not write the stale snapshot back: GORM's
// Save falls back to INSERT when its UPDATE matches no row, which resurrects a
// deleted channel as a live one, and the snapshot's zero deleted_at is exactly
// the value that lets it happen.
func TestChannelSaveDoesNotResurrectDeletedRow(t *testing.T) {
	db := newLifecycleTestDB(t)
	channel := createLifecycleChannel(t, db, "channel-resurrect", "agent-1")
	svc := newLifecycleTestService(db, nil, "instance-resurrect")
	t.Cleanup(svc.Stop)

	var snapshot IMChannel
	require.NoError(t, db.Where("id = ?", channel.ID).First(&snapshot).Error)
	require.NoError(t, svc.DeleteChannel(channel.ID, channel.TenantID))

	snapshot.Name = "late rename"
	snapshot.Enabled = false
	_ = svc.UpdateChannel(&snapshot)

	var stored IMChannel
	require.NoError(t, db.Unscoped().Where("id = ?", channel.ID).First(&stored).Error)
	require.True(t, stored.DeletedAt.Valid, "a stale save must not resurrect a deleted channel")
	require.NotEqual(t, "late rename", stored.Name)
}

// The save hook derives bot_identity from the credentials (and validates
// session_mode). It must run against the channel being saved, not against an
// empty model: after re-binding a channel to a different bot the row must
// carry the new identity, or the old one keeps occupying the uniqueness
// constraint while the new one looks free.
func TestChannelUpdateRecomputesBotIdentity(t *testing.T) {
	db := newLifecycleTestDB(t)
	channel := createLifecycleChannel(t, db, "channel-rebind", "agent-1")
	channel.Platform = "telegram"
	channel.Credentials = NewCredentialsJSON([]byte(`{"bot_token":"111:aaa"}`))
	require.NoError(t, db.Save(channel).Error)

	svc := newLifecycleTestService(db, nil, "instance-rebind")
	t.Cleanup(svc.Stop)

	var loaded IMChannel
	require.NoError(t, db.Where("id = ?", channel.ID).First(&loaded).Error)
	require.Equal(t, "telegram:111", loaded.BotIdentity)

	loaded.Credentials = NewCredentialsJSON([]byte(`{"bot_token":"222:bbb"}`))
	loaded.Enabled = false
	require.NoError(t, svc.UpdateChannel(&loaded))

	var stored IMChannel
	require.NoError(t, db.Where("id = ?", channel.ID).First(&stored).Error)
	require.Equal(t, "telegram:222", stored.BotIdentity, "a re-bound bot must not keep the old identity")
	require.NotEmpty(t, stored.UpdatedAt)
}
