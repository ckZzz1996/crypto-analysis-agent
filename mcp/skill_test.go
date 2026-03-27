package mcp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSkillRender(t *testing.T) {
	s := &Skill{
		Name:    "test_skill",
		Content: "Hello {{name}}, you are analyzing {{symbol}}.",
	}

	result := s.Render(map[string]string{
		"name":   "Agent",
		"symbol": "BTC",
	})

	expected := "Hello Agent, you are analyzing BTC."
	if result != expected {
		t.Errorf("Render() = %q, want %q", result, expected)
	}
}

func TestSkillRenderNoVars(t *testing.T) {
	s := &Skill{Content: "No variables here."}
	result := s.Render(nil)
	if result != "No variables here." {
		t.Errorf("Render(nil) = %q", result)
	}
}

func TestSkillRegistryBasic(t *testing.T) {
	r := NewSkillRegistry()

	r.Register(&Skill{Name: "a", Category: "analysis", Tags: []string{"crypto", "price"}})
	r.Register(&Skill{Name: "b", Category: "report", Tags: []string{"writing"}})
	r.Register(&Skill{Name: "c", Category: "analysis", Tags: []string{"onchain"}})

	if r.Count() != 3 {
		t.Fatalf("Count() = %d, want 3", r.Count())
	}

	// Get
	s, ok := r.Get("a")
	if !ok || s.Name != "a" {
		t.Error("Get('a') failed")
	}
	_, ok = r.Get("nonexistent")
	if ok {
		t.Error("Get('nonexistent') should return false")
	}

	// ListAll
	all := r.ListAll()
	if len(all) != 3 {
		t.Errorf("ListAll() = %d, want 3", len(all))
	}

	// ListByCategory
	analysis := r.ListByCategory("analysis")
	if len(analysis) != 2 {
		t.Errorf("ListByCategory('analysis') = %d, want 2", len(analysis))
	}

	// ListByTag
	crypto := r.ListByTag("crypto")
	if len(crypto) != 1 {
		t.Errorf("ListByTag('crypto') = %d, want 1", len(crypto))
	}

	// Search
	results := r.Search("onchain")
	if len(results) != 1 || results[0].Name != "c" {
		t.Errorf("Search('onchain') unexpected: %v", results)
	}
}

func TestLoadSkillFromMarkdown(t *testing.T) {
	// Create temp file
	dir := t.TempDir()
	path := filepath.Join(dir, "test_skill.md")

	content := `---
name: my_skill
description: A test skill
category: analysis
tags: tag1,tag2,tag3
---
You are a {{role}}.

Analyze {{symbol}} price trends.
`
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}

	skill, err := LoadSkillFromMarkdown(path)
	if err != nil {
		t.Fatal(err)
	}

	if skill.Name != "my_skill" {
		t.Errorf("Name = %q, want 'my_skill'", skill.Name)
	}
	if skill.Description != "A test skill" {
		t.Errorf("Description = %q", skill.Description)
	}
	if skill.Category != "analysis" {
		t.Errorf("Category = %q, want 'analysis'", skill.Category)
	}
	if len(skill.Tags) != 3 {
		t.Errorf("Tags = %v, want 3 tags", skill.Tags)
	}

	rendered := skill.Render(map[string]string{
		"role":   "analyst",
		"symbol": "ETH",
	})
	if rendered == "" {
		t.Error("Render returned empty")
	}
	if !contains(rendered, "analyst") || !contains(rendered, "ETH") {
		t.Errorf("Render did not substitute vars: %s", rendered)
	}
}

func TestLoadSkillFromMarkdownNoFrontMatter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "simple.md")

	if err := os.WriteFile(path, []byte("Just plain content."), 0644); err != nil {
		t.Fatal(err)
	}

	skill, err := LoadSkillFromMarkdown(path)
	if err != nil {
		t.Fatal(err)
	}

	if skill.Name != "simple" {
		t.Errorf("Name = %q, want 'simple' (from filename)", skill.Name)
	}
	if skill.Category != "general" {
		t.Errorf("Category = %q, want 'general' (default)", skill.Category)
	}
	if skill.Content != "Just plain content." {
		t.Errorf("Content = %q", skill.Content)
	}
}

func TestLoadSkillsFromDir(t *testing.T) {
	dir := t.TempDir()

	// Create 2 skill files and 1 non-md file
	for _, f := range []struct {
		name, content string
	}{
		{"skill_a.md", "---\nname: skill_a\ncategory: analysis\n---\nContent A"},
		{"skill_b.md", "---\nname: skill_b\ncategory: report\n---\nContent B"},
		{"readme.txt", "not a skill"},
	} {
		if err := os.WriteFile(filepath.Join(dir, f.name), []byte(f.content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	r := NewSkillRegistry()
	if err := r.LoadSkillsFromDir(dir); err != nil {
		t.Fatal(err)
	}
	if r.Count() != 2 {
		t.Errorf("Count() = %d, want 2 (only .md files)", r.Count())
	}
}

func TestSkillProviderResolve(t *testing.T) {
	r := NewSkillRegistry()
	r.Register(&Skill{Name: "crypto_price_analysis", Category: "analysis", Content: "Price skill for {{symbol}}"})
	r.Register(&Skill{Name: "technical_analysis", Category: "analysis", Content: "TA skill"})
	r.Register(&Skill{Name: "report_writing", Category: "report", Content: "Report skill"})

	// Resolve "data" → should include crypto_price_analysis + technical_analysis
	result := r.Resolve("data", map[string]string{"symbol": "BTC"})
	if result == "" {
		t.Error("Resolve('data') returned empty")
	}
	if !contains(result, "Price skill for BTC") {
		t.Error("Resolve('data') missing crypto_price_analysis content")
	}
	if !contains(result, "TA skill") {
		t.Error("Resolve('data') missing technical_analysis content")
	}

	// Resolve "rag" → should return empty (no skills mapped)
	result = r.Resolve("rag", nil)
	if result != "" {
		t.Errorf("Resolve('rag') = %q, want empty", result)
	}

	// Resolve unknown → should return empty
	result = r.Resolve("unknown_type", nil)
	if result != "" {
		t.Errorf("Resolve('unknown_type') = %q, want empty", result)
	}
}

func TestSkillProviderResolveMulti(t *testing.T) {
	r := NewSkillRegistry()
	r.Register(&Skill{Name: "a", Content: "AAA"})
	r.Register(&Skill{Name: "b", Content: "BBB"})

	result := r.ResolveMulti([]string{"a", "b", "nonexistent"}, nil)
	if !contains(result, "AAA") || !contains(result, "BBB") {
		t.Errorf("ResolveMulti missing content: %s", result)
	}
	if contains(result, "nonexistent") {
		t.Error("ResolveMulti should skip nonexistent skills")
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsStr(s, substr))
}

func containsStr(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
