package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/tmc/langchaingo/llms"
	lctools "github.com/tmc/langchaingo/tools"
)

// Tool is the interface every tool must implement.
// It extends langchaingo's tools.Tool with structured parameters for function calling.
type Tool interface {
	lctools.Tool // Name(), Description(), Call(ctx, input string) (string, error)

	// Parameters returns a JSON Schema-compatible map describing arguments
	Parameters() map[string]interface{}

	// Execute runs the tool with structured arguments (used by MCP/tool-calling)
	Execute(ctx context.Context, args map[string]interface{}) (string, error)
}

// ToLLMTool converts our Tool to a langchaingo llms.Tool for function calling
func ToLLMTool(t Tool) llms.Tool {
	paramsJSON, _ := json.Marshal(t.Parameters())
	return llms.Tool{
		Type: "function",
		Function: &llms.FunctionDefinition{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters:  json.RawMessage(paramsJSON),
		},
	}
}

// ToLLMTools converts a slice of Tools to langchaingo llms.Tool slice
func ToLLMTools(tools []Tool) []llms.Tool {
	result := make([]llms.Tool, len(tools))
	for i, t := range tools {
		result[i] = ToLLMTool(t)
	}
	return result
}

// Dispatcher is the interface for executing tools by name.
// Both ToolDispatcher and ResilientDispatcher implement this.
type Dispatcher interface {
	Execute(ctx context.Context, name string, args map[string]interface{}) (string, error)
	Get(name string) (Tool, bool)
}

// ToolDispatcher dispatches tool calls by name.
// It includes an output summarizer that prepends a human-readable one-liner
// to raw tool output, reducing LLM token usage by ~50%.
type ToolDispatcher struct {
	tools       map[string]Tool
	summarizers map[string]OutputSummarizer
}

// OutputSummarizer takes raw tool output and returns a concise human-readable summary.
// If it returns "", no summary is prepended.
type OutputSummarizer func(raw string) string

// NewToolDispatcher creates a new ToolDispatcher from a list of tools.
// Built-in summarizers are registered automatically for known tools.
func NewToolDispatcher(tools ...Tool) *ToolDispatcher {
	m := make(map[string]Tool, len(tools))
	for _, t := range tools {
		m[t.Name()] = t
	}
	d := &ToolDispatcher{
		tools:       m,
		summarizers: buildDefaultSummarizers(),
	}
	return d
}

// Execute dispatches a tool call by name with structured args.
// If a summarizer is registered, the output is enhanced with a concise summary prefix.
func (d *ToolDispatcher) Execute(ctx context.Context, name string, args map[string]interface{}) (string, error) {
	t, ok := d.tools[name]
	if !ok {
		return "", fmt.Errorf("tool '%s' not found", name)
	}
	raw, err := t.Execute(ctx, args)
	if err != nil {
		return "", err
	}
	return d.enhance(name, raw), nil
}

// Get returns the tool by name (ok=false if not found)
func (d *ToolDispatcher) Get(name string) (Tool, bool) {
	t, ok := d.tools[name]
	return t, ok
}

// ToolNames returns the names of all registered tools.
func (d *ToolDispatcher) ToolNames() []string {
	names := make([]string, 0, len(d.tools))
	for name := range d.tools {
		names = append(names, name)
	}
	return names
}

// Handler returns a function suitable for llm.ChatWithTools toolHandler
func (d *ToolDispatcher) Handler(ctx context.Context) func(name string, args map[string]interface{}) (string, error) {
	return func(name string, args map[string]interface{}) (string, error) {
		return d.Execute(ctx, name, args)
	}
}

// enhance prepends a human-readable summary to raw tool output.
// Format: "📊 <one-liner summary>\n[raw] <original JSON>"
// If no summarizer is registered or it returns "", the raw output is returned as-is.
func (d *ToolDispatcher) enhance(toolName, raw string) string {
	fn, ok := d.summarizers[toolName]
	if !ok {
		return raw
	}
	summary := fn(raw)
	if summary == "" {
		return raw
	}
	// Cap raw data to avoid bloating context
	maxRaw := 800
	trimmed := raw
	if len([]rune(trimmed)) > maxRaw {
		trimmed = string([]rune(trimmed)[:maxRaw]) + "…[truncated]"
	}
	return fmt.Sprintf("%s\n[raw] %s", summary, trimmed)
}

// ──────────────────────────────────────────────────────────────────────────────
// Built-in output summarizers
// ──────────────────────────────────────────────────────────────────────────────

