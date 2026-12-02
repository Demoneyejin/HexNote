package storage

import (
	"database/sql"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"hexnote/internal/models"
)

// ueURIRegex matches ue:// URIs in Markdown links, autolinks, HTML attributes, or bare text.
var ueURIRegex = regexp.MustCompile(`ue://[a-zA-Z0-9_-]+(?:/[^\s\)\]\>"'\x60]*)?`)

// ueCopyRefRegex matches Unreal's Copy Reference format: /Script/Engine.Blueprint'/Game/Path/Asset.Asset'
var ueCopyRefRegex = regexp.MustCompile(`^/Script/[^']+'([^']+)'$`)

// ExtractUEURIs extracts all unique ue:// URIs from content, preserving first-seen order.
func ExtractUEURIs(content string) []string {
	matches := ueURIRegex.FindAllString(content, -1)
	seen := make(map[string]struct{}, len(matches))
	uris := make([]string, 0, len(matches))
	for _, raw := range matches {
		cleaned := cleanMatchedURI(raw)
		if cleaned == "" {
			continue
		}
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		uris = append(uris, cleaned)
	}
	return uris
}

func cleanMatchedURI(raw string) string {
	// Trim trailing punctuation that commonly follows bare URLs in prose
	s := strings.TrimRight(raw, ",;")
	// Trim trailing '.' only if not part of a known extension / query
	for strings.HasSuffix(s, ".") {
		s = strings.TrimSuffix(s, ".")
	}
	return s
}

// NormalizeUETargetPath normalizes a UE target path (asset package path, object path,
// C++ relative path, folder path, tag, or full ue:// URI) into a canonical leading-slash form.
func NormalizeUETargetPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Handle Unreal Copy Reference format: /Script/Engine.Blueprint'/Game/Foo.Foo'
	if m := ueCopyRefRegex.FindStringSubmatch(s); len(m) == 2 {
		s = m[1]
	}
	// If caller passed a full ue:// URI as target, extract its path
	if strings.HasPrefix(strings.ToLower(s), "ue://") {
		if u, err := url.Parse(s); err == nil {
			s = u.Path
		}
	}
	// Strip query or fragment if someone passed them
	if idx := strings.IndexAny(s, "?#"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.ReplaceAll(s, "\\", "/")
	// Collapse repeated slashes
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	s = strings.TrimSuffix(s, "/")
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}

	// Normalize Unreal object paths like /Game/Dir/BP_Hero.BP_Hero -> /Game/Dir/BP_Hero
	// Only strip the .Suffix when it matches the basename before the dot (preserves .h/.cpp and GameplayTags)
	lastSlash := strings.LastIndex(s, "/")
	base := s[lastSlash+1:]
	if dot := strings.LastIndex(base, "."); dot > 0 {
		name := base[:dot]
		ext := base[dot+1:]
		if name == ext {
			s = s[:lastSlash+1] + name
		}
	}
	return s
}

// NormalizeUEGUID canonicalizes a GUID string (uppercase, no hyphens) for reliable matching.
func NormalizeUEGUID(guid string) string {
	g := strings.TrimSpace(guid)
	if g == "" {
		return ""
	}
	g = strings.ReplaceAll(g, "-", "")
	g = strings.TrimPrefix(g, "{")
	g = strings.TrimSuffix(g, "}")
	return strings.ToUpper(g)
}

// ParseUEURI parses a ue:// URI into (refType, targetPath, targetGUID, ok).
func ParseUEURI(rawURI string) (refType, targetPath, targetGUID string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil || !strings.EqualFold(u.Scheme, "ue") || u.Host == "" {
		return "", "", "", false
	}
	refType = strings.ToLower(u.Host)
	targetPath = NormalizeUETargetPath(u.Path)
	q := u.Query()
	if g := q.Get("guid"); g != "" {
		targetGUID = NormalizeUEGUID(g)
	} else if n := q.Get("node"); n != "" {
		targetGUID = NormalizeUEGUID(n)
	}
	return refType, targetPath, targetGUID, true
}

// ExtractUERefs parses all ue:// links from a document's content into UERef rows.
func ExtractUERefs(docID, workspaceID, content string) []models.UERef {
	uris := ExtractUEURIs(content)
	refs := make([]models.UERef, 0, len(uris))
	for _, raw := range uris {
		refType, targetPath, targetGUID, ok := ParseUEURI(raw)
		if !ok {
			continue
		}
		refs = append(refs, models.UERef{
			DocumentID:  docID,
			WorkspaceID: workspaceID,
			RefType:     refType,
			TargetPath:  targetPath,
			TargetGUID:  targetGUID,
			RawURI:      raw,
		})
	}
	return refs
}

func (d *Database) indexUERefs(doc *models.Document) {
	if doc == nil {
		return
	}
	d.removeUERefs(doc.ID)
	if doc.IsFolder {
		return
	}
	refs := ExtractUERefs(doc.ID, doc.WorkspaceID, doc.Content)
	for _, ref := range refs {
		_, _ = d.db.Exec(
			`INSERT INTO document_ue_refs (document_id, workspace_id, ref_type, target_path, target_guid, raw_uri)
			 VALUES (?, ?, ?, ?, ?, ?)`,
			ref.DocumentID, ref.WorkspaceID, ref.RefType, ref.TargetPath, ref.TargetGUID, ref.RawURI,
		)
	}
}

func (d *Database) removeUERefs(docID string) {
	_, _ = d.db.Exec("DELETE FROM document_ue_refs WHERE document_id = ?", docID)
}

