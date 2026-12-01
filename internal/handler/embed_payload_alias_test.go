package handler

import (
	"encoding/json"
	"strings"
	"testing"

	sesshandler "github.com/Tencent/WeKnora/internal/handler/session"
)

// encoding/json binds field names with unicode.SimpleFold, so a visitor can
// spell a channel-owned key with a look-alike letter ("Knowledge_base_ids",
// "ſkill_names") and have it bind to the same field. A plain overwrite left the
// alias in the payload and it sorted after the ASCII key, so the alias won when
// the QA handler decoded the (real struct, not a map) request.
func TestPatchEmbedChatPayloadRejectsUnicodeFoldedAliases(t *testing.T) {
	ch := embedChatTestChannel()
	body := `{
		"query":"hi",
		"knowledge_base_ids":["kb-evil"],
		"knowledge_ids":["doc-evil"],
		"skill_names":["evil-skill"],
		"Knowledge_base_ids":["kb-kelvin"],
		"Knowledge_ids":["doc-kelvin"],
		"ſkill_names":["evil-long-s"]
	}`
	patched, err := patchEmbedChatPayload(strings.NewReader(body), ch, true)
	if err != nil {
		t.Fatalf("patch: %v", err)
	}
	var decoded sesshandler.CreateKnowledgeQARequest
	if err := json.Unmarshal(patched, &decoded); err != nil {
		t.Fatalf("decode patched: %v (%s)", err, patched)
	}
	if len(decoded.KnowledgeBaseIDs) != 0 {
		t.Fatalf("KnowledgeBaseIDs = %v, want empty", decoded.KnowledgeBaseIDs)
	}
	if len(decoded.KnowledgeIDs) != 0 {
		t.Fatalf("KnowledgeIDs = %v, want empty", decoded.KnowledgeIDs)
	}
	if len(decoded.SkillNames) != 0 {
		t.Fatalf("SkillNames = %v, want empty", decoded.SkillNames)
	}
	if decoded.AgentID != ch.AgentID {
		t.Fatalf("AgentID = %q, want the channel's %q", decoded.AgentID, ch.AgentID)
	}
}
