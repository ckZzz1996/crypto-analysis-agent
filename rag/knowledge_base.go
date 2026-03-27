package rag

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	inframilvus "crypto-analysis-agent/infra/milvus"
	"crypto-analysis-agent/model"
)

// ──────────────────────────────────────────────
// 配置与选项
// ──────────────────────────────────────────────

// RAGOptConfig 持有 KnowledgeBase 的全局优化开关。
type RAGOptConfig struct {
	ScoreThreshold        float32 // 最低余弦相似度（0 = 不过滤）
	HyDE                  bool    // 启用假设文档嵌入
	MultiQuery            bool    // 启用多查询 + RRF 融合
	Rerank                bool    // 启用 LLM 精排（默认 false，有额外 LLM 开销）
	ContextualCompression bool    // 启用上下文压缩（默认 false，有额外 LLM 开销）
	ChunkSize             int     // 语义分块大小（字符数），0 = 不分块
	ChunkOverlap          int     // 分块重叠字符数
}

// DefaultRAGOptConfig 返回合理的默认值。
func DefaultRAGOptConfig() RAGOptConfig {
	return RAGOptConfig{
		ScoreThreshold:        0.70,
		HyDE:                  true,
		MultiQuery:            true,
		Rerank:                false,
		ContextualCompression: false,
		ChunkSize:             0,
		ChunkOverlap:          100,
	}
}

// maxParallelLLM 限制精排/压缩的最大并发 LLM 调用数，防止打爆 rate limit。
const maxParallelLLM = 5

// QueryOpts 是单次调用对全局配置的覆盖项。
type QueryOpts struct {
	Filter            string // Milvus 布尔表达式，如 `topic like "btc%"`
	DisableHyDE       bool
	DisableMultiQuery bool
}

// KnowledgeBaseOption 是 NewKnowledgeBase 的函数选项。
type KnowledgeBaseOption func(*KnowledgeBase)

// WithLLMFn 注入 LLM 生成函数，用于 HyDE、多查询扩展、精排和压缩。
func WithLLMFn(fn func(ctx context.Context, prompt string) (string, error)) KnowledgeBaseOption {
	return func(kb *KnowledgeBase) { kb.llmFn = fn }
}

// WithRAGOptConfig 覆盖默认 RAGOptConfig。
func WithRAGOptConfig(cfg RAGOptConfig) KnowledgeBaseOption {
	return func(kb *KnowledgeBase) { kb.cfg = cfg }
}

// ──────────────────────────────────────────────
// KnowledgeBase
// ──────────────────────────────────────────────

type KnowledgeBase struct {
	store *VectorStore
	llmFn func(ctx context.Context, prompt string) (string, error)
	cfg   RAGOptConfig
}

func NewKnowledgeBase(store *VectorStore, opts ...KnowledgeBaseOption) *KnowledgeBase {
	kb := &KnowledgeBase{store: store, cfg: DefaultRAGOptConfig()}
	for _, o := range opts {
		o(kb)
	}
	return kb
}

// Initialize 向量库首次初始化，写入种子语料（自动去重 + 分块）。
func (kb *KnowledgeBase) Initialize(ctx context.Context) error {
	if err := kb.store.EnsureCollection(ctx); err != nil {
		return err
	}
	docs := getCryptoKnowledgeDocs()
	stored := 0
	for i, doc := range docs {
		// FIX#3: Initialize 与 IngestDocuments 保持一致，走分块逻辑
		for _, chunk := range kb.chunkDoc(doc) {
			if exists, err := kb.store.Exists(ctx, chunk.ID); err == nil && exists {
				continue
			}
			if err := kb.store.Store(ctx, &chunk); err != nil {
				log.Printf("[rag] Warning: 种子文档 %s 存储失败: %v", chunk.ID, err)
				continue
			}
			stored++
		}
		if (i+1)%5 == 0 {
			log.Printf("[rag] 已存储 %d/%d 种子文档", i+1, len(docs))
		}
	}
	log.Printf("[rag] 知识库初始化完成，共 %d 篇文档（新增 %d 块）", len(docs), stored)
	return nil
}

// Query 主入口，路由到 QueryAdvanced。
func (kb *KnowledgeBase) Query(ctx context.Context, question string, topK int) (string, error) {
	return kb.QueryAdvanced(ctx, question, topK, QueryOpts{})
}

