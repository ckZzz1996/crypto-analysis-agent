# 📈 AI 投研 Agent — Crypto Investment Research Assistant

基于 **Go** 构建的多 Agent 协作加密货币投研系统。采用 **ReAct + Plan-and-Solve + Reflection** 三层架构，集成 7 种外部数据工具 + RAG 知识检索 + 双层记忆系统，用户输入一句自然语言即可自动生成完整的 Markdown 投研报告。

系统通过**四轮进阶优化 (P0/P1/P2/P3)** 覆盖成本控制、质量保障、复杂问题处理、容错恢复、自动化评测、生产可观测性六大维度。

---

## 🏗 系统架构

```
User Question
      │
      ▼
  Gin HTTP API
  ├── POST /api/v1/analyze          (JSON 一次性返回)
  └── POST /api/v1/analyze/stream   (SSE 实时推送步骤进度)
      │
      ▼
Orchestrator → workflow.Runner → GraphEngine
      │
      ├─ [-1] route (可选)    SemanticRouter (意图分类: price_query / comparison / macro / onchain / simple)
      │       ↳ 注入 IntentHint + PlanHint，steering 规划层任务组合
      │       ↳ price_query → 精简 pipeline (跳过新闻/情绪, 节省 60%+ token)
      │       ↳ comparison  → 强制触发 meta_plan 复杂路径
      │
      ├─ [0] meta_plan         MetaPlanner (LLM 判断是否需要拆解)
      │       ├─(simple: 单资产/单问题) → MetaSpecs 为空，跳到 [1] plan
      │       └─(complex: 多资产/多阶段) → 写入 MetaSpecs（SubPlan DAG）
      │               ↓ 跳过 [1] plan / [2] memory_load / [3] rag / [4] react
      │
      ├─ [0b] meta_execute     按 SubPlan DAG 波次执行，每个 SubPlan 独立完整 pipeline:
      │       │  Wave 0 (并发): sub_1(plan→react→synthesise→reflect) | sub_2(...)
      │       │  Wave 1 (串行，依赖Wave 0结论): sub_3(plan→react→synthesise→reflect)
      │       │                 ↳ 上游 SubPlanResult 注入下游 pipeline 上下文
      │       │                 ↳ 每个 SubPlan 内部禁止递归 meta 拆解
      │       │                 ↳ 所有 SubPlanResult 汇总后交给 [5] synthesise
      │       ↓
      ├─ [1] plan              PlanAndSolveAgent (LLM → ExecutionPlan)  ← 简单查询走这里
      │       │                 ↳ 多资产并行 (Symbols[])
      │       ├─(simple: 纯 reason)──────────────────────────────┐
      │       └─(complex: 需要工具)                              │
      │                │                                         │
      ├─ [2] memory_load    Redis 对话历史 + MySQL 历史分析 + 时序趋势 │
      ├─ [3] rag_retrieve   Milvus 向量检索 (增量更新 + 报告自动入库)  │
      ├─ [4] react_execute  ReActAgent (native function-calling)  │
      │       │ 按依赖波次并发，每个 SubTask 独立 ReAct 循环      │
      │       │ 工具: price / news / technical / sentiment / rag  │
      │       │       + onchain (链上) / macro (宏观)             │
      │       │ ↳ 自适应重规划 (DiscoveryAnalyzer 波间追加任务)   │
      │       │ ↳ 工具输出预处理 (OutputSummarizer 节省 50%+ token)│
      │       ↓                                                   │
      ├─ [5] synthesise     ReportAgent (轻/重模型路由) ←─────────┘
      │       │ ↳ 反面论据注入 (Devil's Advocate)
      │       ↓
      ├─ [6] reflect        LLMReflector (多维度评分 + 事实核查)
      │       │ ↳ 5 维度: 数据完整/推理深度/事实准确/可操作/平衡性
      │       │ ↳ 程序化事实核查 (价格/百分比/RSI 交叉验证)
      │       │ ↳ 反事实质疑 (counter_evidence 反面论据)
      │       ├─(score ≥ 0.75)── memory_save → END
      │       └─(score < 0.75)── supplement_execute → synthesise (loop, max 2x)
      │
      ├─ [7] memory_save    Redis + MySQL + RAG 自动入库
      │       ↳ 时序特征存储 (SymbolTimeseries)
      │       ↳ 报告自动向量化 (IngestAnalysisReport)
      │
      └─ [*] checkpoint     断点续跑 (Redis 快照, 崩溃恢复)
```

---

## 🛠 核心技术栈

