package im

import (
	"context"
	"testing"
)

// Telegram numbers messages per chat, so two channels can legitimately deliver
// message "1" within the dedup window. The key has to name the channel, or the
// second conversation's first message is silently dropped.
func TestDedupScopesMessageIDsToTheirChannel(t *testing.T) {
	s := &Service{}
	ctx := context.Background()

	if s.isDuplicate(ctx, "channel-a", "1") {
		t.Fatal("first delivery in a channel must not be a duplicate")
	}
	if !s.isDuplicate(ctx, "channel-a", "1") {
		t.Fatal("a redelivery in the same channel must be a duplicate")
	}
	if s.isDuplicate(ctx, "channel-b", "1") {
		t.Fatal("the same message id in another channel is a different message")
	}
	if s.isDuplicate(ctx, "channel-a", "2") {
		t.Fatal("a new message id is not a duplicate")
	}
}
