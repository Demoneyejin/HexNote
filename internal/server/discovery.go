package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"hexnote/internal/models"
)

const ServerProtocolVersion = "1"

// GenerateToken returns a cryptographically random 64-character lowercase hex bearer token.
func GenerateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// ServerInfoPath returns <appDataDir>/server.json.
func ServerInfoPath(appDataDir string) string {
	return filepath.Join(appDataDir, "server.json")
}

// WriteServerInfo atomically writes server.json with 0600 permissions.
func WriteServerInfo(appDataDir string, info models.ServerInfo) error {
	if err := os.MkdirAll(appDataDir, 0700); err != nil {
		return fmt.Errorf("create app data dir: %w", err)
	}
	if info.Version == "" {
		info.Version = ServerProtocolVersion
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}

	target := ServerInfoPath(appDataDir)
	tmp := fmt.Sprintf("%s.tmp.%d", target, os.Getpid())
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return fmt.Errorf("write temp server.json: %w", err)
	}
	_ = os.Chmod(tmp, 0600)
	if err := os.Rename(tmp, target); err != nil {
		// On Windows rename over an existing file can occasionally fail; remove & retry once
		_ = os.Remove(target)
		if err2 := os.Rename(tmp, target); err2 != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("rename server.json: %w", err2)
		}
	}
	_ = os.Chmod(target, 0600)
	return nil
}

// ReadServerInfo reads and parses <appDataDir>/server.json.
func ReadServerInfo(appDataDir string) (*models.ServerInfo, error) {
	data, err := os.ReadFile(ServerInfoPath(appDataDir))
	if err != nil {
		return nil, err
	}
	var info models.ServerInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("parse server.json: %w", err)
	}
	if info.Port <= 0 || info.Token == "" {
		return nil, fmt.Errorf("invalid server.json: missing port or token")
	}
	return &info, nil
}

// RemoveServerInfo deletes server.json if expectedPID <= 0 or matches the recorded PID.
func RemoveServerInfo(appDataDir string, expectedPID int) {
	path := ServerInfoPath(appDataDir)
	if expectedPID > 0 {
		info, err := ReadServerInfo(appDataDir)
		if err != nil || info.PID != expectedPID {
			return
		}
	}
	_ = os.Remove(path)
}

// CheckExistingServer inspects server.json to see whether another HexNote daemon is alive.
// If server.json refers to a dead PID or unreachable server, it cleans up the stale file
// and returns (nil, false).
func CheckExistingServer(appDataDir string) (*models.ServerInfo, bool) {
	info, err := ReadServerInfo(appDataDir)
	if err != nil {
		return nil, false
	}

	if !IsProcessAlive(info.PID) {
		_ = os.Remove(ServerInfoPath(appDataDir))
		return nil, false
	}

	client := &http.Client{Timeout: 600 * time.Millisecond}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/health", info.Port))
	if err != nil {
		_ = os.Remove(ServerInfoPath(appDataDir))
		return nil, false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_ = os.Remove(ServerInfoPath(appDataDir))
		return nil, false
	}

	var health struct {
		OK  bool `json:"ok"`
		PID int  `json:"pid"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil || !health.OK {
		_ = os.Remove(ServerInfoPath(appDataDir))
		return nil, false
	}
	if health.PID != 0 && info.PID != 0 && health.PID != info.PID {
		_ = os.Remove(ServerInfoPath(appDataDir))
		return nil, false
	}

	return info, true
}