func buildDefaultSummarizers() map[string]OutputSummarizer {
	return map[string]OutputSummarizer{
		"get_crypto_price":       summarizePrice,
		"get_technical_analysis": summarizeTechnical,
		"search_crypto_news":     summarizeNews,
		"search_social_media":    summarizeSocial,
		"get_onchain_data":       summarizeOnchain,
		"get_macro_indicators":   summarizeMacro,
	}
}

func summarizePrice(raw string) string {
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return ""
	}
	name, _ := data["name"].(string)
	price, _ := data["current_price"].(float64)
	pct24h, _ := data["price_change_pct_24h"].(float64)
	mcap, _ := data["market_cap"].(float64)
	vol, _ := data["volume_24h"].(float64)
	if price == 0 {
		return ""
	}
	dir := "↗️"
	if pct24h < 0 {
		dir = "↘️"
	}
	return fmt.Sprintf("📊 %s 价格 $%.2f，24h %s %.2f%%，市值 $%.1fB，成交量 $%.1fB",
		name, price, dir, pct24h, mcap/1e9, vol/1e9)
}

func summarizeTechnical(raw string) string {
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return ""
	}
	rsi, _ := data["rsi14"].(float64)
	ma7, _ := data["ma7"].(float64)
	ma30, _ := data["ma30"].(float64)
	trend, _ := data["trend"].(string)
	if rsi == 0 {
		return ""
	}
	rsiLabel := "中性"
	if rsi > 70 {
		rsiLabel = "超买"
	} else if rsi < 30 {
		rsiLabel = "超卖"
	}
	return fmt.Sprintf("📈 RSI=%.1f(%s) MA7=$%.0f MA30=$%.0f 趋势=%s", rsi, rsiLabel, ma7, ma30, trend)
}

func summarizeNews(raw string) string {
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return ""
	}
	total, _ := data["total"].(float64)
	items, ok := data["items"].([]interface{})
	if !ok || len(items) == 0 {
		return ""
	}
	topTitle := ""
	if first, ok := items[0].(map[string]interface{}); ok {
		topTitle, _ = first["title"].(string)
	}
	if len([]rune(topTitle)) > 60 {
		topTitle = string([]rune(topTitle)[:60]) + "…"
	}
	return fmt.Sprintf("📰 共 %d 条新闻，头条：%s", int(total), topTitle)
}

func summarizeSocial(raw string) string {
	var posts []interface{}
	if err := json.Unmarshal([]byte(raw), &posts); err != nil {
		return ""
	}
	if len(posts) == 0 {
		return ""
	}
	return fmt.Sprintf("💬 获取到 %d 条社交帖子", len(posts))
}

func summarizeOnchain(raw string) string {
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return ""
	}
	parts := []string{"⛓️ 链上数据"}
	if hr, ok := data["hash_rate_gh"].(float64); ok {
		parts = append(parts, fmt.Sprintf("算力=%.0f GH/s", hr))
	}
	if txs, ok := data["transactions_24h"].(float64); ok {
		parts = append(parts, fmt.Sprintf("24h交易=%dk", int(txs/1000)))
	}
	if blocks, ok := data["blocks_mined_24h"].(float64); ok {
		parts = append(parts, fmt.Sprintf("出块=%d", int(blocks)))
	}
	if fees, ok := data["fee_estimates"].(map[string]interface{}); ok {
		if fast, ok := fees["fastestFee"].(float64); ok {
			parts = append(parts, fmt.Sprintf("快速费率=%d sat/vB", int(fast)))
		}
	}
	if len(parts) <= 1 {
		return ""
	}
	return fmt.Sprintf("%s", joinParts(parts))
}

func summarizeMacro(raw string) string {
	var data map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return ""
	}
	parts := []string{"🌐 宏观指标"}
	if fg, ok := data["fear_greed"].(map[string]interface{}); ok {
		if current, ok := fg["current"].(map[string]interface{}); ok {
			val, _ := current["value"].(string)
			label, _ := current["label"].(string)
			parts = append(parts, fmt.Sprintf("恐贪指数=%s(%s)", val, label))
		}
	}
	if usd, ok := data["usd_strength"].(map[string]interface{}); ok {
		if assess, ok := usd["assessment"].(string); ok {
			parts = append(parts, assess)
		}
	}
	if len(parts) <= 1 {
		return ""
	}
	return fmt.Sprintf("%s", joinParts(parts))
}

func joinParts(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	result := parts[0]
	for _, p := range parts[1:] {
		result += " | " + p
	}
	return result
}