// QueryAdvanced 完整优化链：
//
//  1. Metadata Filter + Score Threshold
//  2. HyDE（假设文档嵌入）— 仅对原始查询生成
//  3. Multi-Query 并行展开 + RRF 融合
//  4. LLM Reranking（可选，cfg.Rerank）
//  5. Contextual Compression（可选，cfg.ContextualCompression）
func (kb *KnowledgeBase) QueryAdvanced(ctx context.Context, question string, topK int, opts QueryOpts) (string, error) {
	if kb.store == nil {
		return "", nil
	}

	useHyDE := kb.cfg.HyDE && !opts.DisableHyDE && kb.llmFn != nil
	useMultiQ := kb.cfg.MultiQuery && !opts.DisableMultiQuery && kb.llmFn != nil
	useRerank := kb.cfg.Rerank && kb.llmFn != nil
	useCompress := kb.cfg.ContextualCompression && kb.llmFn != nil

	// Rerank 需要更大候选池
	fetchK := topK * 3
	if useRerank {
		fetchK = topK * 5
	}
	searchOpts := inframilvus.SearchOptions{
		TopK:           fetchK,
		ScoreThreshold: kb.cfg.ScoreThreshold,
		Filter:         opts.Filter,
	}

	var allResults [][]model.KnowledgeDoc

	if useMultiQ {
		queries := kb.expandQuery(ctx, question)
		log.Printf("[rag] 多查询扩展：%d 个变体，问题=%q", len(queries), truncate(question, 60))

		// FIX#2: HyDE 只对原始查询生成假设文档，扩展查询直接搜索
		var hydeDoc string
		if useHyDE {
			hydeDoc = kb.generateHypoDoc(ctx, question)
		}

		type partialResult struct {
			docs []model.KnowledgeDoc
			err  error
		}
		ch := make(chan partialResult, len(queries))
		for i, q := range queries {
			go func(idx int, q string) {
				// FIX#4: goroutine 检查 context 取消
				select {
				case <-ctx.Done():
					ch <- partialResult{nil, ctx.Err()}
					return
				default:
				}
				searchQ := q
				// 只有原始查询(idx==0)使用 HyDE 文档，扩展变体直接搜索
				if useHyDE && idx == 0 {
					searchQ = hydeDoc
				}
				docs, err := kb.store.SearchWithOptions(ctx, searchQ, searchOpts)
				ch <- partialResult{docs, err}
			}(i, q)
		}
		for range queries {
			r := <-ch
			if r.err != nil {
				log.Printf("[rag] 搜索变体失败: %v", r.err)
				continue
			}
			allResults = append(allResults, r.docs)
		}
	} else {
		searchQ := question
		if useHyDE {
			searchQ = kb.generateHypoDoc(ctx, question)
		}
		docs, err := kb.store.SearchWithOptions(ctx, searchQ, searchOpts)
		if err != nil {
			return "", fmt.Errorf("知识库查询失败: %w", err)
		}
		allResults = append(allResults, docs)
	}

	if len(allResults) == 0 {
		return "", nil
	}

	// Step 3: RRF 融合
	merged := reciprocalRankFusion(allResults, 60.0)

	// Step 4（可选）: LLM 精排 — 在压缩前用完整文本打分
	rerankPool := topK * 2
	if len(merged) < rerankPool {
		rerankPool = len(merged)
	}
	candidates := merged[:rerankPool]

	if useRerank {
		candidates = kb.rerankDocs(ctx, question, candidates)
		log.Printf("[rag] 精排完成：%d 个候选", len(candidates))
	}

	if len(candidates) > topK {
		candidates = candidates[:topK]
	}
	if len(candidates) == 0 {
		return "", nil
	}

	// Step 5（可选）: 上下文压缩
	if useCompress {
		candidates = kb.compressDocs(ctx, question, candidates)
		log.Printf("[rag] 上下文压缩完成：%d 篇", len(candidates))
	}

	log.Printf("[rag] 检索完成：%d 篇 (HyDE=%v MultiQ=%v Rerank=%v Compress=%v threshold=%.2f)",
		len(candidates), useHyDE, useMultiQ, useRerank, useCompress, kb.cfg.ScoreThreshold)
	return formatDocs(candidates), nil
}

