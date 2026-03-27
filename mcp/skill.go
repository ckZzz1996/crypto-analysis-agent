package mcp

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ──────────────────────────────────────────────────────────────────────────────
// Skill — reusable prompt template (MCP "Prompt" equivalent)
//
// A Skill encapsulates domain expertise as a structured prompt template.
// Skills can be loaded from Go code or from Markdown files.
//
// Markdown format:
//
//	---
//	name: crypto_analysis
//	description: 加密货币综合分析技能
//	category: analysis
//	tags: crypto,analysis,price
//	---
//	<prompt content here>
//
// ──────────────────────────────────────────────────────────────────────────────

// Skill represents a reusable prompt template / domain expertise module.
type Skill struct {
	Name        string   `json:"name"`        // unique identifier, e.g. "crypto_analysis"
	Description string   `json:"description"` // human-readable description
	Category    string   `json:"category"`    // grouping: analysis / report / risk / tool / general
	Tags        []string `json:"tags"`        // searchable tags
	Content     string   `json:"content"`     // the actual prompt template content
}

// Render returns the skill content with optional variable substitution.
// Variables in the template use {{key}} format.
func (s *Skill) Render(vars map[string]string) string {
	result := s.Content
	for k, v := range vars {
		result = strings.ReplaceAll(result, "{{"+k+"}}", v)
	}
	return result
}

// ──────────────────────────────────────────────────────────────────────────────
// SkillRegistry — manages all registered skills
// ──────────────────────────────────────────────────────────────────────────────

// SkillRegistry stores and retrieves skills.
type SkillRegistry struct {
	mu     sync.RWMutex
	skills map[string]*Skill
}

// NewSkillRegistry creates an empty registry.
func NewSkillRegistry() *SkillRegistry {
	return &SkillRegistry{
		skills: make(map[string]*Skill),
	}
}

// Register adds a skill to the registry.
func (r *SkillRegistry) Register(s *Skill) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.skills[s.Name] = s
	log.Printf("[mcp/skill] registered: %s (%s)", s.Name, s.Category)
}

// Get returns a skill by name.
func (r *SkillRegistry) Get(name string) (*Skill, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.skills[name]
	return s, ok
}

// GetSkill implements SkillProvider.GetSkill — alias for Get.
func (r *SkillRegistry) GetSkill(name string) (*Skill, bool) {
	return r.Get(name)
}

// ListAll returns all registered skills.
func (r *SkillRegistry) ListAll() []*Skill {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]*Skill, 0, len(r.skills))
	for _, s := range r.skills {
		result = append(result, s)
	}
	return result
}

// ListByCategory returns skills matching the given category.
func (r *SkillRegistry) ListByCategory(category string) []*Skill {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var result []*Skill
	for _, s := range r.skills {
		if s.Category == category {
			result = append(result, s)
		}
	}
	return result
}

// ListByTag returns skills that have the given tag.
func (r *SkillRegistry) ListByTag(tag string) []*Skill {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var result []*Skill
	for _, s := range r.skills {
		for _, t := range s.Tags {
			if t == tag {
				result = append(result, s)
				break
			}
		}
	}
	return result
}

// Search returns skills whose name, description, or tags contain the query (case-insensitive).
func (r *SkillRegistry) Search(query string) []*Skill {
	r.mu.RLock()
	defer r.mu.RUnlock()
	q := strings.ToLower(query)
	var result []*Skill
	for _, s := range r.skills {
		if strings.Contains(strings.ToLower(s.Name), q) ||
			strings.Contains(strings.ToLower(s.Description), q) {
			result = append(result, s)
			continue
		}
		for _, t := range s.Tags {
			if strings.Contains(strings.ToLower(t), q) {
				result = append(result, s)
				break
			}
		}
	}
	return result
}

// Count returns the number of registered skills.
func (r *SkillRegistry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.skills)
}

// ──────────────────────────────────────────────────────────────────────────────
// SkillProvider — interface for agents to access skills
//
// This is the integration point with langchaingo agents.
// Agents call Resolve() with a task type and get back the relevant skill
// prompts to inject into their system messages.
// ──────────────────────────────────────────────────────────────────────────────

