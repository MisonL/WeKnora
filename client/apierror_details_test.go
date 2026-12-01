package client

import (
	"encoding/json"
	"testing"
)

// The server sends its details nested under the error envelope
// ({"success":false,"error":{"code":2500,"details":{...}}}), so APIError.Details
// has to read that location; the CLI's "stored, reparse instead of re-upload"
// hint depends on the knowledge_id it carries.
func TestAPIErrorDetailsReadsEnvelopePlacement(t *testing.T) {
	body := []byte(`{"success":false,"error":{"code":2500,"message":"stored","details":{"knowledge_id":"kn-1"}}}`)
	err := newAPIError(503, body)
	if err.Code != 2500 {
		t.Fatalf("Code = %d, want 2500", err.Code)
	}
	var got struct {
		KnowledgeID string `json:"knowledge_id"`
	}
	if len(err.Details) == 0 {
		t.Fatal("Details is empty, want the envelope's error.details")
	}
	if uerr := json.Unmarshal(err.Details, &got); uerr != nil {
		t.Fatalf("unmarshal details: %v (%s)", uerr, err.Details)
	}
	if got.KnowledgeID != "kn-1" {
		t.Fatalf("knowledge_id = %q, want kn-1", got.KnowledgeID)
	}
}

// A bare top-level {"code":...,"details":...} body must keep working.
func TestAPIErrorDetailsReadsTopLevel(t *testing.T) {
	err := newAPIError(429, []byte(`{"code":1006,"details":{"knowledge_id":"kn-2"}}`))
	if len(err.Details) == 0 {
		t.Fatal("Details is empty for a top-level details field")
	}
	var got struct {
		KnowledgeID string `json:"knowledge_id"`
	}
	if uerr := json.Unmarshal(err.Details, &got); uerr != nil || got.KnowledgeID != "kn-2" {
		t.Fatalf("details = %s (err %v), want knowledge_id kn-2", err.Details, uerr)
	}
}