// IngestDocuments 批量摄入文档，支持语义分块和去重。
func (kb *KnowledgeBase) IngestDocuments(ctx context.Context, docs []model.KnowledgeDoc) (int, error) {
	if kb.store == nil {
		return 0, fmt.Errorf("向量存储不可用")
	}
	if err := kb.store.EnsureCollection(ctx); err != nil {
		return 0, err
	}
	ingested, skipped := 0, 0
	for _, doc := range docs {
		for _, chunk := range kb.chunkDoc(doc) {
			if exists, err := kb.store.Exists(ctx, chunk.ID); err == nil && exists {
				skipped++
				continue
			}
			if err := kb.store.Store(ctx, &chunk); err != nil {
				log.Printf("[rag] Warning: 文档块 %s 摄入失败: %v", chunk.ID, err)
				continue
			}
			ingested++
		}
	}
	if skipped > 0 {
		log.Printf("[rag] 摄入 %d 块（%d 块重复跳过，共 %d 篇原始文档）", ingested, skipped, len(docs))
	} else {
		log.Printf("[rag] 摄入 %d 块（共 %d 篇原始文档）", ingested, len(docs))
	}
	return ingested, nil
}

// IngestAnalysisReport 将完成的分析报告写入向量库。
func (kb *KnowledgeBase) IngestAnalysisReport(ctx context.Context, report *model.ResearchReport) error {
	if kb.store == nil || report == nil {
		return nil
	}
	content := report.Conclusion
	if content == "" && report.FullMarkdown != "" {
		runes := []rune(report.FullMarkdown)
		if len(runes) > 1000 {
			runes = runes[:1000]
		}
		content = string(runes)
	}
	if content == "" {
		return nil
	}
	docID := fmt.Sprintf("report-%s-%d", report.Symbol, report.GeneratedAt.Unix())
	if exists, err := kb.store.Exists(ctx, docID); err == nil && exists {
		return nil
	}
	doc := model.KnowledgeDoc{
		ID:      docID,
		Topic:   report.Symbol + "_analysis",
		Source:  "self_generated",
		Content: fmt.Sprintf("[%s] %s analysis: %s", report.GeneratedAt.Format("2006-01-02"), report.DisplayName, content),
	}
	return kb.store.Store(ctx, &doc)
}

// StartBackgroundRefresh 启动后台定期摄入 goroutine。
func (kb *KnowledgeBase) StartBackgroundRefresh(ctx context.Context, interval time.Duration, refreshFn func(ctx context.Context) []model.KnowledgeDoc) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				log.Printf("[rag] 后台刷新已停止")
				return
			case <-ticker.C:
				docs := refreshFn(ctx)
				if len(docs) > 0 {
					n, err := kb.IngestDocuments(ctx, docs)
					if err != nil {
						log.Printf("[rag] 后台刷新失败: %v", err)
					} else {
						log.Printf("[rag] 后台刷新：摄入 %d 块", n)
					}
				}
			}
		}
	}()
	log.Printf("[rag] 后台刷新已启动（间隔=%s）", interval)
}

// ──────────────────────────────────────────────
// HyDE：假设文档嵌入
// ──────────────────────────────────────────────

const hydePrompt = `You are a crypto expert. Write a 3-4 sentence factual passage that directly answers the following question. Output only the passage with no commentary, headings, or bullet points.

Question: %s`

func (kb *KnowledgeBase) generateHypoDoc(ctx context.Context, question string) string {
	if kb.llmFn == nil {
		return question
	}
	hypo, err := kb.llmFn(ctx, fmt.Sprintf(hydePrompt, question))
	if err != nil {
		log.Printf("[rag] HyDE 生成失败，使用原始查询: %v", err)
		return question
	}
	hypo = strings.TrimSpace(hypo)
	if hypo == "" {
		return question
	}
	log.Printf("[rag] HyDE 生成假设文档 %d 字符", len(hypo))
	return hypo
}

// ──────────────────────────────────────────────
// 多查询扩展
// ──────────────────────────────────────────────

const expandQueryPrompt = `Generate 2 alternative search queries for the following crypto question. The queries should approach the topic from different angles. Output ONLY the queries, one per line, no numbering, no extra text.

Original question: %s`