// SkillProvider is the interface agents use to retrieve domain expertise.
type SkillProvider interface {
	// Resolve returns rendered skill content for the given task type.
	// vars are substituted into {{key}} placeholders.
	Resolve(taskType string, vars map[string]string) string

	// ResolveMulti returns rendered content for multiple skill names.
	ResolveMulti(names []string, vars map[string]string) string

	// GetSkill returns a single skill by name.
	GetSkill(name string) (*Skill, bool)
}

// taskTypeSkillMap maps SubTask.Type values to relevant skill names.
// When a ReAct agent runs a task, it looks up the task type here to find
// which domain skill(s) to inject into the system prompt.
var taskTypeSkillMap = map[string][]string{
	"data":      {"crypto_price_analysis", "technical_analysis"},
	"research":  {"sentiment_analysis"},
	"sentiment": {"sentiment_analysis"},
	"report":    {"report_writing", "risk_assessment"},
	"reason":    {"crypto_price_analysis"},
	"rag":       {},
}

// Ensure SkillRegistry implements SkillProvider.
var _ SkillProvider = (*SkillRegistry)(nil)

// Resolve returns the combined rendered content of all skills mapped to
// the given taskType. Unknown task types return "".
func (r *SkillRegistry) Resolve(taskType string, vars map[string]string) string {
	names, ok := taskTypeSkillMap[taskType]
	if !ok || len(names) == 0 {
		return ""
	}
	return r.ResolveMulti(names, vars)
}

// ResolveMulti renders and concatenates multiple skills by name.
func (r *SkillRegistry) ResolveMulti(names []string, vars map[string]string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	var parts []string
	for _, name := range names {
		s, ok := r.skills[name]
		if !ok {
			continue
		}
		rendered := s.Render(vars)
		if rendered != "" {
			parts = append(parts, fmt.Sprintf("<!-- skill: %s -->\n%s", s.Name, rendered))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n\n---\n\n")
}

// ──────────────────────────────────────────────────────────────────────────────
// Markdown file loading
// ──────────────────────────────────────────────────────────────────────────────

// LoadSkillFromMarkdown parses a Markdown file into a Skill.
//
// Expected format:
//
//	---
//	name: skill_name
//	description: what this skill does
//	category: analysis
//	tags: tag1,tag2,tag3
//	---
//	# Prompt content here ...
func LoadSkillFromMarkdown(path string) (*Skill, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read skill file %s: %w", path, err)
	}

	content := string(data)
	skill := &Skill{}

	// Parse front-matter between --- delimiters
	if strings.HasPrefix(content, "---") {
		parts := strings.SplitN(content[3:], "---", 2)
		if len(parts) == 2 {
			parseFrontMatter(parts[0], skill)
			skill.Content = strings.TrimSpace(parts[1])
		} else {
			skill.Content = strings.TrimSpace(content)
		}
	} else {
		skill.Content = strings.TrimSpace(content)
	}

	// Fallback: derive name from filename if not set in front-matter
	if skill.Name == "" {
		base := filepath.Base(path)
		skill.Name = strings.TrimSuffix(base, filepath.Ext(base))
	}

	if skill.Category == "" {
		skill.Category = "general"
	}

	return skill, nil
}

// parseFrontMatter extracts key: value pairs from YAML-like front-matter.
func parseFrontMatter(raw string, skill *Skill) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])

		switch key {
		case "name":
			skill.Name = val
		case "description":
			skill.Description = val
		case "category":
			skill.Category = val
		case "tags":
			for _, t := range strings.Split(val, ",") {
				t = strings.TrimSpace(t)
				if t != "" {
					skill.Tags = append(skill.Tags, t)
				}
			}
		}
	}
}

// LoadSkillsFromDir loads all .md files from a directory into the registry.
func (r *SkillRegistry) LoadSkillsFromDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read skills dir %s: %w", dir, err)
	}

	loaded := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		skill, err := LoadSkillFromMarkdown(path)
		if err != nil {
			log.Printf("[mcp/skill] Warning: failed to load %s: %v", path, err)
			continue
		}
		r.Register(skill)
		loaded++
	}

	log.Printf("[mcp/skill] loaded %d skill(s) from %s", loaded, dir)
	return nil
}
