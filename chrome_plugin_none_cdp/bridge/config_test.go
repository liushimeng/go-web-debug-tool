package bridge

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLoadConfigCreatesPersistentRandomToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "bridge.conf")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.AuthToken) != 64 {
		t.Fatalf("token length = %d, want 64", len(cfg.AuthToken))
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("config mode = %o, want 600", info.Mode().Perm())
		}
	}
	reloaded, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.AuthToken != cfg.AuthToken {
		t.Fatal("token changed across reload")
	}
}

func TestLoadConfigDoesNotOverwriteInvalidJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bridge.conf")
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected invalid JSON error")
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "{broken" {
		t.Fatal("invalid config was overwritten")
	}
}

func TestConfigSecurityValidation(t *testing.T) {
	for _, host := range []string{"0.0.0.0", "::", "example.com", "192.168.1.2"} {
		cfg := DefaultConfig()
		cfg.AuthToken = strings.Repeat("x", 64)
		cfg.ListenHost = host
		if err := cfg.Validate(); err == nil {
			t.Errorf("host %q was accepted", host)
		}
	}
	cfg := DefaultConfig()
	cfg.AuthToken = strings.Repeat("x", 64)
	cfg.ExtensionOrigin = "https://example.com"
	if err := cfg.Validate(); err == nil {
		t.Fatal("non-extension origin was accepted")
	}
}
