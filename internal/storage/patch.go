package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"hexnote/internal/models"
)

var atxHeadingRe = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*\s*$`)

// ContentHash returns the lowercase SHA-256 hex digest of content.
func ContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// parseHeadingSpec parses a heading argument such as "## Architecture" or "Architecture"
// into its explicit level (0 if not specified) and normalized title text.
func parseHeadingSpec(heading string) (level int, title string) {
	h := strings.TrimSpace(heading)
	if m := atxHeadingRe.FindStringSubmatch(h); len(m) == 3 {
		return len(m[1]), strings.TrimSpace(m[2])
	}
	return 0, strings.TrimSpace(strings.TrimLeft(h, "#"))
}

// isFenceToggle checks whether a trimmed line opens or closes a Markdown code fence (``` or ~~~).
func isFenceToggle(trimmed string, activeChar byte, activeLen int) (toggled bool, char byte, length int) {
	if len(trimmed) < 3 {
		return false, 0, 0
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return false, 0, 0
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return false, 0, 0
	}
	if activeLen == 0 {
		// Opening fence (for backticks, info string cannot contain backticks per CommonMark)
		if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
			return false, 0, 0
		}
		return true, ch, n
	}
	// Closing fence: same char, at least activeLen, and only trailing whitespace
	if ch == activeChar && n >= activeLen && strings.TrimSpace(trimmed[n:]) == "" {
		return true, 0, 0
	}
	return false, 0, 0
}

// stripLeadingMatchingHeading strips the first line of newBody if it repeats the target heading.
func stripLeadingMatchingHeading(newBody, targetTitle string) string {
	trimmed := strings.TrimLeft(newBody, "\r\n")
	idx := strings.IndexByte(trimmed, '\n')
	firstLine := trimmed
	rest := ""
	if idx >= 0 {
		firstLine = strings.TrimRight(trimmed[:idx], "\r")
		rest = trimmed[idx+1:]
	}
	if m := atxHeadingRe.FindStringSubmatch(strings.TrimSpace(firstLine)); len(m) == 3 {
		if strings.EqualFold(strings.TrimSpace(m[2]), targetTitle) {
			return strings.TrimLeft(rest, "\r\n")
		}
	}
	return newBody
}

// ApplySectionPatch updates the body of the first Markdown ATX heading matching heading
// (ignoring headings inside fenced code blocks such as ```mermaid), or appends a new
// section at the end if the heading does not exist.
func ApplySectionPatch(content, heading, newContent string) string {
	reqLevel, targetTitle := parseHeadingSpec(heading)
	if targetTitle == "" {
		return content
	}

	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var fenceChar byte
	fenceLen := 0

	matchStart := -1
	matchLevel := 0
	matchEnd := len(lines)

	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if toggled, ch, n := isFenceToggle(trimmed, fenceChar, fenceLen); toggled {
			fenceChar, fenceLen = ch, n
			continue
		}
		if fenceLen > 0 {
			continue
		}

		m := atxHeadingRe.FindStringSubmatch(trimmed)
		if len(m) != 3 {
			continue
		}
		lvl := len(m[1])
		title := strings.TrimSpace(m[2])

		if matchStart < 0 {
			if strings.EqualFold(title, targetTitle) {
				matchStart = i
				matchLevel = lvl
			}
		} else if lvl <= matchLevel {
			matchEnd = i
			break
		}
	}

	cleanNewBody := strings.TrimSpace(stripLeadingMatchingHeading(strings.ReplaceAll(newContent, "\r\n", "\n"), targetTitle))

	if matchStart < 0 {
		// Append new section at the end
		if reqLevel <= 0 {
			reqLevel = 2
		}
		headingLine := strings.Repeat("#", reqLevel) + " " + targetTitle
		section := headingLine
		if cleanNewBody != "" {
			section += "\n\n" + cleanNewBody
		}
		base := strings.TrimRight(normalized, "\n")
		if strings.TrimSpace(base) == "" {
			return section
		}
		return base + "\n\n" + section
	}

	// Replace lines between matchStart+1 and matchEnd
	var out []string
	out = append(out, lines[:matchStart+1]...)
	if cleanNewBody != "" {
		out = append(out, "")
		out = append(out, strings.Split(cleanNewBody, "\n")...)
	}
	if matchEnd < len(lines) {
		out = append(out, "")
		out = append(out, lines[matchEnd:]...)
	}

	return strings.Join(out, "\n")
}

// PatchSection atomically updates/inserts a Markdown section with optional SHA-256 optimistic locking.
func (d *Database) PatchSection(docID, heading, newContent, expectedHash string) (*models.Document, error) {
	doc, err := d.GetDocument(docID)
	if err != nil {
		return nil, err
	}
	if expectedHash != "" {
		curHash := ContentHash(doc.Content)
		if curHash != expectedHash {
			return nil, &models.HashConflictError{
				DocumentID:   docID,
				ExpectedHash: expectedHash,
				CurrentHash:  curHash,
			}
		}
	}
	patched := ApplySectionPatch(doc.Content, heading, newContent)
	return d.UpdateDocument(doc.ID, doc.Title, patched)
}

// AppendToDocument appends content cleanly to the end of a document with optional SHA-256 optimistic locking.
func (d *Database) AppendToDocument(docID, appendContent, expectedHash string) (*models.Document, error) {
	doc, err := d.GetDocument(docID)
	if err != nil {
		return nil, err
	}
	if expectedHash != "" {
		curHash := ContentHash(doc.Content)
		if curHash != expectedHash {
			return nil, &models.HashConflictError{
				DocumentID:   docID,
				ExpectedHash: expectedHash,
				CurrentHash:  curHash,
			}
		}
	}

	addition := strings.ReplaceAll(appendContent, "\r\n", "\n")
	base := strings.ReplaceAll(doc.Content, "\r\n", "\n")

	var combined string
	switch {
	case strings.TrimSpace(base) == "":
		combined = addition
	case strings.TrimSpace(addition) == "":
		combined = base
	default:
		combined = strings.TrimRight(base, "\n") + "\n\n" + strings.TrimLeft(addition, "\n")
	}

	return d.UpdateDocument(doc.ID, doc.Title, combined)
}
