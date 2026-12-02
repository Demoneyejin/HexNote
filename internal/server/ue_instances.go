package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hexnote/internal/models"
)

// UEInstancesDir returns <appDataDir>/ue_instances.
func UEInstancesDir(appDataDir string) string {
	return filepath.Join(appDataDir, "ue_instances")
}

// ListAllUEInstances returns all parsed UE instance descriptors (including stale ones),
// useful for fallback launching a .uproject when no live editor is running.
func ListAllUEInstances(appDataDir string) ([]models.UEInstance, error) {
	dir := UEInstancesDir(appDataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []models.UEInstance{}, nil
		}
		return nil, err
	}

	out := make([]models.UEInstance, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			continue
		}
		var inst models.UEInstance
		if err := json.Unmarshal(data, &inst); err != nil {
			continue
		}
		if inst.Port <= 0 && inst.UProjectPath == "" {
			continue
		}
		out = append(out, inst)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].ProjectName != out[j].ProjectName {
			return out[i].ProjectName < out[j].ProjectName
		}
		return out[i].Port < out[j].Port
	})
	return out, nil
}

// ListLiveUEInstances returns only UE instances whose process is currently alive and listening.
func ListLiveUEInstances(appDataDir string) ([]models.UEInstance, error) {
	all, err := ListAllUEInstances(appDataDir)
	if err != nil {
		return nil, err
	}
	live := make([]models.UEInstance, 0, len(all))
	for _, inst := range all {
		if inst.Port > 0 && IsProcessAlive(inst.PID) {
			live = append(live, inst)
		}
	}
	return live, nil
}

// FindUEInstance selects the best live UE instance matching projectName or preferredDriveFolderID.
func FindUEInstance(appDataDir, projectName, preferredDriveFolderID string) (*models.UEInstance, error) {
	live, err := ListLiveUEInstances(appDataDir)
	if err != nil {
		return nil, err
	}
	if len(live) == 0 {
		return nil, fmt.Errorf("no live Unreal Engine instance found")
	}

	if projectName != "" {
		for i := range live {
			if strings.EqualFold(live[i].ProjectName, projectName) {
				return &live[i], nil
			}
		}
		return nil, fmt.Errorf("Unreal Engine project %q is not running", projectName)
	}

	if preferredDriveFolderID != "" {
		for i := range live {
			if live[i].WorkspaceDriveFolderID == preferredDriveFolderID {
				return &live[i], nil
			}
		}
	}

	return &live[0], nil
}

// CallUE forwards an HTTP GET or POST request to a live UE instance's FHttpServerModule.
func CallUE(ctx context.Context, inst *models.UEInstance, method, endpoint string, body []byte) (int, []byte, string, error) {
	if inst == nil || inst.Port <= 0 {
		return 0, nil, "", fmt.Errorf("invalid UE instance")
	}
	method = strings.ToUpper(strings.TrimSpace(method))
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		return 0, nil, "", fmt.Errorf("unsupported UE proxy method %q: only GET and POST allowed", method)
	}
	if !strings.HasPrefix(endpoint, "/ue/") || strings.Contains(endpoint, "..") || strings.ContainsAny(endpoint, "\r\n") {
		return 0, nil, "", fmt.Errorf("invalid UE endpoint %q: must start with /ue/", endpoint)
	}

	targetURL := fmt.Sprintf("http://127.0.0.1:%d%s", inst.Port, endpoint)

	var bodyReader io.Reader
	if len(body) > 0 && method == http.MethodPost {
		bodyReader = bytes.NewReader(body)
	}

	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return 0, nil, "", err
	}
	if inst.Token != "" {
		req.Header.Set("Authorization", "Bearer "+inst.Token)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, "", fmt.Errorf("UE bridge request failed: %w", err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 25*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, resp.Header.Get("Content-Type"), err
	}
	return resp.StatusCode, respBytes, resp.Header.Get("Content-Type"), nil
}

// ValidateUELinks calls /ue/validate-links on a live UE instance if one is online.
// Returns nil without error if no UE instance is online or unreachable.
func ValidateUELinks(ctx context.Context, appDataDir, preferredDriveFolderID string, uris []string) []models.UELinkValidation {
	if len(uris) == 0 || appDataDir == "" {
		return nil
	}
	inst, err := FindUEInstance(appDataDir, "", preferredDriveFolderID)
	if err != nil || inst == nil {
		return nil
	}

	payload, err := json.Marshal(map[string]any{"uris": uris})
	if err != nil {
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	status, body, _, err := CallUE(reqCtx, inst, http.MethodPost, "/ue/validate-links", payload)
	if err != nil || status < 200 || status >= 300 || len(body) == 0 {
		return nil
	}

	var wrapped struct {
		Results []models.UELinkValidation `json:"results"`
	}
	if err := json.Unmarshal(body, &wrapped); err == nil && wrapped.Results != nil {
		return wrapped.Results
	}

	var flat []models.UELinkValidation
	if err := json.Unmarshal(body, &flat); err == nil {
		return flat
	}
	return nil
}
