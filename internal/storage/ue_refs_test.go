package storage

import (
	"testing"
)

func TestExtractUEURIsAndNormalize(t *testing.T) {
	content := `
# Combat System
See [Hero BP](ue://asset/Game/Characters/BP_Hero?action=open) and [Folder](ue://folder/Game/Characters).
Camera bookmark: [Arena](ue://camera/Game/Maps/L_Arena?loc=10,20,30&rot=0,90,0)
Actor ref: [Door](ue://actor/Game/Maps/L_Arena?guid=1234abcd-5678-90ef-1234-567890abcdef&label=Door_01)
BP Node: [TakeDamage](ue://bp-node/Game/Characters/BP_Hero?graph=EventGraph&node=AABBCCDD11223344)
C++ code: [Hero.h](ue://cpp/Source/ProjectStealyDann/Hero.h?symbol=AHero&line=42)
Table: [Weapons](ue://datatable/Game/Data/DT_Weapons?row=Sword)
Tag: [Attack](ue://tag/Combat.Attack.Light)
Duplicate: [Hero Again](ue://asset/Game/Characters/BP_Hero?action=open)
Bare link: ue://asset/Game/Weapons/BP_Sword.
`
	uris := ExtractUEURIs(content)
	if len(uris) != 9 {
		t.Fatalf("expected 9 unique ue:// URIs, got %d: %v", len(uris), uris)
	}
	if uris[8] != "ue://asset/Game/Weapons/BP_Sword" {
		t.Errorf("trailing period not stripped from bare link: got %q", uris[8])
	}

	normCases := []struct {
		in, want string
	}{
		{"/Game/Characters/BP_Hero", "/Game/Characters/BP_Hero"},
		{"Game/Characters/BP_Hero", "/Game/Characters/BP_Hero"},
		{"/Game/Characters/BP_Hero.BP_Hero", "/Game/Characters/BP_Hero"},
		{"/Script/Engine.Blueprint'/Game/Characters/BP_Hero.BP_Hero'", "/Game/Characters/BP_Hero"},
		{"ue://asset/Game/Characters/BP_Hero?action=reveal", "/Game/Characters/BP_Hero"},
		{"Source/ProjectStealyDann/Hero.h", "/Source/ProjectStealyDann/Hero.h"},
		{"Combat.Attack.Light", "/Combat.Attack.Light"},
	}
	for _, tc := range normCases {
		if got := NormalizeUETargetPath(tc.in); got != tc.want {
			t.Errorf("NormalizeUETargetPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUERefsBacklinksAndLifecycle(t *testing.T) {
	db := newTestDB(t)

	ws1, _ := db.CreateWorkspace("Game Wiki", "drive-folder-1")
	ws2, _ := db.CreateWorkspace("Other Wiki", "drive-folder-2")

	doc1, err := db.CreateDocument("Hero Design", "", ws1.ID, false)
	if err != nil {
		t.Fatalf("CreateDocument: %v", err)
	}
	_, err = db.UpdateDocument(doc1.ID, "Hero Design",
		"Links to [BP_Hero](ue://asset/Game/Characters/BP_Hero) and [Door](ue://actor/Game/Maps/L_Main?guid=aabbccdd-1122-3344-5566-77889900aabb&label=Door).")
	if err != nil {
		t.Fatalf("UpdateDocument: %v", err)
	}
	_ = db.SetDriveFileID(doc1.ID, "drive-doc-1")

	// Another doc in a different workspace linking to the same asset (must not leak into ws1)
	docOther, _ := db.CreateDocument("Other Doc", "", ws2.ID, false)
	_, _ = db.UpdateDocument(docOther.ID, "Other Doc", "See [Hero](ue://asset/Game/Characters/BP_Hero)")

	// Query by object path with .BP_Hero suffix
	bl, err := db.GetBacklinks(ws1.ID, "/Game/Characters/BP_Hero.BP_Hero", "")
	if err != nil {
		t.Fatalf("GetBacklinks by path: %v", err)
	}
	if len(bl) != 1 || bl[0].DocumentID != doc1.ID || bl[0].DriveFileID != "drive-doc-1" || bl[0].RefType != "asset" {
		t.Fatalf("unexpected backlinks by path: %+v", bl)
	}

	// Query by GUID (uppercase without hyphens vs stored from lowercase with hyphens)
	blGuid, err := db.GetBacklinks(ws1.ID, "", "AABBCCDD11223344556677889900AABB")
	if err != nil {
		t.Fatalf("GetBacklinks by guid: %v", err)
	}
	if len(blGuid) != 1 || blGuid[0].DocumentID != doc1.ID || blGuid[0].RefType != "actor" {
		t.Fatalf("unexpected backlinks by guid: %+v", blGuid)
	}

	// UpdateDocumentFromSync refreshes ue_refs automatically
	if err := db.UpdateDocumentFromSync(doc1.ID, "Hero Design", "Updated [Node](ue://bp-node/Game/Characters/BP_New?graph=G&node=11223344)"); err != nil {
		t.Fatalf("UpdateDocumentFromSync: %v", err)
	}
	oldBL, _ := db.GetBacklinks(ws1.ID, "/Game/Characters/BP_Hero", "")
	if len(oldBL) != 0 {
		t.Errorf("expected 0 backlinks for old asset after sync update, got %d", len(oldBL))
	}
	nodeBL, _ := db.GetBacklinks(ws1.ID, "", "11223344")
	if len(nodeBL) != 1 || nodeBL[0].RefType != "bp-node" {
		t.Errorf("expected bp-node backlink by node GUID, got %+v", nodeBL)
	}

	// RebuildUERefsIndex preserves index accurately
	if err := db.RebuildUERefsIndex(); err != nil {
		t.Fatalf("RebuildUERefsIndex: %v", err)
	}
	rebuiltBL, _ := db.GetBacklinks(ws1.ID, "/Game/Characters/BP_New", "")
	if len(rebuiltBL) != 1 {
		t.Errorf("expected 1 backlink after RebuildUERefsIndex, got %d", len(rebuiltBL))
	}

	// DeleteDocument removes backlinks
	if err := db.DeleteDocument(doc1.ID); err != nil {
		t.Fatalf("DeleteDocument: %v", err)
	}
	afterDel, _ := db.GetBacklinks(ws1.ID, "/Game/Characters/BP_New", "")
	if len(afterDel) != 0 {
		t.Errorf("expected 0 backlinks after DeleteDocument, got %d", len(afterDel))
	}
	if afterDel == nil {
		t.Error("GetBacklinks returned nil, want empty slice")
	}
}

func TestRewriteUEReference(t *testing.T) {
	db := newTestDB(t)
	ws, _ := db.CreateWorkspace("Game", "folder-1")

	doc, _ := db.CreateDocument("Mechanics", "", ws.ID, false)
	_, _ = db.UpdateDocument(doc.ID, "Mechanics",
		"Hero: [BP_Hero](ue://asset/Game/Old/BP_Hero?action=open)\n"+
			"Node: [Init](ue://bp-node/Game/Old/BP_Hero?graph=EventGraph&node=ABCD1234)\n"+
			"Unrelated prefix: [BP_Hero2](ue://asset/Game/Old/BP_Hero2)")
	_ = db.SetDocumentStatus(doc.ID, "published")
	_ = db.ClearDirty(doc.ID)

	updatedIDs, err := db.RewriteUEReference(ws.ID, "/Game/Old/BP_Hero", "/Game/New/BP_Hero_V2")
	if err != nil {
		t.Fatalf("RewriteUEReference: %v", err)
	}
	if len(updatedIDs) != 1 || updatedIDs[0] != doc.ID {
		t.Fatalf("expected [%s], got %v", doc.ID, updatedIDs)
	}

	got, _ := db.GetDocument(doc.ID)
	if got.Status != "draft" || !got.IsDirty {
		t.Errorf("expected modified doc to become draft & dirty, got status=%q dirty=%v", got.Status, got.IsDirty)
	}

	want := "Hero: [BP_Hero](ue://asset/Game/New/BP_Hero_V2?action=open)\n" +
		"Node: [Init](ue://bp-node/Game/New/BP_Hero_V2?graph=EventGraph&node=ABCD1234)\n" +
		"Unrelated prefix: [BP_Hero2](ue://asset/Game/Old/BP_Hero2)"
	if got.Content != want {
		t.Errorf("rewritten content mismatch:\ngot:\n%s\nwant:\n%s", got.Content, want)
	}

	// Backlinks index must reflect the new path and no longer the old path
	oldBL, _ := db.GetBacklinks(ws.ID, "/Game/Old/BP_Hero", "")
	newBL, _ := db.GetBacklinks(ws.ID, "/Game/New/BP_Hero_V2", "")
	if len(oldBL) != 0 {
		t.Errorf("expected 0 backlinks on old path, got %d", len(oldBL))
	}
	if len(newBL) != 2 {
		t.Errorf("expected 2 backlinks (asset + bp-node) on new path, got %d", len(newBL))
	}
}

func TestResolveDocumentAndWorkspaceByDriveFolderID(t *testing.T) {
	db := newTestDB(t)
	ws, _ := db.CreateWorkspace("ProjectStealyDann", "drive-root-xyz")

	foundWS, err := db.GetWorkspaceByDriveFolderID("drive-root-xyz")
	if err != nil || foundWS == nil || foundWS.ID != ws.ID {
		t.Fatalf("GetWorkspaceByDriveFolderID failed: ws=%+v err=%v", foundWS, err)
	}
	missingWS, err := db.GetWorkspaceByDriveFolderID("nonexistent")
	if err != nil || missingWS != nil {
		t.Fatalf("expected (nil, nil) for unknown folder ID, got (%+v, %v)", missingWS, err)
	}

	folder, _ := db.CreateDocument("Combat", "", ws.ID, true)
	doc, _ := db.CreateDocument("Melee System", folder.ID, ws.ID, false)
	_ = db.SetDriveFileID(doc.ID, "drive-file-melee")

	// Resolve by driveFileID
	byDrive, err := db.ResolveDocument(ws.ID, "drive-file-melee", "")
	if err != nil || byDrive.ID != doc.ID {
		t.Fatalf("ResolveDocument by driveFileID: doc=%+v err=%v", byDrive, err)
	}

	// Resolve by relative path (case-insensitive + .md suffix)
	byPath, err := db.ResolveDocument(ws.ID, "", "combat/melee system.md")
	if err != nil || byPath.ID != doc.ID {
		t.Fatalf("ResolveDocument by relPath: doc=%+v err=%v", byPath, err)
	}
}
