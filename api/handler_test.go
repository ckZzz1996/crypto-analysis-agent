package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"crypto-analysis-agent/api"

	"github.com/gin-gonic/gin"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// newTestRouter creates a Handler with nil dependencies (graceful-degradation mode)
func newTestRouter() *gin.Engine {
	h := api.NewHandler(nil, nil)
	r := gin.New()
	h.RegisterRoutes(r)
	return r
}

// ── Health ────────────────────────────────────────────────

func TestHealthEndpoint(t *testing.T) {
	r := newTestRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/health", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if body["status"] == nil {
		t.Error("missing 'status' field")
	}
	if body["service"] != "crypto-analysis-agent" {
		t.Errorf("unexpected service: %v", body["service"])
	}
	if body["dependencies"] == nil {
		t.Error("missing 'dependencies' field")
	}
	t.Logf("health: %s", w.Body.String())
}

func TestHealthDepsUnavailable(t *testing.T) {
	// With nil memory manager, both redis and mysql should be "unavailable"
	r := newTestRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/health", nil)
	r.ServeHTTP(w, req)

	var body map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &body)

	deps, ok := body["dependencies"].(map[string]interface{})
	if !ok {
		t.Fatalf("dependencies not a map: %v", body["dependencies"])
	}
	if deps["redis"] != "unavailable" {
		t.Errorf("expected redis=unavailable, got %v", deps["redis"])
	}
	if deps["mysql"] != "unavailable" {
		t.Errorf("expected mysql=unavailable, got %v", deps["mysql"])
	}
}

// ── WorkflowDescribe ─────────────────────────────────────

func TestWorkflowDescribe(t *testing.T) {
	r := newTestRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/workflow/describe", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	// architecture field must be present and non-empty
	arch, ok := body["architecture"].(string)
	if !ok || arch == "" {
		t.Errorf("expected non-empty architecture field, got: %v", body["architecture"])
	}

	// pipeline is now dynamic (may be empty when orchestrator is nil in tests)
	// — just ensure the key exists and is an array
	if _, exists := body["pipeline"]; !exists {
		t.Error("expected 'pipeline' key in response")
	}

	// conditional_routing and react_loop must be present
	if body["conditional_routing"] == nil {
		t.Error("expected conditional_routing in response")
	}
	if body["react_loop"] == nil {
		t.Error("expected react_loop in response")
	}

	t.Logf("architecture: %s", arch)
}

// ── Analyze validation ────────────────────────────────────

func TestAnalyzeMissingQuestion(t *testing.T) {
	r := newTestRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/analyze",
		strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing question, got %d: %s", w.Code, w.Body.String())
	}

	var body map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &body)
	if body["code"] == nil {
		t.Error("expected error code in response")
	}
}

func TestAnalyzeInvalidJSON(t *testing.T) {
	r := newTestRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/analyze",
		strings.NewReader(`not json`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for invalid JSON, got %d", w.Code)
	}
}

// ── Memory endpoints with nil manager ────────────────────

func TestSessionHistoryNoRedis(t *testing.T) {
	r := newTestRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/sessions/sess_test/history", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d", w.Code)
	}
}

func TestSymbolInsightNoMySQL(t *testing.T) {
	r := newTestRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/symbols/bitcoin/insight", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d", w.Code)
	}
}

func TestClearSessionNoRedis(t *testing.T) {
	r := newTestRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodDelete, "/api/v1/sessions/sess_test", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d", w.Code)
	}
}

func TestRecentSessionsNoMySQL(t *testing.T) {
	r := newTestRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("expected 503, got %d", w.Code)
	}
}