func (kb *KnowledgeBase) expandQuery(ctx context.Context, question string) []string {
	queries := []string{question}
	if kb.llmFn == nil {
		return queries
	}
	expanded, err := kb.llmFn(ctx, fmt.Sprintf(expandQueryPrompt, question))
	if err != nil {
		log.Printf("[rag] 查询扩展失败: %v", err)
		return queries
	}
	for _, line := range strings.Split(expanded, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.EqualFold(line, question) {
			continue
		}
		queries = append(queries, line)
		if len(queries) >= 3 {
			break
		}
	}
	return queries
}

// ──────────────────────────────────────────────
// RRF：倒数排名融合
// ──────────────────────────────────────────────

func reciprocalRankFusion(results [][]model.KnowledgeDoc, k float64) []model.KnowledgeDoc {
	scores := make(map[string]float64)
	docMap := make(map[string]model.KnowledgeDoc)
	for _, docs := range results {
		for rank, doc := range docs {
			if doc.ID == "" {
				continue
			}
			scores[doc.ID] += 1.0 / (k + float64(rank+1))
			if _, seen := docMap[doc.ID]; !seen {
				docMap[doc.ID] = doc
			}
		}
	}
	type scored struct {
		doc   model.KnowledgeDoc
		score float64
	}
	ranked := make([]scored, 0, len(scores))
	for id, s := range scores {
		d := docMap[id]
		d.Score = float32(s)
		ranked = append(ranked, scored{d, s})
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
	merged := make([]model.KnowledgeDoc, len(ranked))
	for i, r := range ranked {
		merged[i] = r.doc
	}
	return merged
}

// ──────────────────────────────────────────────
// LLM 精排（Reranking）
// ──────────────────────────────────────────────

const rerankPrompt = `Rate the relevance of the following document to the question on a scale of 0-10. Output ONLY a single integer, nothing else.

Question: %s

Document: %s`

// rerankDocs 并行调用 LLM 对每篇候选文档打分，按分数降序返回。
// FIX#1: 用信号量限制最大并发 LLM 调用数。
// FIX#4: goroutine 检查 ctx 取消。
// FIX#5: 精排分数单独存储，不覆盖 Score 字段原始含义。
func (kb *KnowledgeBase) rerankDocs(ctx context.Context, question string, docs []model.KnowledgeDoc) []model.KnowledgeDoc {
	if len(docs) <= 1 || kb.llmFn == nil {
		return docs
	}
	scores := make([]float64, len(docs))
	sem := make(chan struct{}, maxParallelLLM) // FIX#1: 信号量限流
	var wg sync.WaitGroup
	for i, doc := range docs {
		wg.Add(1)
		go func(i int, content string) {
			defer wg.Done()
			select {
			case <-ctx.Done(): // FIX#4: 尊重 context 取消
				scores[i] = 0
				return
			case sem <- struct{}{}: // 获取信号量
			}
			defer func() { <-sem }() // 释放信号量
			scores[i] = kb.scoreDoc(ctx, question, content)
		}(i, doc.Content)
	}
	wg.Wait()

	type entry struct {
		i int
		s float64
	}
	idx := make([]entry, len(docs))
	for i, s := range scores {
		idx[i] = entry{i, s}
	}
	sort.Slice(idx, func(a, b int) bool { return idx[a].s > idx[b].s })

	ranked := make([]model.KnowledgeDoc, len(docs))
	for pos, e := range idx {
		d := docs[e.i]
		// FIX#5: Score 字段统一为精排分数（0-10），明确语义
		d.Score = float32(e.s)
		ranked[pos] = d
	}
	return ranked
}

// scoreDoc 调用 LLM 给单篇文档打 0-10 相关性分，失败时返回中性分 5.0。
func (kb *KnowledgeBase) scoreDoc(ctx context.Context, question, content string) float64 {
	resp, err := kb.llmFn(ctx, fmt.Sprintf(rerankPrompt, question, truncate(content, 400)))
	if err != nil {
		return 5.0
	}
	for _, word := range strings.Fields(strings.TrimSpace(resp)) {
		if s, e := strconv.ParseFloat(word, 64); e == nil {
			if s < 0 {
				s = 0
			}
			if s > 10 {
				s = 10
			}
			return s
		}
	}
	return 5.0
}

// ──────────────────────────────────────────────
// 上下文压缩（Contextual Compression）
// ──────────────────────────────────────────────

const compressionPrompt = `Extract from the following document only the sentences that are directly relevant to the question. Output ONLY the extracted text. If the entire document is relevant, output it as-is. Do not add any commentary.

Question: %s

Document: %s`

// compressDocs 并行压缩每篇文档，只保留与问题相关的句子。
// FIX#1: 用信号量限制最大并发 LLM 调用数。
// FIX#4: goroutine 检查 ctx 取消。
func (kb *KnowledgeBase) compressDocs(ctx context.Context, question string, docs []model.KnowledgeDoc) []model.KnowledgeDoc {
	if kb.llmFn == nil {
		return docs
	}
	compressed := make([]model.KnowledgeDoc, len(docs))
	copy(compressed, docs)
	sem := make(chan struct{}, maxParallelLLM) // FIX#1: 信号量限流
	var wg sync.WaitGroup
	for i := range compressed {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			select {
			case <-ctx.Done(): // FIX#4: 尊重 context 取消
				return
			case sem <- struct{}{}:
			}
			defer func() { <-sem }()
			compressed[i].Content = kb.compressChunk(ctx, question, compressed[i].Content)
		}(i)
	}
	wg.Wait()
	return compressed
}

