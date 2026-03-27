// Package prompt provides a versioned prompt registry backed by YAML files.
//
// Design goals:
//   - Prompts live in human-editable YAML files, not buried in Go source
//   - Every prompt has an ID, version, and active flag
//   - Registry supports hot-reload: PUT /api/v1/prompts/reload refreshes all
//   - Agents fall back to hardcoded strings if the registry doesn't have an entry
//
// YAML file format (one prompt per file):
//
//	id: reflect_system
//	version: v2
//	active: true
//	vars:
//	  extra_context: ""
//	template: |
//	  You are a senior quality reviewer...
//	  {{.extra_context}}
//
// Usage:
//
//	reg := prompt.NewRegistry()
//	_ = reg.LoadDir("prompt/prompts")
//	sys := reg.GetRendered("reflect_system", map[string]string{"extra_context": "..."})
package prompt

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/goccy/go-yaml"
)

// ──────────────────────────────────────────────
// Prompt model
// ──────────────────────────────────────────────

// Prompt represents one versioned prompt template.
type Prompt struct {
	ID       string            `yaml:"id"`
	Version  string            `yaml:"version"`
	Active   bool              `yaml:"active"`
	Template string            `yaml:"template"`
	Vars     map[string]string `yaml:"vars"` // default variable values
}

// Render substitutes {{.Key}} placeholders with values from vars.
// Provided vars override default Vars; unresolved placeholders are left intact.
func (p *Prompt) Render(vars map[string]string) string {
	result := p.Template
	merged := make(map[string]string, len(p.Vars)+len(vars))
	for k, v := range p.Vars {
		merged[k] = v
	}
	for k, v := range vars {
		merged[k] = v
	}
	for k, v := range merged {
		result = strings.ReplaceAll(result, "{{."+k+"}}", v)
	}
	return result
}

// ──────────────────────────────────────────────
// Registry
// ──────────────────────────────────────────────

// Registry manages versioned prompts loaded from YAML files.
// It is safe for concurrent use.
type Registry struct {
	mu      sync.RWMutex
	prompts map[string]*Prompt // "id:version" → prompt
	active  map[string]*Prompt // "id" → active version
	dir     string
}

// NewRegistry creates an empty prompt registry.
func NewRegistry() *Registry {
	return &Registry{
		prompts: make(map[string]*Prompt),
		active:  make(map[string]*Prompt),
	}
}

// LoadDir loads all *.yaml files from dir.
// Returns an error only if dir cannot be read; individual file errors are logged
// and skipped to be tolerant of partially-migrated prompts directories.
func (r *Registry) LoadDir(dir string) error {
	r.dir = dir
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("prompt registry: read dir %q: %w", dir, err)
	}
	count := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		if err := r.LoadFile(filepath.Join(dir, e.Name())); err != nil {
			log.Printf("[prompt] Warning: %v (skipped)", err)
			continue
		}
		count++
	}
	log.Printf("[prompt] Loaded %d prompt(s) from %s", count, dir)
	return nil
}

// LoadFile loads a single YAML prompt file and registers it.
func (r *Registry) LoadFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("prompt registry: read %q: %w", path, err)
	}
	var p Prompt
	if err := yaml.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("prompt registry: parse %q: %w", path, err)
	}
	if p.ID == "" {
		return fmt.Errorf("prompt registry: missing 'id' in %q", path)
	}
	if p.Version == "" {
		p.Version = "v1"
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.prompts[p.ID+":"+p.Version] = &p
	// active = last file with active:true wins; or first seen if none marked active
	if p.Active {
		r.active[p.ID] = &p
	} else if _, ok := r.active[p.ID]; !ok {
		r.active[p.ID] = &p
	}
	return nil
}

// ──────────────────────────────────────────────
// Read API
// ──────────────────────────────────────────────

// Get returns the raw template of the active version for id, or "" if not found.
func (r *Registry) Get(id string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if p, ok := r.active[id]; ok {
		return p.Template
	}
	return ""
}

// GetRendered returns the active prompt rendered with the given variables.
// Returns "" if id is not registered (callers should fall back to hardcoded strings).
func (r *Registry) GetRendered(id string, vars map[string]string) string {
	r.mu.RLock()
	p, ok := r.active[id]
	r.mu.RUnlock()
	if !ok {
		return ""
	}
	return p.Render(vars)
}

// GetWithFallback returns the rendered prompt if registered, otherwise returns fallback.
func (r *Registry) GetWithFallback(id string, vars map[string]string, fallback string) string {
	if s := r.GetRendered(id, vars); s != "" {
		return s
	}
	return fallback
}

// GetVersion returns a specific version of a prompt, or "" if not found.
func (r *Registry) GetVersion(id, version string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if p, ok := r.prompts[id+":"+version]; ok {
		return p.Template
	}
	return ""
}

// Has returns true if the registry has an active prompt for id.
func (r *Registry) Has(id string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.active[id]
	return ok
}

// List returns all registered prompt IDs with their active versions.
func (r *Registry) List() []map[string]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]map[string]string, 0, len(r.active))
	for id, p := range r.active {
		out = append(out, map[string]string{
			"id":      id,
			"version": p.Version,
			"active":  "true",
			"length":  fmt.Sprintf("%d", len(p.Template)),
		})
	}
	return out
}

// Reload re-reads all YAML files from the configured directory (hot reload).
func (r *Registry) Reload() error {
	if r.dir == "" {
		return fmt.Errorf("prompt registry: no directory configured for reload")
	}
	r.mu.Lock()
	r.prompts = make(map[string]*Prompt)
	r.active = make(map[string]*Prompt)
	r.mu.Unlock()
	return r.LoadDir(r.dir)
}

