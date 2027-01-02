package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSessionRolloverDefaults(t *testing.T) {
	cfg := Default()
	if !cfg.EnterpriseReuseOnRewrite {
		t.Error("EnterpriseReuseOnRewrite should default to true")
	}
	if cfg.EnterpriseFreshSessionMaxChars != 200000 {
		t.Errorf("EnterpriseFreshSessionMaxChars = %d, want 200000", cfg.EnterpriseFreshSessionMaxChars)
	}
}

func TestLoadSessionRolloverOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	body := `{"enterprise_reuse_session_on_rewrite": false, "enterprise_fresh_session_max_chars": 0}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.EnterpriseReuseOnRewrite {
		t.Error("enterprise_reuse_session_on_rewrite=false was not applied")
	}
	if cfg.EnterpriseFreshSessionMaxChars != 0 {
		t.Errorf("EnterpriseFreshSessionMaxChars = %d, want 0", cfg.EnterpriseFreshSessionMaxChars)
	}
}
