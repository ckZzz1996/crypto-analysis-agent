package prompt_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"crypto-analysis-agent/prompt"
)

// writeYAML is a helper that writes a YAML prompt file to a temp directory.
func writeYAML(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatalf("writeYAML: %v", err)
	}
}

// ─── Prompt.Render ────────────────────────────────────────────────────────────

func TestPromptRenderNoVars(t *testing.T) {
	p := &prompt.Prompt{Template: "Hello, world!"}
	got := p.Render(nil)
	if got != "Hello, world!" {
		t.Errorf("unexpected: %q", got)
	}
}

func TestPromptRenderSubstitution(t *testing.T) {
	p := &prompt.Prompt{
		Template: "Asset: {{.symbol}} — {{.extra}}",
		Vars:     map[string]string{"extra": "default"},
	}
	got := p.Render(map[string]string{"symbol": "BTC"})
	if !strings.Contains(got, "BTC") {
		t.Errorf("missing symbol: %q", got)
	}
	if !strings.Contains(got, "default") {
		t.Errorf("missing default extra: %q", got)
	}
}

func TestPromptRenderVarOverride(t *testing.T) {
	p := &prompt.Prompt{
		Template: "{{.x}}",
		Vars:     map[string]string{"x": "old"},
	}
	got := p.Render(map[string]string{"x": "new"})
	if got != "new" {
		t.Errorf("expected 'new', got %q", got)
	}
}

func TestPromptRenderUnknownPlaceholderKept(t *testing.T) {
	p := &prompt.Prompt{Template: "{{.unknown}}"}
	got := p.Render(nil)
	// Unknown placeholders should remain as-is
	if got != "{{.unknown}}" {
		t.Errorf("expected placeholder kept, got %q", got)
	}
}

// ─── Registry: LoadFile ──────────────────────────────────────────────────────

func TestLoadFileMissingID(t *testing.T) {
	dir := t.TempDir()
	writeYAML(t, dir, "bad.yaml", "version: v1\nactive: true\ntemplate: hi\n")
	reg := prompt.NewRegistry()
	if err := reg.LoadFile(filepath.Join(dir, "bad.yaml")); err == nil {
		t.Error("expected error for missing id")
	}
}

func TestLoadFileDefaultVersion(t *testing.T) {
	dir := t.TempDir()
	writeYAML(t, dir, "p.yaml", "id: myp\nactive: true\ntemplate: hello\n")
	reg := prompt.NewRegistry()
	if err := reg.LoadFile(filepath.Join(dir, "p.yaml")); err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if !reg.Has("myp") {
		t.Error("expected registry to have 'myp'")
	}
	// version defaults to v1
	if reg.GetVersion("myp", "v1") != "hello" {
		t.Error("expected v1 template 'hello'")
	}
}

// ─── Registry: LoadDir ───────────────────────────────────────────────────────

func TestLoadDirMultiplePrompts(t *testing.T) {
	dir := t.TempDir()
	writeYAML(t, dir, "a.yaml", "id: a\nversion: v1\nactive: true\ntemplate: alpha\n")
	writeYAML(t, dir, "b.yaml", "id: b\nversion: v1\nactive: true\ntemplate: beta\n")
	writeYAML(t, dir, "ignore.txt", "not yaml")
	reg := prompt.NewRegistry()
	if err := reg.LoadDir(dir); err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if !reg.Has("a") || !reg.Has("b") {
		t.Error("expected both prompts loaded")
	}
}

func TestLoadDirBadFileSkipped(t *testing.T) {
	dir := t.TempDir()
	writeYAML(t, dir, "good.yaml", "id: good\nversion: v1\nactive: true\ntemplate: ok\n")
	writeYAML(t, dir, "bad.yaml", "no_id_here: true\ntemplate: oops\n")
	reg := prompt.NewRegistry()
	if err := reg.LoadDir(dir); err != nil {
		t.Fatalf("LoadDir should not fail on bad file: %v", err)
	}
	// good.yaml should still be loaded
	if !reg.Has("good") {
		t.Error("expected 'good' prompt loaded despite bad.yaml")
	}
}

// ─── Registry: Get / GetRendered / GetWithFallback ──────────────────────────

