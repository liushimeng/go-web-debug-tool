package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.conf")

	cfg, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	if cfg.ListenPort != 28999 {
		t.Errorf("listen_port: want 28999, got %d", cfg.ListenPort)
	}
	if cfg.ListenHost != "localhost" {
		t.Errorf("listen_host: want localhost, got %q", cfg.ListenHost)
	}
	if cfg.MaxPages != 32 {
		t.Errorf("max_pages: want 32, got %d", cfg.MaxPages)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("log_level: want info, got %q", cfg.LogLevel)
	}

	// Confirm file was written and is valid JSON.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("written config not valid JSON: %v", err)
	}
	if _, ok := m["listen_port"]; !ok {
		t.Error("expected listen_port key in written config")
	}

	// Second load should succeed with same values.
	cfg2, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if cfg2.ListenPort != cfg.ListenPort {
		t.Errorf("port drifted: %d vs %d", cfg.ListenPort, cfg2.ListenPort)
	}
}

func TestInvalidJSONRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "broken.conf")
	if err := os.WriteFile(path, []byte("{ this is not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadOrCreateConfig(path)
	if err == nil {
		t.Fatal("expected error for malformed JSON, got nil")
	}
}

func TestPartialKeysFilledWithDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "partial.conf")
	// Only set listen_port; everything else must fill in.
	if err := os.WriteFile(path, []byte(`{"listen_port": 12345}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.ListenPort != 12345 {
		t.Errorf("listen_port: want 12345, got %d", cfg.ListenPort)
	}
	if cfg.MaxPages != 32 {
		t.Errorf("max_pages default not filled: %d", cfg.MaxPages)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("log_level default not filled: %q", cfg.LogLevel)
	}
}

func TestValidateRejectsBadPort(t *testing.T) {
	c := DefaultConfig()
	c.ListenPort = 0
	if err := c.Validate(); err == nil {
		t.Error("expected error for port 0")
	}
	c = DefaultConfig()
	c.LogLevel = "trace"
	if err := c.Validate(); err == nil {
		t.Error("expected error for bad log level")
	}
}

func TestValidateRejectsBadWindowSize(t *testing.T) {
	c := DefaultConfig()
	c.ChromeWidth = 0
	if err := c.Validate(); err == nil {
		t.Error("expected error for chrome_width 0")
	}
	c = DefaultConfig()
	c.ChromeHeight = -1
	if err := c.Validate(); err == nil {
		t.Error("expected error for chrome_height -1")
	}
}
