package storage

import (
	"errors"
	"strings"
	"testing"

	"hexnote/internal/models"
)

func TestApplySectionPatchPreservesDiagramsAndOtherSections(t *testing.T) {
	initial := strings.Join([]string{
		"# Combat Design",
		"",
		"## Overview",
		"",
		"Old overview text.",
		"",
		"```mermaid",
		"graph TD",
		"  %% # Architecture inside mermaid must be ignored",
		"  A[Start] --> B[Hit]",
		"```",
		"",
		"## Architecture",
		"",
		"Old arch line 1.",
		"",
		"### Sub-component",
		"",
		"Sub details.",
		"",
		"## Diagrams",
		"",
		"```bash",
		"# Architecture",
		"echo hello",
		"```",
		"",
		"![Screenshot](/images/ws1/img-shot.png)",
	}, "\n")

	patched := ApplySectionPatch(initial, "## Architecture", "## Architecture\nNew clean architecture with [Hero](ue://asset/Game/BP_Hero).")

	if !strings.Contains(patched, "Old overview text.") {
		t.Error("Overview section was lost")
	}
	if !strings.Contains(patched, "A[Start] --> B[Hit]") {
		t.Error("Mermaid diagram was corrupted")
	}
	if strings.Contains(patched, "Old arch line 1.") || strings.Contains(patched, "Sub details.") {
		t.Error("Old Architecture section body was not replaced")
	}
	if strings.Count(patched, "## Architecture") != 1 {
		t.Errorf("Duplicate Architecture heading found:\n%s", patched)
	}
	if !strings.Contains(patched, "New clean architecture with [Hero](ue://asset/Game/BP_Hero).") {
		t.Error("New Architecture content missing")
	}
	if !strings.Contains(patched, "![Screenshot](/images/ws1/img-shot.png)") {
		t.Error("Diagrams section / image was lost")
	}
	if !strings.Contains(patched, "echo hello") {
		t.Error("Code fence in Diagrams section was corrupted")
	}

	// Patching a non-existent heading appends a new section
	appended := ApplySectionPatch(patched, "### Performance Notes", "Runs at 120 FPS.")
	if !strings.Contains(appended, "### Performance Notes\n\nRuns at 120 FPS.") {
		t.Errorf("Expected new section appended cleanly:\n%s", appended)
	}
}

func TestPatchSectionAndAppendOptimisticLocking(t *testing.T) {
	db := newTestDB(t)
	ws, _ := db.CreateWorkspace("Wiki", "folder-1")
	doc, _ := db.CreateDocument("Combat", "", ws.ID, false)
	doc, _ = db.UpdateDocument(doc.ID, "Combat", "## Overview\n\nInitial.")

	validHash := ContentHash(doc.Content)

	// Stale expectedHash must fail with *models.HashConflictError
	_, err := db.PatchSection(doc.ID, "Overview", "Should fail", "deadbeef")
	var hashErr *models.HashConflictError
	if !errors.As(err, &hashErr) {
		t.Fatalf("expected HashConflictError, got %v", err)
	}
	if hashErr.CurrentHash != validHash || hashErr.ExpectedHash != "deadbeef" {
		t.Errorf("unexpected HashConflictError fields: %+v", hashErr)
	}

	// Valid hash succeeds and updates ue_refs
	updated, err := db.PatchSection(doc.ID, "Overview", "Updated with [Hero](ue://asset/Game/BP_Hero).", validHash)
	if err != nil {
		t.Fatalf("PatchSection with valid hash: %v", err)
	}
	if !strings.Contains(updated.Content, "ue://asset/Game/BP_Hero") {
		t.Errorf("patched content missing link: %q", updated.Content)
	}
	bl, _ := db.GetBacklinks(ws.ID, "/Game/BP_Hero", "")
	if len(bl) != 1 {
		t.Errorf("expected backlink indexed after PatchSection, got %d", len(bl))
	}

	// AppendToDocument rejects stale hash
	_, err = db.AppendToDocument(doc.ID, "## Extra\n\nMore", validHash)
	if !errors.As(err, &hashErr) {
		t.Fatalf("expected HashConflictError on stale AppendToDocument, got %v", err)
	}

	// AppendToDocument succeeds with current hash
	newHash := ContentHash(updated.Content)
	appended, err := db.AppendToDocument(doc.ID, "## Extra\n\nAppended text.", newHash)
	if err != nil {
		t.Fatalf("AppendToDocument: %v", err)
	}
	if !strings.HasSuffix(appended.Content, "## Extra\n\nAppended text.") {
		t.Errorf("unexpected appended content: %q", appended.Content)
	}
}