func TestGetMissing(t *testing.T) {
	reg := prompt.NewRegistry()
	if reg.Get("nonexistent") != "" {
		t.Error("expected empty string for missing prompt")
	}
}

func TestGetRendered(t *testing.T) {
	dir := t.TempDir()
	writeYAML(t, dir, "greet.yaml",
		"id: greet\nversion: v1\nactive: true\ntemplate: \"Hello {{.name}}!\"\nvars:\n  name: World\n")
	reg := prompt.NewRegistry()
	_ = reg.LoadDir(dir)

	got := reg.GetRendered("greet", map[string]string{"name": "Go"})
	if got != "Hello Go!" {
		t.Errorf("unexpected rendered: %q", got)
	}

	// Default var kicks in when not overridden
	got2 := reg.GetRendered("greet", nil)
	if got2 != "Hello World!" {
		t.Errorf("expected default var, got %q", got2)
	}
}

func TestGetWithFallback(t *testing.T) {
	reg := prompt.NewRegistry()
	got := reg.GetWithFallback("missing", nil, "fallback text")
	if got != "fallback text" {
		t.Errorf("expected fallback, got %q", got)
	}
}

// ─── Registry: versioning & active flag ─────────────────────────────────────

func TestActiveVersionWins(t *testing.T) {
	dir := t.TempDir()
	// v1 is inactive, v2 is active
	writeYAML(t, dir, "v1.yaml", "id: thing\nversion: v1\nactive: false\ntemplate: old\n")
	writeYAML(t, dir, "v2.yaml", "id: thing\nversion: v2\nactive: true\ntemplate: new\n")
	reg := prompt.NewRegistry()
	_ = reg.LoadDir(dir)

	if reg.Get("thing") != "new" {
		t.Errorf("expected active v2 template, got %q", reg.Get("thing"))
	}
	if reg.GetVersion("thing", "v1") != "old" {
		t.Error("v1 template should still be accessible by version")
	}
}

// ─── Registry: List ──────────────────────────────────────────────────────────

func TestList(t *testing.T) {
	dir := t.TempDir()
	writeYAML(t, dir, "x.yaml", "id: x\nversion: v1\nactive: true\ntemplate: x\n")
	writeYAML(t, dir, "y.yaml", "id: y\nversion: v2\nactive: true\ntemplate: y\n")
	reg := prompt.NewRegistry()
	_ = reg.LoadDir(dir)

	list := reg.List()
	if len(list) != 2 {
		t.Errorf("expected 2 entries, got %d", len(list))
	}
	for _, entry := range list {
		if entry["id"] == "" || entry["version"] == "" {
			t.Errorf("incomplete list entry: %v", entry)
		}
	}
}

// ─── Registry: Reload ────────────────────────────────────────────────────────

func TestReload(t *testing.T) {
	dir := t.TempDir()
	writeYAML(t, dir, "r.yaml", "id: r\nversion: v1\nactive: true\ntemplate: first\n")
	reg := prompt.NewRegistry()
	_ = reg.LoadDir(dir)

	if reg.Get("r") != "first" {
		t.Fatal("initial load failed")
	}

	// Update the file and reload
	writeYAML(t, dir, "r.yaml", "id: r\nversion: v1\nactive: true\ntemplate: second\n")
	if err := reg.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if reg.Get("r") != "second" {
		t.Errorf("expected 'second' after reload, got %q", reg.Get("r"))
	}
}

func TestReloadNoDir(t *testing.T) {
	reg := prompt.NewRegistry()
	if err := reg.Reload(); err == nil {
		t.Error("expected error when no dir configured")
	}
}

// ─── Registry: LoadDir on real prompt files ──────────────────────────────────

func TestLoadRealPrompts(t *testing.T) {
	reg := prompt.NewRegistry()
	if err := reg.LoadDir("prompts"); err != nil {
		t.Skipf("prompts dir not available: %v", err)
	}
	list := reg.List()
	if len(list) == 0 {
		t.Error("expected at least one prompt loaded from prompts/")
	}
	for _, entry := range list {
		t.Logf("  %-24s %s (len=%s)", entry["id"], entry["version"], entry["length"])
	}
}