// FIX#6: 用 rune 长度判断，对中文更准确。
func (kb *KnowledgeBase) compressChunk(ctx context.Context, question, content string) string {
	out, err := kb.llmFn(ctx, fmt.Sprintf(compressionPrompt, question, content))
	if err != nil {
		return content
	}
	out = strings.TrimSpace(out)
	if len([]rune(out)) < 10 { // FIX#6: 用 rune 长度，10 个字符更合理
		return content
	}
	return out
}

// ──────────────────────────────────────────────
// 语义分块（Semantic Chunking）
// ──────────────────────────────────────────────

// chunkDoc 将长文档切分为带重叠的小块。
// ChunkSize <= 0 或内容不超过 ChunkSize 时直接返回原文档。
// 每块 ID 格式："{parentID}-c{n}"。
func (kb *KnowledgeBase) chunkDoc(doc model.KnowledgeDoc) []model.KnowledgeDoc {
	size := kb.cfg.ChunkSize
	if size <= 0 {
		return []model.KnowledgeDoc{doc}
	}
	runes := []rune(doc.Content)
	if len(runes) <= size {
		return []model.KnowledgeDoc{doc}
	}
	overlap := kb.cfg.ChunkOverlap
	if overlap < 0 {
		overlap = 0
	}
	if overlap >= size {
		overlap = size / 4
	}
	step := size - overlap
	if step <= 0 {
		step = size
	}

	var chunks []model.KnowledgeDoc
	n := 0
	for start := 0; start < len(runes); start += step {
		end := start + size
		if end > len(runes) {
			end = len(runes)
		}
		chunks = append(chunks, model.KnowledgeDoc{
			ID:      fmt.Sprintf("%s-c%d", doc.ID, n),
			Topic:   doc.Topic,
			Source:  doc.Source,
			Content: string(runes[start:end]),
		})
		n++
		if end == len(runes) {
			break
		}
	}
	return chunks
}

// ──────────────────────────────────────────────
// 辅助函数
// ──────────────────────────────────────────────