| 技术 | 用途 |
|------|------|
| **Go 1.25** | 主语言，Goroutine 并行执行 |
| **langchaingo** | LLM 统一客户端 + native function-calling + embedding |
| **Gin** | HTTP API + SSE 流式推送 |
| **MCP (Model Context Protocol)** | 统一工具注册与调度层 |
| **Semantic Router** | 意图分类器（5 种 intent）：一次轻量 LLM 调用导向最优 pipeline 路径 |
| **Milvus** | 向量数据库 (HNSW + Cosine, 1536 维) |
| **Redis** | 短期记忆 (会话历史 + 价格/分析缓存) |
| **MySQL / GORM** | 长期记忆 (分析记录 + 情绪统计 + 时序特征) |
| **OpenAI / Claude / Gemini** | 多模型切换 + 轻/重路由，支持自定义 Base URL |
| **CoinGecko / NewsAPI / Twitter v2 / Reddit** | 外部数据源 |
| **Blockchain.com / Mempool.space / alternative.me** | 链上数据 + 宏观指标 (免费 API) |

---

## 📁 项目结构

```
investment-analysis-agent/
├── cmd/main.go                    # 入口：组装依赖，启动 Gin Server
├── api/handler.go                 # HTTP: /analyze, /analyze/stream (SSE), /health 等
├── agent/
│   ├── orchestrator.go            # 调度器：组装 Runner + MetaPlanner
│   ├── meta_planner.go            # 层级规划：复杂查询拆解为子 ExecutionPlan + MergeExecutionPlans 合并 + DecomposeAndMerge 实现 workflow.MetaDecomposer
│   ├── plan_and_solve.go          # Plan-and-Solve Agent → ExecutionPlan (LLM 拆解任务)
│   ├── react_agent.go             # ReAct Agent (native function-calling + Task Reflection)
│   ├── report_agent.go            # Report Agent → Markdown 投研报告 + 反面论据注入
│   ├── planner.go                 # Legacy Planner (兼容层)
│   ├── data_agent.go              # Data Agent (兼容层)
│   ├── research_agent.go          # Research Agent (兼容层)
│   └── sentiment_agent.go         # Sentiment Agent (兼容层)
├── workflow/
│   ├── engine.go                  # GraphEngine: 条件路由 + 循环 + 断点续跑接口
│   ├── runner.go                  # Runner: 注册所有节点 + 执行图
│   ├── steps.go                   # RouteStep / MetaPlanStep / PlanStep / ReActExecuteStep (+自适应重规划) / SynthesiseStep / MemorySaveStep
│   ├── reflect_step.go            # ReflectStep + 多维度评分 + 事实核查 + Devil's Advocate
│   ├── checkpoint.go              # RedisCheckpointStore：实现 CheckpointStore 接口，委托 infra/redis
│   └── types.go                   # Step 接口、State (sync.Mutex)、StepResult
├── infra/                         # ── 基础设施层（纯连接/CRUD，无业务逻辑）──
│   ├── redis/
│   │   ├── client.go              # Redis 连接初始化 (New → *Client)
│   │   ├── session.go             # 会话历史 + 价格/分析缓存 key/value 操作
│   │   ├── checkpoint.go          # 通用 JSON 快照存取 (CheckpointStore)
│   │   └── rate_limit.go          # ResilientDispatcher：分布式限流 + 熔断 + 重试 + Fallback
│   ├── mysql/
│   │   ├── client.go              # MySQL/GORM 连接 + AutoMigrate
│   │   └── repository.go          # GORM 模型定义 + 全部 CRUD 方法
│   └── milvus/
│       └── client.go              # Milvus 连接 + EnsureCollection + Store/Search
├── eval/
│   ├── evaluator.go               # 评测框架: TestCase / Evaluator / SummaryReport
│   └── evaluator_test.go          # 评测单元测试 (mock + 8 标准用例)
├── tools/
│   ├── base.go                    # Tool 接口 + ToolDispatcher + OutputSummarizer
│   ├── resilience.go              # ResilientDispatcher 薄适配层 → 委托 infra/redis
│   ├── price_tool.go              # get_crypto_price (CoinGecko)
│   ├── news_tool.go               # search_crypto_news (NewsAPI / CryptoPanic)
│   ├── twitter_tool.go            # search_social_media (Twitter v2 / Reddit)
│   ├── technical_tool.go          # get_technical_analysis (本地计算 MA/RSI/MACD)
│   ├── onchain_tool.go            # get_onchain_data (Blockchain.com / Mempool.space)
│   ├── macro_tool.go              # get_macro_indicators (Fear & Greed / USD 强弱)
│   └── rag_tool.go                # rag_search (Milvus 按需检索)
├── mcp/
│   ├── server.go                  # MCP Server: 工具注册
│   └── client.go                  # MCP Client: Agent 调用入口
├── routing/
│   └── router.go                  # SemanticRouter: 意图分类 (5 种 intent) → PlanHint 注入，price_query 精简 pipeline
├── prompt/
│   ├── registry.go                # 版本化提示词注册表：YAML 加载 + 热重载 (/api/v1/prompts/reload)
│   └── prompts/                   # plan_and_solve.yaml / react_reflection.yaml / report_synthesis.yaml 等
├── llm/
│   ├── client.go                  # langchaingo 客户端 (ChatWithPurpose 轻/重路由)
│   └── models.go                  # 多 Provider 模型配置 + Purpose 路由
├── memory/
│   ├── short_term.go              # 薄适配层 → 委托 infra/redis session/cache 操作
│   ├── long_term.go               # 薄适配层 → 委托 infra/mysql CRUD
│   └── manager.go                 # 统一 MemoryManager：LoadContext + SaveResult + 缓存代理
├── rag/
│   ├── vector_store.go            # 薄适配层 → 委托 infra/milvus，注入 llm.Embed 函数
│   ├── knowledge_base.go          # 知识库业务逻辑：IngestDocuments + 后台刷新 + 种子文档
│   └── knowledge_base_test.go     # RAG 单元测试 (50 tests: 分块/RRF/HyDE/Rerank/压缩/编码等)
├── observability/
│   ├── tracer.go                  # 内置 Span Tracer（零依赖，ring buffer，ctx 传播）
│   └── metrics.go                 # 全量 Prometheus 指标注册
├── model/types.go                 # 核心数据结构 (多维度评分/反事实/多资产/时序)
├── config/config.go               # 配置加载 + Validate() + Warnings()
├── monitoring/
│   ├── prometheus.yml             # Prometheus scrape 配置
│   └── grafana/
│       ├── provisioning/          # datasource + dashboard 自动 provision
│       └── dashboards/            # crypto-agent.json Grafana Dashboard
└── docker-compose.yml             # Milvus + Redis + MySQL + Prometheus + Grafana 一键启动
```

