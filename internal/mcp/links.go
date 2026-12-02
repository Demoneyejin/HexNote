package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// ueURIRegex matches ue:// URIs inside Markdown links or plain prose.
// Commas are intentionally permitted because camera URIs encode coordinates
// such as loc=100,200,300&rot=-15,90,0.
var ueURIRegex = regexp.MustCompile(`ue://[^\s\)\]\>"'` + "`" + `]+`)

// ExtractUELinks extracts unique ue:// URIs from Markdown or plain text in
// first-seen order.
func ExtractUELinks(content string) []string {
	matches := ueURIRegex.FindAllString(content, -1)
	if len(matches) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, raw := range matches {
		cleaned := strings.TrimRight(raw, ".,;:")
		if cleaned == "" || cleaned == "ue://" {
			continue
		}
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	return out
}

// ContentHash computes the canonical lowercase SHA-256 hex digest of document
// content used for optimistic locking.
func ContentHash(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// LinkValidationItem represents validation feedback for a single ue:// URI.
type LinkValidationItem struct {
	URI         string `json:"uri"`
	Valid       bool   `json:"valid"`
	RedirectURI string `json:"redirectUri,omitempty"`
	Suggestion  string `json:"suggestion,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// LinkValidationSummary wraps link validation results returned alongside
// AI write operations so the caller can immediately spot and repair broken URIs.
type LinkValidationSummary struct {
	UEOnline   bool                 `json:"ueOnline"`
	Results    []LinkValidationItem `json:"results"`
	Warnings   []string             `json:"warnings,omitempty"`
	OfflineMsg string               `json:"note,omitempty"`
}

// ValidateLinksBestEffort validates extracted ue:// links through the daemon's
// UE proxy when an Unreal Editor instance is online. If no UE instance is
// connected, it degrades gracefully without failing the document write.
func ValidateLinksBestEffort(ctx context.Context, client *DaemonClient, uris []string, projectName string) LinkValidationSummary {
	if len(uris) == 0 {
		return LinkValidationSummary{
			UEOnline: false,
			Results:  []LinkValidationItem{},
		}
	}

	raw, status, err := client.UEProxy(ctx, "POST", "/ue/validate-links", map[string]any{
		"uris": uris,
	}, projectName)
	if err != nil {
		return LinkValidationSummary{
			UEOnline:   false,
			Results:    []LinkValidationItem{},
			OfflineMsg: fmt.Sprintf("Unreal Editor is offline or unreachable (%v); ue:// links were saved unvalidated.", err),
		}
	}
	if status >= 400 {
		return LinkValidationSummary{
			UEOnline:   false,
			Results:    []LinkValidationItem{},
			OfflineMsg: fmt.Sprintf("Unreal Editor validation unavailable (HTTP %d); ue:// links were saved unvalidated.", status),
		}
	}

	items := parseLinkValidationResponse(raw, uris)
	warnings := buildValidationWarnings(items)
	return LinkValidationSummary{
		UEOnline: true,
		Results:  items,
		Warnings: warnings,
	}
}

func parseLinkValidationResponse(raw json.RawMessage, requested []string) []LinkValidationItem {
	raw = unwrapEnvelope(raw)

	var direct []LinkValidationItem
	if err := json.Unmarshal(raw, &direct); err == nil && direct != nil {
		return backfillURIs(direct, requested)
	}

	var wrapped struct {
		Results []LinkValidationItem `json:"results"`
		Links   []LinkValidationItem `json:"links"`
		Items   []LinkValidationItem `json:"items"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil {
		switch {
		case wrapped.Results != nil:
			return backfillURIs(wrapped.Results, requested)
		case wrapped.Links != nil:
			return backfillURIs(wrapped.Links, requested)
		case wrapped.Items != nil:
			return backfillURIs(wrapped.Items, requested)
		}
	}

	return []LinkValidationItem{}
}

func backfillURIs(items []LinkValidationItem, requested []string) []LinkValidationItem {
	for i := range items {
		if items[i].URI == "" && i < len(requested) {
			items[i].URI = requested[i]
		}
	}
	return items
}

func buildValidationWarnings(items []LinkValidationItem) []string {
	var warnings []string
	for _, item := range items {
		if !item.Valid {
			msg := fmt.Sprintf("Broken UE link %q", item.URI)
			if item.Reason != "" {
				msg += ": " + item.Reason
			}
			if item.RedirectURI != "" {
				msg += fmt.Sprintf(" (redirect available: %s)", item.RedirectURI)
			} else if item.Suggestion != "" {
				msg += fmt.Sprintf(" (suggestion: %s)", item.Suggestion)
			}
			warnings = append(warnings, msg)
		} else if item.RedirectURI != "" && item.RedirectURI != item.URI {
			warnings = append(warnings, fmt.Sprintf("Redirected UE link %q -> update to %q", item.URI, item.RedirectURI))
		}
	}
	return warnings
}

// unwrapEnvelope peels a single {"result": ...} wrapper if present and the
// object only looks like an RPC/proxy envelope.
func unwrapEnvelope(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed[0] != '{' {
		return raw
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(raw, &env); err != nil {
		return raw
	}
	if inner, ok := env["result"]; ok && len(env) <= 3 {
		isEnvelope := true
		for k := range env {
			if k != "result" && k != "error" && k != "status" && k != "ok" {
				isEnvelope = false
				break
			}
		}
		if isEnvelope && len(inner) > 0 && string(inner) != "null" {
			return inner
		}
	}
	return raw
}