func formatDocs(docs []model.KnowledgeDoc) string {
	var sb strings.Builder
	sb.WriteString("=== Relevant Background Knowledge ===\n\n")
	for i, doc := range docs {
		if doc.Score > 0 {
			sb.WriteString(fmt.Sprintf("[%d] (Source: %s, Topic: %s, Score: %.3f)\n%s\n\n",
				i+1, doc.Source, doc.Topic, doc.Score, doc.Content))
		} else {
			sb.WriteString(fmt.Sprintf("[%d] (Source: %s, Topic: %s)\n%s\n\n",
				i+1, doc.Source, doc.Topic, doc.Content))
		}
	}
	return sb.String()
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ──────────────────────────────────────────────
// 种子语料
// ──────────────────────────────────────────────

func getCryptoKnowledgeDocs() []model.KnowledgeDoc {
	return []model.KnowledgeDoc{
		{ID: "btc-halving", Topic: "btc_history", Source: "internal",
			Content: "Bitcoin Halving: Every ~4 years, Bitcoin's block reward is cut in half. This reduces new BTC supply issuance, historically triggering bull runs due to supply shock. Halvings occurred in 2012, 2016, 2020, and 2024. The 2024 halving reduced block rewards from 6.25 BTC to 3.125 BTC. Historically, BTC price tends to surge 12-18 months post-halving."},
		{ID: "btc-etf", Topic: "btc_regulation", Source: "internal",
			Content: "Bitcoin Spot ETF: In January 2024, the SEC approved multiple Bitcoin spot ETFs in the US, including from BlackRock (IBIT), Fidelity (FBTC), and others. This was a landmark event opening crypto investment to institutional and retail investors via traditional brokerage accounts. ETF approval historically leads to significant capital inflows and price appreciation."},
		{ID: "btc-fundamentals", Topic: "btc_history", Source: "internal",
			Content: "Bitcoin Fundamentals: Bitcoin (BTC) is the first and largest cryptocurrency by market cap. It has a fixed supply of 21 million coins. It operates as a decentralized peer-to-peer payment system secured by Proof-of-Work mining. Bitcoin is often called 'digital gold' and is considered a store of value and inflation hedge by many investors."},
		{ID: "eth-fundamentals", Topic: "eth_mechanism", Source: "internal",
			Content: "Ethereum Fundamentals: Ethereum (ETH) is a programmable blockchain platform supporting smart contracts and decentralized applications (dApps). In 2022, Ethereum transitioned from Proof-of-Work to Proof-of-Stake (The Merge), reducing energy consumption by ~99.95%. ETH also benefits from EIP-1559 fee burning mechanism which makes it deflationary under high usage."},
		{ID: "macro-crypto", Topic: "macro_economics", Source: "internal",
			Content: "Macro Factors Affecting Crypto: 1) Interest Rates - Lower rates push investors toward risk assets like crypto. Fed rate cuts are generally bullish for crypto. 2) Inflation - High inflation drives demand for BTC as hedge. 3) USD strength - Inverse correlation: weak USD often bullish for crypto. 4) Risk-on/Risk-off - Crypto is risk-on asset; stock market rallies often correlate with crypto rallies."},
		{ID: "crypto-regulation", Topic: "crypto_policy", Source: "internal",
			Content: "Crypto Regulation Timeline: Key events include China's crypto bans (2017, 2021), US SEC ETF approvals (2024), EU MiCA regulation (2024), El Salvador making BTC legal tender (2021). Regulatory clarity generally positive for institutional adoption. US government stance and SEC actions are major market movers."},
		{ID: "ta-basics", Topic: "technical_analysis", Source: "internal",
			Content: "Technical Analysis Basics: MA (Moving Average) - MA7 vs MA30 crossovers signal trend changes. Golden cross (MA50 above MA200) is bullish. RSI (Relative Strength Index) - 0-100 scale. RSI>70 overbought, RSI<30 oversold. RSI 50-70 generally bullish momentum. MACD - Measures momentum. Positive MACD histogram indicates bullish momentum. MACD line crossing signal line upward is buy signal."},
		{ID: "btc-cycles", Topic: "btc_history", Source: "internal",
			Content: "Bitcoin Market Cycles: BTC typically follows 4-year cycles aligned with halvings. Phase 1 (accumulation): Post-bear market bottom, low volatility. Phase 2 (markup): Gradual price increase, mainstream media attention. Phase 3 (distribution): Euphoric rally, retail FOMO, price peak. Phase 4 (decline): Correction phase, often 70-85% drawdown from ATH. Identifying cycle phase helps predict future price direction."},
		{ID: "defi-overview", Topic: "defi", Source: "internal",
			Content: "DeFi (Decentralized Finance): DeFi protocols enable lending, borrowing, trading and yield farming without intermediaries. Total Value Locked (TVL) is a key metric. High TVL indicates ecosystem health. Major DeFi protocols: Uniswap (DEX), Aave (lending), MakerDAO (stablecoins). DeFi activity correlates with ETH and broader altcoin market health."},
		{ID: "institutional-adoption", Topic: "institutional", Source: "internal",
			Content: "Institutional Crypto Adoption: Major institutional players: MicroStrategy (holds 200k+ BTC), Tesla, BlackRock, Fidelity. Institutional buying provides strong price floor support. Grayscale Bitcoin Trust (GBTC) was major institutional vehicle before ETF approval. Futures markets (CME Bitcoin Futures) are key institutional trading venues. Open interest on CME indicates institutional positioning."},
	}
}