---

## 🚀 快速开始

### 1. 克隆并安装依赖

```bash
git clone <repo>
cd investment-analysis-agent
go mod tidy
```

### 2. 配置环境变量

```bash
cp .env.example .env
```

**最小必填**（只需 1 个 key 即可启动）：

```env
OPENAI_API_KEY=sk-xxx
```

**推荐配置**：

```env
OPENAI_API_KEY=sk-xxx              # [必填] LLM API Key
LLM_PROVIDER=openai                # [可选] openai | claude | gemini | azure
OPENAI_MODEL=gpt-4.1              # [可选] 留空用各 provider 最新模型
OPENAI_BASE_URL=                   # [可选] 自定义 base URL (代理/Ollama/Azure)
COINGECKO_API_KEY=                 # [降级] 留空可用，免费限速 ~30次/分
NEWS_API_KEY=xxx                   # [降级] 留空用 CryptoPanic 公开接口
TWITTER_BEARER_TOKEN=xxx           # [降级] 留空跳过 Twitter，用 Reddit
```

### 3. 启动基础设施

```bash
docker-compose up -d    # Milvus + Redis + MySQL
```

### 4. 运行

```bash
go run cmd/main.go
```

### 5. 测试

```bash
go test ./... -short               # 单元测试 (无需外部服务，9 包 129 用例全通过)
RUN_LIVE_TOOLS=1 go test ./tools/  # 集成测试 (调用真实 API)
```

**测试覆盖概览**：

| 包 | 测试文件 | 用例数 | 覆盖重点 |
|----|---------|--------|---------|
| `agent` | `agent_test.go` | 12 | Agent 创建、Plan JSON 解析、ReflectionRecord、MetaPlan |
| `api` | `handler_test.go` | 9 | Health/Describe/Analyze 端点、Session API、降级行为 |
| `eval` | `evaluator_test.go` | 3 | Mock 评测、标准用例校验、SummaryReport |
| `llm` | `client_test.go` | 9 | 多 Provider 创建、Custom Base URL、Purpose 路由 |
| `mcp` | `skill_test.go` | 多 | Skill 加载、渲染、变量替换 |
| `memory` | `memory_test.go` | 4 | Nil-safe Manager、PromptString、QuestionHash |
| **`rag`** | **`knowledge_base_test.go`** | **50** | **分块(中英文)、RRF 融合、HyDE、Multi-Query、Rerank 并发、上下文压缩、scoreDoc、formatDocs、种子文档、IngestReport 守卫、编码 roundtrip** |
| `tools` | `tools_test.go` | 7 | Onchain/Macro 工具注册、Dispatcher、OutputSummarizer |
| `workflow` | `workflow_test.go` | 多 | GraphEngine 路由、波次拓扑排序、Reflect 循环、Checkpoint |

---

## 📡 API 接口

### 分析 (一次性)