// RebuildUERefsIndex clears and rebuilds document_ue_refs for all non-folder documents.
func (d *Database) RebuildUERefsIndex() error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec("DELETE FROM document_ue_refs"); err != nil {
		return err
	}

	rows, err := tx.Query("SELECT id, COALESCE(workspace_id, ''), content FROM documents WHERE is_folder = 0")
	if err != nil {
		return err
	}
	type docRow struct {
		id, wsID, content string
	}
	var docs []docRow
	for rows.Next() {
		var r docRow
		if err := rows.Scan(&r.id, &r.wsID, &r.content); err != nil {
			rows.Close()
			return err
		}
		docs = append(docs, r)
	}
	rows.Close()

	stmt, err := tx.Prepare(
		`INSERT INTO document_ue_refs (document_id, workspace_id, ref_type, target_path, target_guid, raw_uri)
		 VALUES (?, ?, ?, ?, ?, ?)`,
	)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, doc := range docs {
		for _, ref := range ExtractUERefs(doc.id, doc.wsID, doc.content) {
			if _, err := stmt.Exec(ref.DocumentID, ref.WorkspaceID, ref.RefType, ref.TargetPath, ref.TargetGUID, ref.RawURI); err != nil {
				return err
			}
		}
	}

	return tx.Commit()
}

// GetBacklinks returns all HexNote documents in workspaceID that reference targetPath and/or targetGUID.
func (d *Database) GetBacklinks(workspaceID, targetPath, targetGUID string) ([]models.BacklinkResult, error) {
	normPath := NormalizeUETargetPath(targetPath)
	normGUID := NormalizeUEGUID(targetGUID)

	results := make([]models.BacklinkResult, 0)
	if normPath == "" && normGUID == "" {
		return results, nil
	}

	var conds []string
	var args []any

	if workspaceID != "" {
		conds = append(conds, "r.workspace_id = ?")
		args = append(args, workspaceID)
	}

	switch {
	case normPath != "" && normGUID != "":
		conds = append(conds, "(r.target_path = ? OR (r.target_guid != '' AND r.target_guid = ?))")
		args = append(args, normPath, normGUID)
	case normPath != "":
		conds = append(conds, "r.target_path = ?")
		args = append(args, normPath)
	case normGUID != "":
		conds = append(conds, "(r.target_guid != '' AND r.target_guid = ?)")
		args = append(args, normGUID)
	}

	query := fmt.Sprintf(`
		SELECT DISTINCT r.document_id, d.title, COALESCE(d.drive_file_id, ''), r.ref_type, r.raw_uri
		FROM document_ue_refs r
		JOIN documents d ON d.id = r.document_id
		WHERE %s
		ORDER BY d.title ASC, r.raw_uri ASC`,
		strings.Join(conds, " AND "),
	)

	rows, err := d.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var r models.BacklinkResult
		var driveID sql.NullString
		if err := rows.Scan(&r.DocumentID, &r.Title, &driveID, &r.RefType, &r.RawURI); err != nil {
			return nil, err
		}
		r.DriveFileID = driveID.String
		results = append(results, r)
	}
	return results, nil
}

// RewriteUEReference rewrites all ue:// references whose normalized target_path matches oldPath
// to point to newPath across documents in workspaceID. Modified documents are updated via
// UpdateDocument (marking them draft + dirty and re-indexing FTS5 & document_ue_refs).
// Returns the list of modified document IDs.
func (d *Database) RewriteUEReference(workspaceID, oldPath, newPath string) ([]string, error) {
	normOld := NormalizeUETargetPath(oldPath)
	normNew := NormalizeUETargetPath(newPath)
	if normOld == "" || normNew == "" || normOld == normNew {
		return []string{}, nil
	}

	// Find candidate document IDs from the index
	var rows *sql.Rows
	var err error
	if workspaceID != "" {
		rows, err = d.db.Query(
			"SELECT DISTINCT document_id FROM document_ue_refs WHERE workspace_id = ? AND target_path = ?",
			workspaceID, normOld,
		)
	} else {
		rows, err = d.db.Query(
			"SELECT DISTINCT document_id FROM document_ue_refs WHERE target_path = ?",
			normOld,
		)
	}
	if err != nil {
		return nil, err
	}

	var docIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		docIDs = append(docIDs, id)
	}
	rows.Close()

	updatedIDs := make([]string, 0)
	for _, docID := range docIDs {
		doc, err := d.GetDocument(docID)
		if err != nil || doc == nil {
			continue
		}

		changed := false
		rewritten := ueURIRegex.ReplaceAllStringFunc(doc.Content, func(match string) string {
			cleaned := cleanMatchedURI(match)
			trailing := match[len(cleaned):]
			u, parseErr := url.Parse(cleaned)
			if parseErr != nil || !strings.EqualFold(u.Scheme, "ue") || u.Host == "" {
				return match
			}
			if NormalizeUETargetPath(u.Path) != normOld {
				return match
			}
			changed = true
			// Rebuild preserving scheme, host (refType), query, and fragment
			rebuilt := fmt.Sprintf("ue://%s%s", strings.ToLower(u.Host), normNew)
			if u.RawQuery != "" {
				rebuilt += "?" + u.RawQuery
			}
			if u.Fragment != "" {
				rebuilt += "#" + u.Fragment
			}
			return rebuilt + trailing
		})

		if changed && rewritten != doc.Content {
			if _, err := d.UpdateDocument(doc.ID, doc.Title, rewritten); err != nil {
				return updatedIDs, err
			}
			updatedIDs = append(updatedIDs, doc.ID)
		}
	}

	return updatedIDs, nil
}