```bash
curl -X POST http://localhost:8080/api/v1/analyze \
  -H "Content-Type: application/json" \
  -d '{"question": "帮我分析 BTC 最近为什么涨"}'
```

### 分析 (SSE 流式)

```bash
curl -N -X POST http://localhost:8080/api/v1/analyze/stream \
  -H "Content-Type: application/json" \
  -d '{"question": "帮我分析 BTC 最近为什么涨"}'
```

**简单问题**（`meta_plan` 判断无需拆解，`plan` 正常执行）：
```
event: start       data: {"request_id":"req_xxx","session_id":"sess_xxx"}
event: step        data: {"step_name":"meta_plan","status":"done","duration_ms":310}
event: step        data: {"step_name":"plan","status":"done","duration_ms":820}
event: step        data: {"step_name":"react_execute","status":"done","duration_ms":3200}
event: report      data: {"request_id":"...","report":{...}}
event: done        data: {}
```

**复杂问题**（`meta_plan` 完成拆解，`meta_execute` 独立执行各 SubPlan，`plan`/`react` 被跳过）：
```
event: start       data: {"request_id":"req_xxx","session_id":"sess_xxx"}
event: step        data: {"step_name":"meta_plan","status":"done","duration_ms":1240}
event: step        data: {"step_name":"plan","status":"skipped"}
event: step        data: {"step_name":"memory_load","status":"skipped"}
event: step        data: {"step_name":"rag_retrieve","status":"skipped"}
event: step        data: {"step_name":"react_execute","status":"skipped"}
event: step        data: {"step_name":"meta_execute","status":"done","duration_ms":9600}
event: step        data: {"step_name":"synthesise","status":"done","duration_ms":2100}
event: report      data: {"request_id":"...","report":{...}}
event: done        data: {}
```

### 其他端点

| 端点 | 说明 |
|------|------|
| `GET /api/v1/health` | 健康检查 (含各依赖状态) |
| `GET /api/v1/workflow/describe` | Pipeline 拓扑 + 特性列表 |
| `GET /api/v1/sessions/:id/history` | 对话历史 |
| `DELETE /api/v1/sessions/:id` | 清除会话 |
| `GET /api/v1/symbols/:symbol/insight` | 币种历史聚合 |
| `GET /api/v1/symbols/:symbol/history` | 历史分析记录 |
| `GET /api/v1/sessions` | 最近会话 |

---

## 🤖 架构详解

### 三层 Agent 机制

| 层 | 机制 | 说明 |
|----|------|------|
| **规划层** | Plan-and-Solve | LLM 分解问题为带依赖 SubTask，拓扑排序后按波次并发 |
| **执行层** | ReAct (Native Function Calling) | langchaingo `llms.WithTools` 驱动，ToolCall → 执行 → ToolMessage 反馈 |
| **反思层** | Dual Reflection | Task 级 (每 3 轮自评) + Report 级 (多维度评分 + 事实核查 + Devil's Advocate) |

### MetaPlanner — 层级规划

`meta_plan` + `meta_execute` 两个节点共同构成层级规划，在 `plan` 节点之前运行。  
整个系统存在**两层 DAG**：

```
第一层 DAG — SubPlan 级（meta_execute 编排）
─────────────────────────────────────────────
sub_1 (分析 BTC) ──┐
sub_2 (分析 ETH) ──┤ Wave 0 并发（无依赖）
                   ↓ 等待 Wave 0 完成
sub_3 (对比)     ── Wave 1 串行（依赖 sub_1+sub_2 结论）


第二层 DAG — SubTask 级（react_execute 编排，每个 SubPlan 内部独立）
─────────────────────────────────────────────
sub_1 内部（由 PlanAndSolveAgent 拆分）:
  t1: fetch_price_btc   ┐
  t2: search_news_btc   ├─ Wave 0 并发
  t3: get_technical_btc ┘
  t4: reason_btc          Wave 1（依赖 t1+t2+t3）
  t5: report              Wave 2（依赖 t4）

sub_2 内部（同上，独立运行）:
  t1: fetch_price_eth   ┐
  t2: search_news_eth   ├─ Wave 0 并发
  ...

sub_3 内部（prior=[BTC报告, ETH报告] 已注入上下文）:
  t1: reason_compare    Wave 0（利用 prior 上下文推理）
  t2: report            Wave 1
```

完整执行流程：

```
用户问题
    │
    ▼
[meta_plan] MetaPlanner.Decompose()
    │
    ├─ simple → 跳到正常 plan 节点
    │
    └─ complex → 写入 MetaSpecs（SubPlan DAG）
            ↓
[meta_execute] 按 SubPlan DAG 波次执行
    │
    │  Wave 0 (并发，无依赖):
    │    sub_1: plan→[SubTask DAG]→synthesise→reflect → SubPlanResult{BTC报告}
    │    sub_2: plan→[SubTask DAG]→synthesise→reflect → SubPlanResult{ETH报告}
    │         ↓ 等待 Wave 0 全部完成
    │  Wave 1 (串行，依赖 sub_1+sub_2):
    │    sub_3: prior=[BTC报告, ETH报告] 注入上下文
    │           plan→[SubTask DAG]→synthesise→reflect → SubPlanResult{对比报告}
    │
    │  规则：
    │   ↳ 每个 SubPlan 跑独立的 GraphEngine（flat pipeline，无 meta 节点）
    │   ↳ 禁止递归拆解：SubPlan 内部不会再触发 MetaDecomposer
    │   ↳ SubPlan 内部的 SubTask 依然由 PlanAndSolveAgent 拆分并按 DAG 并发执行
    │   ↳ 上游 SubPlanResult 作为 priorResults 注入下游 pipeline 的 WorkflowContext
    │   ↳ 任意 SubPlan 失败降级为空结论，不阻塞后续波次
    ↓
[synthesise] 收到所有 SubPlanResults，合并生成最终报告
[reflect]    打分 → 不达标则 supplement → 循环
```

**触发拆解的典型场景：**

| 问题示例 | SubPlan DAG |
|----------|-------------|
| `对比 BTC 和 ETH 走势` | sub_1(BTC) \|\| sub_2(ETH) → sub_3(对比，依赖sub_1+sub_2) |
| `先分析 BTC 基本面，再技术对比 ETH` | sub_1(BTC基本面) \|\| sub_2(ETH技术) → sub_3(对比) |
| `如果 BTC 跌破 6 万分析影响` | sub_1(当前价格) → sub_2(压力位) → sub_3(情景推演) |
| `分析 BTC 最近为什么涨` | ❌ 不拆解，直接走 plan 流程 |

**任何错误均降级**：LLM 失败 / JSON 解析失败 → MetaSpecs 为空 → 走正常 plan 流程，不报错。



### 进阶优化 (P0/P1/P2)

| 级别 | 优化项 | 说明 |
|------|--------|------|
| P0 | 多模型协同 | 轻模型 (GPT-4o-mini) 处理工具调用，重模型 (GPT-4.1) 处理规划/合成/反思 |
| P0 | 工具输出预处理 | OutputSummarizer 为每个工具输出生成摘要，节省 50%+ token |
| P0 | 程序化事实核查 | $金额、百分比、RSI 与原始数据交叉验证，捕获数值幻觉 |
| P1 | 多维度 Reflection | 5 维评分：DataCompleteness / ReasoningDepth / FactualAccuracy / Actionability / Balance |
| P1 | 多资产并行 | ExecutionPlan.Symbols[] 支持多资产对比分析 |
| P1 | 链上 + 宏观工具 | get_onchain_data (算力/费率) + get_macro_indicators (恐贪指数/USD 强弱) |
| P1 | 时序特征存储 | SymbolTimeseries 记录 price/RSI/MA，LoadContext 自动注入趋势 |
| P1 | RAG 五阶段优化 | HyDE + Multi-Query/RRF + Score Threshold + LLM Rerank + Contextual Compression，Embedding Redis 缓存 + 语义分块 |
| P2 | 语义意图路由 | `routing.Router` 一次轻量 LLM 调用分类 5 种 intent，注入 `PlanHint` 导向 Planner；`price_query` 跳过新闻情绪任务（节省 60%+ token），`comparison` 强制触发 meta_plan，`onchain/macro` 优先对应工具 |
| P2 | 反事实质疑 | Devil's Advocate：Reflection 生成 counter_evidence，Synthesise 必须回应 |
| P2 | 自适应重规划 | DiscoveryAnalyzer 波间扫描，动态追加 SubTask |
| P2 | 断点续跑 | CheckpointStore (Redis) 每节点后快照，崩溃后恢复 |
| P2 | 层级规划 | MetaPlanner (`meta_plan`+`meta_execute`)：简单问题直通 `plan`；复杂问题拆成 SubPlan DAG，每个 SubPlan 独立跑完整 pipeline（plan→react→synthesise→reflect），上游结论注入下游上下文，禁止递归拆解，最终汇总所有 SubPlanResult 合成报告 |
| P2 | 评测回归 | eval.Evaluator + 8 个标准 TestCase，自动化质量回归 |

### 可用工具

| 工具名 | 数据来源 | API Key |
|--------|----------|---------|
| `get_crypto_price` | CoinGecko REST API | 可选 |
| `get_technical_analysis` | CoinGecko OHLCV → 本地计算 | 可选 |
| `search_crypto_news` | NewsAPI + CryptoPanic | 可选 (自动降级) |
| `search_social_media` | Twitter v2 + Reddit | 可选 (降级用 Reddit) |
| `get_onchain_data` | Blockchain.com + Mempool.space | 不需要 |
| `get_macro_indicators` | alternative.me + open.er-api.com | 不需要 |
| `rag_search` | Milvus 本地向量库 | 不需要 |

---

## 🧠 Memory 架构

### 短期 — Redis

| 功能 | TTL |
|------|-----|
| 会话对话历史 (最近 20 条) | 2h |
| 价格数据缓存 | 5min |
| 分析结果缓存 | 30min |
| 断点续跑快照 | 1h |

### 长期 — MySQL

| 表 | 内容 |
|----|------|
| `analysis_records` | 每次完整分析记录 |
| `symbol_insights` | 币种历史聚合 (分析次数、情绪分布、上次价格) |
| `session_summaries` | 会话汇总 |
| `symbol_timeseries` | 时序数据 (price/RSI/MA7/MA30/sentiment) |

---

## 🗄 RAG 知识库

### 四种模式

| 模式 | 时机 | 说明 |
|------|------|------|
| 前置注入 | ReAct 前 `rag_retrieve` 节点 | 向量检索背景知识注入 prompt |
| 按需检索 | ReAct 循环中 LLM 调用 `rag_search` | Agent 推理中自主检索 |
| 增量更新 | 分析完成后 | IngestAnalysisReport 报告结论自动入库 |
| 后台刷新 | 定时触发 | StartBackgroundRefresh 批量更新 |

### 五阶段检索优化链（`QueryAdvanced`）

```
用户问题
    │
    ├─ ① HyDE（假设文档嵌入）
    │     LLM 先生成假设性答案，用答案 embedding 检索，提升召回质量
    │     仅对原始查询生成，扩展变体直接搜索
    │
    ├─ ② Multi-Query + RRF 融合
    │     LLM 生成 2-3 个查询变体，并行搜索 Milvus
    │     Reciprocal Rank Fusion (k=60) 合并排名，消除单查询偏差
    │
    ├─ ③ Score Threshold + Metadata Filter
    │     余弦相似度 < 阈值 (默认 0.70) 的结果过滤
    │     支持 Milvus 布尔表达式 (如 topic like "btc%")
    │
    ├─ ④ LLM Reranking（可选）
    │     对候选文档逐一 LLM 打分 (0-10)，按分数重排
    │     最大并发 5 (maxParallelLLM semaphore)
    │
    └─ ⑤ Contextual Compression（可选）
          LLM 从每个检索块中提取与问题直接相关的句子
          < 10 rune 的压缩结果自动回退到原文
```

### 配置项

| 环境变量 | 默认值 | 说明 |
|---------|--------|------|
| `RAG_SCORE_THRESHOLD` | 0.70 | 最低余弦相似度 |
| `RAG_HYDE` | true | 启用 HyDE |
| `RAG_MULTI_QUERY` | true | 启用 Multi-Query + RRF |
| `RAG_RERANK` | false | 启用 LLM 精排（有额外开销）|
| `RAG_CONTEXTUAL_COMPRESSION` | false | 启用上下文压缩（有额外开销）|
| `RAG_CHUNK_SIZE` | 0 | 语义分块大小（0=不分块），支持中文 rune 分块 |
| `RAG_CHUNK_OVERLAP` | 100 | 分块重叠字符数 |

### 其他特性

- **Embedding 缓存**：Redis 缓存 embedding 向量（TTL 24h），避免重复 API 调用
- **语义分块**：rune 级分块 + overlap，正确处理 CJK 字符
- **种子文档**：内置 BTC/ETH/DeFi 等基础知识文档，`Initialize()` 时自动入库
- **报告自动入库**：每次分析完成后 `IngestAnalysisReport` 将结论向量化，系统越用越聪明
- **50 个单元测试**：覆盖分块/RRF/HyDE/Rerank/压缩/编码等全部核心逻辑

---

## ⚙️ 降级策略

所有外部依赖都有优雅降级，**只需一个 `OPENAI_API_KEY` 即可启动**：

| 依赖 | 缺失时行为 |
|------|-----------|
| CoinGecko API Key | 仍可请求，免费限速 |
| NewsAPI Key | 自动降级到 CryptoPanic 公开接口 |
| Twitter Bearer Token | 跳过 Twitter，仅用 Reddit |
| Redis | 会话历史 + 缓存禁用 |
| MySQL | 历史记录不持久化 |
| Milvus | RAG 功能禁用 |

---

## ⚠️ 免责声明

本项目仅供学习和研究目的，不构成任何投资建议。加密货币市场波动极大，请谨慎决策，风险自负。

---

## 🔧 架构优化记录（10 项）

### 🔴 高优先级（已完成）

#### 1. SSE 真实流式输出
- **改动**：`workflow/types.go` 加 `StepCallback`；`GraphEngine.runNode/skipNode` 每个节点完成后立即调用 `fireCallback`；`Runner.RunWithCallback` 透传 callback；`api/handler.go` 的 `AnalyzeStream` 使用 `RunWithCallback`，每节点完成即推 `event:step`。
- **效果**：客户端实时看到每步进度，不再等整个 pipeline 完成后一次性刷新。

#### 2. priorResults 注入 Planner/Synthesiser prompt
- **改动**：`agent/report_agent.go` `buildReportPrompt` 末尾注入上游 SubPlan 结论；`agent/plan_and_solve.go` 加 `CreatePlanWithContext`；`workflow/steps.go` `PlanStep` 通过 `ContextualPlanner` 接口自动选择有/无 prior context 的调用路径。
- **效果**：下游 SubPlan 生成的任务和报告可以直接引用上游分析结论，避免重复分析。

#### 3. SubPlan 失败上报 Reflect 扣分
- **改动**：`model/types.go` 加 `FailedSubPlanIDs`；`MetaExecuteStep` 收集失败 SubPlan ID；`workflow/reflect_step.go` 每个失败 SubPlan 扣 0.15 分并触发 `ShouldRetry`。
- **效果**：Reflect 层能感知 meta_execute 的部分失败，不再打虚高分数。

### 🟡 中优先级（已完成）

#### 4. ReAct early-stop（数据充分性检测）
- **改动**：`agent/react_agent.go` 加 `isSufficientData`：所有 `task.Tools` 均有成功 observation 后立即结束循环，不等 `maxReActCycles`。
- **效果**：数据充足时第 2-3 轮即可结束，减少 50%+ 冗余 LLM 调用。

#### 5. Scratchpad 语义截断（优先用 pad.Result）
- **改动**：`agent/report_agent.go` `buildReportPrompt` 里 scratchpad 注入改为优先使用 `pad.Result`（已由 `bestEffortResult` 生成的语义摘要），fallback 才截断原始 observation output，并识别 `[raw]` 分隔符只保留摘要部分。
- **效果**：Synthesiser 拿到的是语义完整的摘要，而非截断到一半的 JSON。

#### 6. SubPlan 级别缓存
- **改动**：`model/types.go` 加 `SubPlanCache map[string]*ResearchReport`；`workflow/steps.go` `SubPlanSpec.cacheKey()` 用 question MD5 hash；`MetaExecuteStep` 执行前查缓存，命中直接复用，完成后写入缓存。
- **效果**：同 session 内相同子问题（如多次对比分析中重复出现的 BTC 基础分析）不重复执行。

#### 7. 全局 LLM token budget
- **改动**：`model/types.go` 加 `LLMCallCount`/`MaxLLMCalls`（默认 60）；`workflow/types.go` `NewState` 初始化 `MaxLLMCalls=defaultMaxLLMCalls`；`workflow/reflect_step.go` 在 Reflect 前检查 budget，超限直接 accept（score=0.8）；每次 reflect 后递增计数。
- **效果**：极端情况下（N 个 SubPlan × 多次 reflect）总 LLM 调用不超过 60 次。

### 🟢 低优先级（已完成）

#### 8. 删除 MergeExecutionPlans 僵尸代码
- **改动**：删除 `agent/meta_planner.go` 中的 `CreatePlans` 和 `MergeExecutionPlans`（MetaExecuteStep 重构后已无人调用）。

#### 9. 删除 runWithPrior 中间层
- **改动**：`workflow/runner.go` 删除 `runWithPrior` 函数；新增 `RegisterNodes` 方法集中管理节点注册，`Run`/`RunWithCallback` 均通过它注册，消除重复代码。

#### 10. WorkflowDescribe 动态化
- **改动**：`workflow/engine.go` 加 `RegisteredNodes()` 方法（可选节点带 `?` 后缀）；`workflow/runner.go` 加 `RegisterNodes`；`agent/orchestrator.go` 加 `DescribeWorkflow()` 动态构建节点描述；`api/handler.go` `WorkflowDescribe` 改为调用 `orchestrator.DescribeWorkflow()`。
- **效果**：`/api/v1/workflow/describe` 响应自动反映代码中真实注册的节点，不再手动维护硬编码字符串。

---

## 🚀 P3 高阶生产优化

### ⚡ 1. 工具熔断 + 分布式限流（`tools/resilience.go`）

**ResilientDispatcher** — 包装 ToolDispatcher，为每个工具添加：

| 层 | 实现 | 说明 |
|---|---|---|
| **分布式限流** | `go-redis/redis_rate/v10` (Redis Lua 滑动窗口) | CoinGecko 30/min、NewsAPI 100/hr、Twitter 10/min 等 |
| **熔断器** | 滑动窗口三态 (Closed→Open→HalfOpen) | 30s 内 5次失败 → Open；60s 后 → HalfOpen probe |
| **指数退避重试** | 500ms / 1s / 2s | 最多 3 次重试，context 取消即中止 |
| **Fallback** | 注册式降级函数 | 熔断开启时返回 best-effort 数据（如空新闻列表）|

```go
// main.go — 一行接入
dispatcher := tools.NewResilientDispatcher(baseDispatcher, memManager.RedisClient()).
    WithFallback("search_crypto_news", func(ctx context.Context, args map[string]interface{}) (string, error) {
        return `{"total":0,"items":[],"note":"service temporarily unavailable"}`, nil
    })
```

熔断状态实时查询：`GET /api/v1/tools/status`

---

### 📊 2. 全链路可观测性 — Prometheus + Grafana

#### 2a. Span Tracer（`observability/tracer.go`）
- 零依赖内置 Tracer，`observability.Start(ctx, "name", "k", "v")` 创建 span
- Ring buffer 存最近 500 个 span，`GET /api/v1/traces?n=50` 实时查询
- 自动传播 trace_id / span_id / parent_id（树形调用链）

#### 2b. Prometheus 指标（`observability/metrics.go`）

| 指标名 | 类型 | 说明 |
|---|---|---|
| `crypto_agent_requests_total{status}` | Counter | HTTP 请求总数 |
| `crypto_agent_request_duration_seconds` | Histogram | 端到端延迟分布 |
| `crypto_agent_active_requests` | Gauge | 当前并发请求数 |
| `crypto_agent_workflow_node_duration_seconds{node}` | Histogram | 每个节点耗时 |
| `crypto_agent_workflow_node_errors_total{node,optional}` | Counter | 节点错误数 |
| `crypto_agent_tool_calls_total{tool,status}` | Counter | 工具调用量 (ok/error/fallback/circuit_open) |
| `crypto_agent_tool_duration_seconds{tool}` | Histogram | 工具调用延迟 |
| `crypto_agent_circuit_state{tool}` | Gauge | 熔断器状态 (0=closed 1=half-open 2=open) |
| `crypto_agent_rate_limit_hits_total{tool}` | Counter | 限流触发次数 |
| `crypto_agent_llm_calls_total{purpose,model}` | Counter | LLM 调用量 |
| `crypto_agent_llm_tokens_total{purpose,model,direction}` | Counter | Token 消耗估算 |
| `crypto_agent_reflect_score` | Histogram | 报告质量分数分布 |
| `crypto_agent_reflect_retries_total{reason}` | Counter | Reflection 重试次数 |
| `crypto_agent_subplan_total{status}` | Counter | SubPlan 执行结果 |

指标端点：`GET /metrics`（Prometheus 标准格式）

#### 2c. Grafana Dashboard（`monitoring/grafana/dashboards/crypto-agent.json`）

自动 provision 4 个 Row：

```
📊 Overview        — 活跃请求、成功率、P95延迟、重试率
🔄 Workflow Nodes  — 每个节点 P50/P95 延迟、错误率、跳过次数、SubPlan 饼图
🔧 Tools           — 工具调用量、P95延迟、熔断器状态面板、限流热图
🤖 LLM & Quality   — LLM 调用量/Token、报告质量分数分布、重试原因饼图
```

#### 启动监控栈

```bash
# 启动 Prometheus + Grafana（已配置自动 datasource + dashboard provision）
docker compose up -d prometheus grafana

# Grafana: http://localhost:3000  (admin/admin)
# Prometheus: http://localhost:9090
# Agent metrics: http://localhost:8080/metrics
```

---

### 📦 新增文件清单

```
observability/
  tracer.go       — 内置 Span Tracer（零依赖，ring buffer，ctx 传播）
  metrics.go      — 全量 Prometheus 指标注册

tools/
  resilience.go   — ResilientDispatcher（redis_rate 限流 + 熔断 + 重试 + fallback）

monitoring/
  prometheus.yml                              — Prometheus scrape 配置
  grafana/provisioning/datasources/           — 自动注入 Prometheus datasource
  grafana/provisioning/dashboards/            — 自动 provision 配置
  grafana/dashboards/crypto-agent.json        — 完整 Grafana Dashboard
```

### 🔌 新增 API 端点

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/metrics` | Prometheus scrape 端点 |
| GET | `/api/v1/traces?n=50` | 最近 N 个 span（调用链追踪）|
| GET | `/api/v1/tools/status` | 所有工具熔断器当前状态 |
