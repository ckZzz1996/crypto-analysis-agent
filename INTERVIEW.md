# 面试项目讲解：AI 投研 Agent

> 以下以面试者第一人称视角，完整讲解本项目的设计思路、技术选型、核心架构与项目亮点。
> 适合 30-60 分钟的技术面试深度讲解。

---

## 一、项目定位与核心价值

这是一个用 **Go** 从零构建的 **多 Agent 协作加密货币投研系统**。用户输入一句自然语言（如"帮我分析 BTC 最近为什么涨"），系统自动完成：

1. **意图理解与规划** — LLM 将问题拆解为多个带依赖的子任务（Plan-and-Solve）
2. **数据采集** — 并发调用 7 种外部工具获取价格、新闻、技术指标、链上数据、宏观指标、社交情绪
3. **自主推理** — 每个子任务由独立 ReAct Agent 执行，LLM 自主选择工具并多轮推理
4. **报告生成** — 汇总所有结果，LLM 生成完整 Markdown 投研报告
5. **质量自愈** — 多维度自评 + 程序化事实核查 + 反事实质疑，不合格自动补数据重新生成

整个过程对用户而言只需一个 POST 请求，所有编排、调度、容错、缓存、记忆管理都在后端自动完成。

**这不是一个简单的 LLM 套壳项目**，而是一个具备自主规划、自我纠错和持续学习能力的完整 Agent 系统。

---

## 二、为什么用 Go 而不是 Python

这是面试中几乎一定会被问到的问题，我的回答：

| 考量 | Go 的优势 | 对比 Python |
|------|----------|------------|
| **并发模型** | Goroutine + Channel 天然适合多 Agent 并行执行 | Python 受 GIL 限制，asyncio 复杂度高 |
| **部署** | 单二进制，无虚拟环境依赖，Docker 镜像约 20MB | 需要 pip/conda 环境，镜像通常 1GB+ |
| **性能** | 网络 I/O 密集场景下调度器效率极高 | 同等并发需要 asyncio + aiohttp 组合 |
| **类型安全** | 编译期捕获错误，Agent 间数据传递用强类型 struct | dict 拼错 key 运行时才报错 |
| **生态** | langchaingo 提供完整的 LLM 客户端 + function calling | LangChain Python 生态更丰富但也更臃肿 |
| **工程规范** | 天然的接口抽象、包管理、测试框架 | 需要额外引入 mypy/pydantic/pytest |

**补充论点**：本项目的瓶颈在外部 API 调用（每个工具 1-3 秒），Go 的 Goroutine 让我可以在一个波次内并发执行 3-5 个工具调用，总延迟由最慢的工具决定而非所有工具之和。实测一次完整分析从串行约 15 秒降到并发约 5 秒。

---

## 三、核心架构：ReAct + Plan-and-Solve + Reflection

### 3.1 总体流程

```
用户问题 → Gin API → Orchestrator → Runner → GraphEngine.Run()
                                                    │
                                          [-1] route (可选)
                                          轻量 LLM 意图分类 → 5 种 intent
                                          注入 PlanHint 到规划层
                                                    │
                                              [0] meta_plan
                                              LLM 判断：简单 or 复杂？
                                                    │
                                ┌───────────────────┴───────────────────┐
                                │ (简单)                                │ (复杂)
                                │ MetaSpecs 为空                        │ MetaSpecs 有值
                                ▼                                       ▼
                          [1] plan                               [0b] meta_execute
                          LLM → SubTask DAG                      按 SubPlan DAG 波次执行
                                │                                每个 SubPlan 独立跑完整
                        ┌───────┴───────┐                        pipeline (plan→mem→rag
                        │               │                        →react→synth→reflect)
                   (纯推理)         (需工具)                           │
                   跳过2/3/4            │                              │
                        │          [2] memory_load                     │
                        │          [3] rag_retrieve                    │
                        │          [4] react_execute                   │
                        │          (SubTask 波次并发)                   │
                        │               │                              │
                        └───────┬───────┘──────────────────────────────┘
                                │
                                ▼
                     ┌──► [5] synthesise ◄──┐
                     │    合成 Markdown 报告  │
                     │          │            │
                     │          ▼            │
                     │    [6] reflect        │
                     │    5维评分+事实核查     │
                     │    +反事实质疑         │
                     │          │            │
                     │    ┌─────┴─────┐      │
                     │    │           │      │
                     │ (≥0.75)    (<0.75)    │
                     │    │           │      │
                     │    ▼     [4b] supplement
                     │  [7] memory_save  补充数据 ──┘
                     │  Redis+MySQL+RAG  (最多2轮)
                     │    │
                     │    ▼
                     │   END
                     │
                     └── (循环回路: supplement → synthesise → reflect)
```

**两条核心路径**（由 `meta_plan` 动态决定）：

| 路径 | 触发条件 | 执行节点 | 跳过节点 |
|------|---------|---------|---------|
| **简单路径** | 单资产 / 简单问题 / MetaPlanner 返回 `is_complex=false` | meta_plan → plan → memory_load → rag → react → synthesise → reflect → memory_save | meta_execute |
| **复杂路径** | 多资产对比 / 多阶段分析 / MetaPlanner 返回 `is_complex=true` | meta_plan → meta_execute → synthesise → reflect → memory_save | plan / memory_load / rag / react |

**简单路径内还有子分支**：plan 产出的 ExecutionPlan 如果全是 `reason` 类型任务（纯推理，不需要工具），则跳过 memory_load / rag / react，直接进入 synthesise。

### 3.1.1 react_execute 内部详细流程（含动态任务插入）

系统中有**两条路径**可以在执行过程中动态插入新任务：

**路径 A：波间自适应重规划（DiscoveryAnalyzer）** — 在 `react_execute` 内部  
**路径 B：Reflect → Supplement 循环** — 在 `GraphEngine.Run()` 外层循环

```
                           react_execute 入口
                                 │
                                 ▼
                     ┌─────────────────────┐
                     │  从 ExecPlan.Tasks   │
                     │  过滤出 execTasks    │
                     │  (排除 report 类型   │
                     │   + 跳过已完成的     │
                     │   dedup cache 命中)  │
                     └──────────┬──────────┘
                                │
                                ▼
                     ┌─────────────────────┐
                     │  buildWaves()       │
                     │  拓扑排序 → 按依赖   │
                     │  划分为 N 个波次     │
                     │                     │
                     │  Wave0: [t1,t2,t3]  │  ← 无依赖，同时并发
                     │  Wave1: [t4]        │  ← 依赖 t1+t2
                     │  Wave2: [t5]        │  ← 依赖 t4
                     └──────────┬──────────┘
                                │
               ┌────────────────▼────────────────┐
               │        遍历每个 Wave             │
               │   for waveIdx, wave := range     │
               └────────────────┬────────────────┘
                                │
                                ▼
               ┌────────────────────────────────────────────────────┐
               │                  runWave(wave)                     │
               │                                                    │
               │   waveCtx, cancelWave := context.WithCancel(ctx)  │
               │                                                    │
               │   ┌──────────────────────────────────────────┐    │
               │   │  对 wave 中每个 task 启动独立 Goroutine  │    │
               │   │                                          │    │
               │   │  go func(task) {                         │    │
               │   │    taskCtx := WithTimeout(waveCtx, 2min) │    │
               │   │    pad, err := executor.Execute(          │    │
               │   │      taskCtx, task, state.WF)             │    │
               │   │    results <- {task, pad, err}            │    │
               │   │  }()                                      │    │
               │   └──────────────────────────────────────────┘    │
               │                       │                            │
               │                       ▼                            │
               │            ┌───────────────────────┐              │
               │            │  收集所有 Goroutine 结果│              │
               │            │                       │              │
               │            │  成功: 写入            │              │
               │            │    Scratchpads[id]    │              │
               │            │    TaskResults[id]    │              │
               │            │    (sync.Mutex 保护)  │              │
               │            │                       │              │
               │            │  失败 + Required:     │              │
               │            │    sync.Once 设置     │              │
               │            │    waveErr            │              │
               │            │    cancelWave() 取消  │              │
               │            │    同波次所有 Goroutine│              │
               │            │                       │              │
               │            │  失败 + Optional:     │              │
               │            │    仅 log，继续       │              │
               │            └───────────────────────┘              │
               └────────────────────┬───────────────────────────────┘
                                    │
                                    ▼
               ┌──────────────────────────────────────────────────────┐
               │  ★ 路径 A: 波间自适应重规划 (Adaptive Re-Planning) │
               │                                                      │
               │  if discovery != nil {                               │
               │      newTasks := discovery.AnalyzeDiscoveries(wf)   │
               │                                                      │
               │      if len(newTasks) > 0 {                         │
               │                                                      │
               │        // ① 收集所有未完成的 pending 任务            │
               │        //   = 剩余波次中未完成的 + newTasks          │
               │        pending := remaining + newTasks               │
               │                                                      │
               │        // ② 对 pending 整体重新拓扑排序              │
               │        //   buildWaves(pending) 重新计算所有         │
               │        //   DependsOn 边，得到正确的波次划分         │
               │        freshWaves := buildWaves(pending)             │
               │                                                      │
               │        // ③ 替换 waves 的尾部                        │
               │        waves = waves[:waveIdx+1] + freshWaves        │
               │      }                                               │
               │  }                                                   │
               │                                                      │
               │  依赖方向无论哪种都正确：                             │
               │  新任务依赖旧任务 → 新任务排在旧任务后面波次          │
               │  旧任务依赖新任务 → 新任务排在旧任务前面波次          │
               └──────────────────────┬───────────────────────────────┘
                                      │
                                      ▼
                               还有下一个 Wave?
                              ┌───┴───┐
                             Yes      No
                              │       │
                              │       ▼
                              │   react_execute 完成
                              │   返回到 GraphEngine
                              │       │
                              ▼       ▼
                         继续下一      ┌──────────────────────────────┐
                         个 Wave       │      GraphEngine.Run()       │
                              │        │      外层循环                │
                              └─(回到  │                              │
                                遍历)  │  ┌─► synthesise              │
                                       │  │   合成报告                │
                                       │  │      │                    │
                                       │  │      ▼                    │
                                       │  │   reflect                 │
                                       │  │   5维评分+事实核查        │
                                       │  │   +反面论据收集           │
                                       │  │      │                    │
                                       │  │   ┌──┴──────┐             │
                                       │  │   │         │             │
                                       │  │ ≥0.75   <0.75            │
                                       │  │   │     且有 missing      │
                                       │  │   │     或维度<0.7        │
                                       │  │   │         │             │
                                       │  │   │    ★ 路径 B:          │
                                       │  │   │    buildSupplementPlan│
                                       │  │   │    根据低分维度        │
                                       │  │   │    生成定向补充任务    │
                                       │  │   │         │             │
                                       │  │   │    supplement_execute │
                                       │  │   │    (复用 executeTasks │
                                       │  │   │     走波次并发)       │
                                       │  │   │         │             │
                                       │  │   │    新数据写入          │
                                       │  │   │    TaskResults +      │
                                       │  │   │    Scratchpads        │
                                       │  │   │         │             │
                                       │  │   │         └─────────┐   │
                                       │  │   │                   │   │
                                       │  │   │     needsRetry?───┘   │
                                       │  │   │     continue → 回到   │
                                       │  │   │     synthesise        │
                                       │  │   │   (最多循环 2 轮)     │
                                       │  │   │                       │
                                       │  │   ▼                       │
                                       │  │  memory_save              │
                                       │  │  Redis+MySQL+RAG 入库     │
                                       │  │      │                    │
                                       │  │      ▼                    │
                                       │  │     END                   │
                                       │  └───────────────────────────│
                                       └──────────────────────────────┘
```

**两条动态任务插入路径对比**：

| | 路径 A: 波间自适应重规划 | 路径 B: Reflect → Supplement 循环 |
|---|---|---|
| **触发时机** | `react_execute` 内部，每个波次完成后（最后一个波次除外） | `GraphEngine.Run()` 外层，synthesise + reflect 之后 |
| **触发条件** | `DiscoveryAnalyzer` 扫描已完成 Scratchpad 发现新线索 | `ReflectStep` 评分 < 0.75 且存在 missing 维度或关键词缺失 |
| **插入位置** | 收集所有剩余未完成任务 + newTasks，对整体重新 `buildWaves()` 拓扑排序，替换 waves 尾部 | 创建新的 `SupplementPlan`，由 `supplement_execute` 独立执行 |
| **任务来源** | `DiscoveryAnalyzer.AnalyzeDiscoveries()` 分析推理中间结果 | `buildSupplementPlan()` 根据维度分数和 missing 关键词路由 |
| **去重机制** | 新任务 append 到 `ExecPlan.Tasks`，下次通过 `TaskResults[id]` 跳过 | 同上，supplement 任务也 append 到 `ExecPlan.Tasks` |
| **循环限制** | 无显式限制（但波次总数有限） | `maxReflectLoops=2` + `MaxLLMCalls=60` 双重限制 |
| **失败处理** | `AnalyzeDiscoveries` 出错仅 log，不中断流程 | `supplement_execute` 是 optional 节点，失败不中断 |

**路径 B 的 `buildSupplementPlan` 维度路由规则**：

| 触发条件 | 生成的补充任务 | 使用的工具 |
|---|---|---|
| `DataCompleteness < 0.7` | 追加数据采集任务 | `get_crypto_price` + `get_technical_analysis` |
| `ReasoningDepth < 0.7` | 追加深度分析推理任务 | 无工具（纯 LLM reasoning） |
| `Balance < 0.7` | 追加反面论据搜索任务 | `search_crypto_news` |
| missing 含 "news/新闻" | 追加新闻搜索 | `search_crypto_news` |
| missing 含 "technical/技术" | 追加技术分析 | `get_technical_analysis` |
| missing 含 "sentiment/情绪" | 追加情绪分析 | `search_social_media` |
| missing 含 "on-chain/链上" | 追加链上数据 | `get_onchain_data` |
| missing 含 "counter/反面" | 追加反面论据推理 | 无工具 |
| 其他 missing 关键词 | 追加通用研究任务 | `search_crypto_news` |

### 3.2 三层 Agent 机制详解

**Plan-and-Solve（规划层）**
- LLM 分析用户意图，输出结构化 JSON：`ExecutionPlan`，包含多个 `SubTask`
- 每个 SubTask 声明自己的类型（data/research/sentiment/rag/reason）、可用工具、依赖关系
- 系统对 SubTask 做拓扑排序，划分为多个"波次"（wave），同一波次内的任务并发执行

**ReAct（执行层）**
- 每个 SubTask 由独立的 ReAct Agent 执行
- 使用 langchaingo 的 **native function calling**（`llms.WithTools` + `GenerateContent`）
- LLM 返回 `ToolCall` → 系统执行工具 → 将结果作为 `ToolMessage` 反馈给 LLM → 多轮对话
- 当 LLM 认为信息足够时，返回纯文本（无 tool call），视为最终答案
- 每 3 轮或连续 2 次工具错误时触发 **Task 级 Reflection**，LLM 自评当前进展并修正策略

**Reflection（反思层）**
- 报告合成后，`LLMReflector` 从 5 个维度对报告打分（每个 0.0 - 1.0）：
  1. **DataCompleteness** — 价格、技术、新闻、情绪数据是否齐全
  2. **ReasoningDepth** — 分析是否解释了"为什么"而非只陈述事实
  3. **FactualAccuracy** — 报告中的数字/日期是否正确
  4. **Actionability** — 是否给出了清晰可执行的投资建议
  5. **Balance** — 是否同时考虑了看涨和看跌论据
- 综合分数低于 0.75 → 低分维度**定向触发补充**（DataCompleteness 低 → 追加数据工具，Balance 低 → 搜索反面新闻）→ 重新合成
- 最多循环 2 次，防止无限重试

---

## 四、项目亮点（共 18 个）

### 亮点 1：统一条件路由图引擎（GraphEngine）

不是简单的线性 pipeline，而是一个**带条件分支和循环的有向图**：

```go
engine := NewGraphEngine(state)
// MetaPlanner（可选：复杂问题拆解）
engine.Register("meta_plan", metaPlanStep, true)       // 可选（LLM 判断简单/复杂）
engine.Register("meta_execute", metaExecStep, true)    // 可选（复杂路径，并发执行 SubPlan DAG）
// 简单路径核心节点
engine.Register("plan", planStep, false)               // 必须
engine.Register("memory_load", memStep, true)          // 可选（失败不阻塞）
engine.Register("rag_retrieve", ragStep, true)         // 可选
engine.Register("react_execute", reactStep, false)     // 必须
// 合成-反思循环
engine.Register("synthesise", synthStep, false)        // 必须
engine.Register("reflect", reflectStep, true)          // 可选
engine.Register("supplement_execute", supStep, true)   // 仅 reflect 不达标时运行
engine.Register("memory_save", saveStep, true)         // 可选
```

- **两条路径**：`meta_plan` 返回 `is_complex=true` → 走 `meta_execute`（跳过 plan/memory/rag/react）；否则走简单路径 plan → react
- **条件路由**：Plan 结果是"纯推理"时跳过 memory/RAG/ReAct，直接合成
- **循环**：Reflect 评分不足 → supplement → synthesise → reflect（最多 2 轮）
- **optional 容错**：标记为 optional 的节点失败时只记录日志，不中断流程
- 每个节点自带 5 分钟超时、状态记录（start/done/failed/skipped）

### 亮点 2：Native Function Calling 替代文本解析

传统 ReAct 实现（包括很多 Python 项目）依赖正则解析 LLM 输出的 `Thought:/Action:/Action Input:` 文本格式，极易出错。

本项目直接使用 langchaingo 的原生函数调用：

```go
// 注册工具
callOpts := []llms.CallOption{llms.WithTools(lcTools)}

// LLM 返回结构化 ToolCall
resp, _ := llm.Model().GenerateContent(ctx, messages, callOpts...)

// 解析 tool call（结构体，非文本解析）
for _, tc := range choice.ToolCalls {
    name := tc.FunctionCall.Name
    args := tc.FunctionCall.Arguments  // JSON string
}

// 工具结果以 ToolMessage 反馈
messages = append(messages, llms.MessageContent{
    Role: llms.ChatMessageTypeTool,
    Parts: []llms.ContentPart{
        llms.ToolCallResponse{ToolCallID: tc.ID, Name: name, Content: output},
    },
})
```

**优势**：
- 零正则解析，100% 结构化
- 支持单轮多工具调用（parallel tool calls）
- 工具定义自动从 `Tool.Parameters()` 生成 JSON Schema

### 亮点 3：拓扑排序 + 波次并发

SubTask 之间有依赖关系（如"先拿价格数据，再做技术分析"）。系统通过 `buildWaves()` 将任务拓扑排序后划分为多个波次：

```
Wave 0: [价格数据, 新闻搜索, 社交情绪]  ← 无依赖，三个并发
Wave 1: [技术分析]                      ← 依赖 Wave 0 的价格数据
Wave 2: [报告合成]                      ← 依赖所有前置任务
```

并发安全保障：
- `sync.Mutex` 保护 State 的所有写操作
- `sync.Once` 确保 Required 任务失败时只触发一次 `cancelWave()`
- 每个 Goroutine 有独立的 `context.WithTimeout`

### 亮点 4：双层 Reflection 自愈

| 层级 | 触发时机 | 实现位置 | 作用 |
|------|---------|---------|------|
| **Task 级** | ReAct 循环每 3 轮 / 连续 2 次工具错误 | `react_agent.go` | LLM 评估当前 scratchpad，输出 assessment/critique/strategy，修正策略或提前终止 |
| **Report 级** | 报告合成后 | `reflect_step.go` | 5 维度评分 + 程序化事实核查 + 反面论据，不达标自动生成补充任务重试 |

这意味着系统有**自我纠错能力**：
- 工具调用失败 → 换工具 / 换参数
- 报告质量不足 → 自动补数据 → 重新生成
- 不会无限重试（Task 级最多 8 轮，Report 级最多 2 轮）

### 亮点 5：多模型协同（Model Router）

不同 pipeline 阶段使用不同规格的模型，兼顾质量和成本：

```go
// llm/models.go — Purpose 路由
type Purpose string
const (
    PurposePlan      Purpose = "planning"     // 重模型
    PurposeToolCall  Purpose = "tool_calling" // 轻模型
    PurposeSynthesis Purpose = "synthesis"    // 重模型
    PurposeReflect   Purpose = "reflection"   // 重模型
)
```

| Provider | 重模型 | 轻模型 | 成本对比 |
|----------|--------|--------|---------|
| OpenAI | GPT-4.1 | GPT-4o-mini | 轻模型约 1/10 价格 |
| Claude | claude-sonnet-4-5 | claude-sonnet-4-0 | 轻模型约 1/5 价格 |
| Gemini | Gemini-2.5-Pro | Gemini-2.5-Flash | 轻模型约 1/8 价格 |

一次完整分析中，工具调用占 70% 的 LLM 请求量，全部走轻模型后**总成本降低约 70%**。

### 亮点 6：程序化事实核查 + 反事实质疑

**事实核查**（三道防线的第一道）：
```go
// reflect_step.go — factCheck()
// 正则提取报告中 "$97,000"、"涨幅 5.2%"、"RSI 62"
// 与原始工具数据交叉验证，偏差超阈值 → 扣 0.1 分/项 → 可能触发重试
```

**反事实质疑**（Devil's Advocate）：
- Reflector 必须输出 `counter_evidence`（报告看涨 → 列出看跌风险）
- retry 时反面论据注入 Synthesise prompt，报告必须回应
- 效果：避免一边倒分析，强制呈现多空双方观点

### 亮点 7：工具输出预处理（OutputSummarizer）

```
原始: {"name":"Bitcoin","current_price":97000,"market_cap":1920000000000,...}  (800+ 字符)
摘要: "BTC $97,000 +5.2% | MCap=$1.92T | RSI=62"                            (约 40 字符)
```

每个工具注册摘要函数，LLM 看到"摘要行 + 截断 raw JSON（最多 800 字符）"，**Token 节省 50%+**。

### 亮点 8：RAG 双模式 + 增量更新 + 持续学习

| 模式 | 时机 | 说明 |
|------|------|------|
| **前置注入** | ReAct 前 `rag_retrieve` 节点 | 向量检索背景知识，注入 system prompt |
| **按需检索** | ReAct 循环中 LLM 调用 `rag_search` 工具 | Agent 推理中自主检索 |
| **增量入库** | 分析完成后 | `IngestAnalysisReport` 报告结论自动向量化入库 |
| **后台刷新** | 定时触发 | `StartBackgroundRefresh` 批量更新 |

系统会**越用越聪明**：每次分析结论都成为未来查询的背景知识。

### 亮点 9：SSE 流式输出

除了传统的 JSON 一次性返回，还提供 `POST /api/v1/analyze/stream` SSE 端点：

```
event: start    data: {"request_id":"req_xxx","session_id":"sess_xxx"}
event: step     data: {"step_name":"plan","status":"done","duration_ms":820}
event: step     data: {"step_name":"react_execute","status":"done","duration_ms":3200}
event: step     data: {"step_name":"reflect","status":"done","duration_ms":900}
event: report   data: {"report":{...}}
event: done     data: {}
```

前端可以实时显示每个步骤的进度，提升用户体验。

### 亮点 10：双层记忆 + 时序特征

```
+------------------------------------------------+
|  短期记忆 -- Redis                              |
|  +-- 会话对话历史（TTL 2h，最近 20 条）          |
|  +-- 价格数据缓存（TTL 5min）                   |
|  +-- 分析结果缓存（TTL 30min）                  |
|  +-- 断点续跑快照（TTL 1h）                     |
+------------------------------------------------+
|  长期记忆 -- MySQL (GORM)                       |
|  +-- analysis_records（每次分析完整记录）         |
|  +-- symbol_insights（币种情绪聚合统计）         |
|  +-- session_summaries（会话汇总）              |
|  +-- symbol_timeseries（时序：price/RSI/MA/情绪）|
+------------------------------------------------+
```

**时序特征的价值**：用户第二次问"BTC 怎么样"时，`LoadContext` 自动注入最近 7 次分析的价格/RSI/情绪趋势表格，LLM 可以对比前后变化做出更深入的判断。这不是简单的"记住上次说了什么"，而是**结构化的定量趋势分析**。

**缓存加速**：同一问题 30 分钟内重复请求，直接返回缓存结果，跳过整个 LLM pipeline。

### 亮点 11：全链路可降级设计

系统的每个外部依赖都有优雅降级策略，**只需一个 `OPENAI_API_KEY` 即可启动**：

| 依赖 | 缺失时的行为 |
|------|------------|
| CoinGecko API Key | 仍可请求，免费限速（~30 次/分） |
| NewsAPI Key | 自动降级到 CryptoPanic 公开接口 |
| Twitter Bearer Token | 跳过 Twitter，仅用 Reddit 公开接口 |
| Redis | 会话历史 + 缓存禁用，每次请求重新分析 |
| MySQL | 历史记录不持久化 |
| Milvus | RAG 功能禁用，工具返回"不可用" |

实现方式：

```go
// memory/manager.go — 连接失败非致命
st, err := NewShortTermMemory(cfg)
if err != nil {
    log.Printf("[memory] Warning: Redis unavailable: %v", err)
} else {
    m.Short = st
}

// workflow/engine.go — optional 节点失败不中断
if n.optional {
    log.Printf("[Graph] Optional node '%s' failed (continuing): %v", name, err)
    return nil
}
```

### 亮点 12：断点续跑（Checkpoint & Resume）

长时间分析（3-5 分钟）可能因网络中断或服务重启而失败。`CheckpointStore` 在每个节点完成后自动保存状态快照到 Redis：

```go
// workflow/engine.go — 每个节点完成后自动保存
if g.checkpoint != nil {
    g.checkpoint.Save(ctx, g.state.WF.RequestID, name, g.state)
}

// 崩溃恢复：从上次中断点继续
engine.Resume(ctx, requestID)
```

快照格式：整个 `State` JSON 序列化（含 WorkflowContext + Steps 执行状态），TTL 1 小时，存储在 Redis 中。

### 亮点 13：自动化评测回归体系

`eval/evaluator.go` 提供 8 个标准 TestCase，覆盖多种场景：

| 用例 | 类别 | 核心检查项 |
|------|------|-----------|
| `simple_btc` | 单资产/中文 | symbol=bitcoin, 有价格走势/技术分析/结论, 长度>500 |
| `multi_dimension` | 复杂/中文 | 必含 RSI/MACD 术语, 有新闻/情绪/结论, 长度>800 |
| `compare_btc_eth` | 多资产 | 必含 BTC 和 ETH 术语 |
| `english_btc` | 英文输入 | 英文问题正确识别 symbol |
| `macro_impact` | 宏观分析 | 必含"利率"术语 |
| `risk_focus` | 风险导向 | 有风险提示章节 |
| `simple_eth` | 单资产/ETH | symbol=ethereum |
| `sol_analysis` | 非主流币 | symbol=solana |

每个用例自动检查 8 项：非空 / symbol 匹配 / 必含章节 / 必含术语 / 最小长度 / 价格数据 / 结论 / 风险提示。分数 >= 0.75 算通过。

---

## 五、技术栈总览

| 层 | 技术 | 作用 |
|----|------|------|
| **语言** | Go 1.25 | 主语言，Goroutine 并行执行 SubPlan + SubTask |
| **LLM 框架** | langchaingo | 统一客户端 + native function calling + embedding |
| **HTTP** | Gin | REST API + SSE 流式推送 |
| **工具协议** | MCP (Model Context Protocol) | 统一工具注册 + Skills 领域 prompt 模板 |
| **向量库** | Milvus | RAG 知识检索（HNSW + Cosine, 1536 维）|
| **缓存/限流** | Redis + go-redis/redis_rate | 会话缓存 + 分布式滑动窗口限流 + 断点续跑 |
| **持久化** | MySQL + GORM | 分析记录 + 情绪统计 + 时序特征 + 会话汇总 |
| **监控** | Prometheus + Grafana | 18 指标 + 自动 provision Dashboard（4 Row 16 面板）|
| **追踪** | 内置 Span Tracer | 零依赖，ring buffer，ctx 自动传播，兼容 OTel 接口 |
| **弹性** | ResilientDispatcher | 四层嵌套：限流 → 熔断 → 重试 → Fallback |
| **LLM 模型** | OpenAI / Claude / Gemini / Azure | 多 Provider 切换 + 轻/重 Purpose 路由，支持自定义 Base URL |
| **数据源** | CoinGecko / NewsAPI / Twitter / Reddit / Blockchain.com / alternative.me | 7 种外部数据工具（均可降级）|
| **基础设施** | infra/ 包（redis + mysql + milvus） | 单一连接源 + 业务层委托，依赖倒置 |

---

## 六、工具体系

所有工具实现统一的 `Tool` 接口，通过 `ToolDispatcher` 注册和调度：

```go
type Tool interface {
    Name() string
    Description() string
    Parameters() map[string]interface{}              // JSON Schema
    Execute(ctx context.Context, args map[string]interface{}) (string, error)
    Call(ctx context.Context, input string) (string, error)  // langchaingo 兼容
}
```

| 工具 | 数据来源 | API Key | 说明 |
|------|---------|---------|------|
| `get_crypto_price` | CoinGecko REST API | 可选(免费限速) | 实时价格、市值、成交量 |
| `get_technical_analysis` | CoinGecko OHLCV → 本地计算 | 同上 | MA7/MA30/RSI14/MACD，纯 Go 计算无第三方 TA 依赖 |
| `search_crypto_news` | NewsAPI + CryptoPanic | 可选(自动降级) | 双源聚合，自动降级 |
| `search_social_media` | Twitter v2 + Reddit | 可选(降级用Reddit) | 社交帖子检索 |
| `get_onchain_data` | Blockchain.com + Mempool.space | 不需要 | BTC 链上：算力/难度/出块数/费率估算 |
| `get_macro_indicators` | alternative.me + open.er-api.com | 不需要 | 恐贪指数(历史N天) + USD 汇率强弱 |
| `rag_search` | Milvus 本地向量库 | 不需要 | 按需知识检索 |

**面试加分点**：技术分析工具是纯计算实现——从 CoinGecko 拿到 OHLCV K 线数据后，用 Go 实现 SMA、EMA、RSI、MACD 等指标计算，不依赖任何第三方技术分析 API。

---

## 七、并发安全设计

这是一个高并发系统，多个地方需要保证线程安全：

1. **State 状态记录**：`sync.Mutex` 保护 `RecordStart/Done/Failed/Skipped/Summary`
2. **波次并发**：`sync.Once` 保证 Required 任务失败时 `waveErr` 只设置一次
3. **Wave 取消**：Required 任务失败 → `cancelWave()` 通过 `context.WithCancel` 通知同波次所有 Goroutine 停止
4. **结果写入**：Scratchpads 和 TaskResults 的写入用额外的 `sync.Mutex` 保护

---

## 八、可观测性（三层体系）

### 8.1 Workflow Trace（每次请求）

每次请求返回完整的 **Workflow Trace**：

```json
{
  "workflow_trace": [
    {"step_name": "meta_plan", "status": "done", "duration_ms": 310},
    {"step_name": "plan", "status": "done", "duration_ms": 820},
    {"step_name": "memory_load", "status": "done", "duration_ms": 15},
    {"step_name": "rag_retrieve", "status": "skipped"},
    {"step_name": "react_execute", "status": "done", "duration_ms": 3200},
    {"step_name": "synthesise", "status": "done", "duration_ms": 2100},
    {"step_name": "reflect", "status": "done", "duration_ms": 900},
    {"step_name": "memory_save", "status": "done", "duration_ms": 45}
  ]
}
```

### 8.2 Span Tracer（调用链追踪）

内置零依赖 Span Tracer，ring buffer 存最近 500 个 span，自动传播 `trace_id/span_id/parent_id`：

```
GET /api/v1/traces?n=50
→ [{trace_id: "abc", name: "react.execute", duration_ms: 1200, attrs: {tool: "get_crypto_price"}}]
```

### 8.3 Prometheus + Grafana（生产监控）

18 个 Prometheus 指标覆盖 HTTP / Workflow / Tools / LLM / Quality 五个维度。Grafana Dashboard 自动 provision，4 个 Row、16 个面板。

| 端点 | 说明 |
|------|------|
| `GET /metrics` | Prometheus 标准 scrape 端点 |
| `GET /api/v1/traces?n=50` | 最近 N 个调用链 span |
| `GET /api/v1/tools/status` | 所有工具熔断器当前状态 |
| `GET /api/v1/workflow/describe` | Pipeline 拓扑 + 特性定义 |

---

## 九、进阶优化（P0/P1/P2）

在基础架构之上，我做了三轮系统性优化，覆盖**成本控制、质量保障、复杂问题处理、容错恢复、自动化评测**五个维度：

### 设计哲学

| 阶段 | 解决的问题 | 核心目标 |
|------|----------|---------|
| **P0** | "能不能用" | 成本控制 + 准确性基线 |
| **P1** | "好不好用" | 数据深度 + 记忆上下文 |
| **P2** | "经不经得起考验" | 复杂场景 + 异常恢复 + 质量保证 |

### P0 — 核心效率优化

| 优化 | 做法 | 效果 |
|------|------|------|
| **多模型协同 (Model Router)** | 引入 `Purpose` 类型路由：Plan/Synthesis/Reflect 走重模型 (GPT-4.1/claude-sonnet-4-5)，ReAct 工具循环走轻模型 (GPT-4o-mini/claude-sonnet-4-0) | 成本降 70%，延迟降 40% |
| **工具输出预处理 (OutputSummarizer)** | 每个工具注册一个摘要函数，执行后自动生成一行人类可读摘要，raw JSON 截断到 800 字符 | Token 节省 50%+ |
| **程序化事实核查 (Fact Check)** | 用正则从报告中提取 $金额、百分比、RSI 数值，与原始工具数据交叉验证。误差超阈值 → 扣分 + 触发重试 | 消除数值幻觉 |

### P1 — 数据深度与记忆增强

| 优化 | 做法 |
|------|------|
| **多维度 Reflection** | 5 维评分（DataCompleteness / ReasoningDepth / FactualAccuracy / Actionability / Balance），低分维度定向补充 |
| **多资产并行** | `ExecutionPlan.Symbols[]` 支持多资产对比。波次调度器自动并发执行不同 symbol 的同类任务 |
| **链上 + 宏观工具** | `get_onchain_data`（Blockchain.com + Mempool.space 免费 API），`get_macro_indicators`（恐贪指数 + USD 强弱）|
| **时序特征存储** | `SymbolTimeseries` MySQL 表记录每次分析的 price/RSI/MA7/MA30/sentiment，`LoadContext` 自动注入趋势 |
| **RAG 增量更新** | 每次分析完成后 `IngestAnalysisReport` 自动将报告结论向量化入库；支持 `StartBackgroundRefresh` 定时刷新 |

### P2 — 复杂问题与工程健壮性

| 优化 | 做法 | 亮点 |
|------|------|------|
| **反事实质疑 (Devil's Advocate)** | Reflector 必须生成 `counter_evidence`（反面论据），retry 时注入 Synthesise prompt，报告必须回应 | 避免一边倒分析 |
| **自适应重规划 (Adaptive Re-Planning)** | `DiscoveryAnalyzer` 接口在每个波次间扫描已完成 Scratchpad，发现新线索时动态追加 SubTask 到后续波次 | 应对分析中的意外发现 |
| **断点续跑 (Checkpoint & Resume)** | `CheckpointStore` 接口 + `RedisCheckpointStore` 实现。每个节点完成后序列化 State 快照，崩溃后 `Resume()` 从中断点继续 | 长时间分析不怕中断 |
| **层级规划 (MetaPlanner)** | "对比 BTC 和 ETH" → `Decompose()` 拆成 3 个 SubPlan → `MetaExecuteStep` 按 DAG 波次并发执行，每个 SubPlan 独立跑完整 pipeline | 超复杂问题处理 |
| **评测回归 (Evaluation Framework)** | `eval.Evaluator` + 8 个标准 TestCase（单资产/多资产/英文/宏观/风险），自动检查 symbol/sections/terms/length/conclusion/risk | 质量回归保障 |

> **这三轮优化的设计哲学**：P0 解决"能不能用"（成本和准确性），P1 解决"好不好用"（数据深度和上下文），P2 解决"经不经得起考验"（复杂场景、异常恢复、质量保证）。

---

## 十、P3 — 高阶生产优化（熔断限流 + 可观测性 + 基础设施分层）

P0-P2 解决的是 Agent 本身的能力问题，P3 解决的是**上生产后的运维和稳定性问题**。一个真正可部署的 Agent 系统需要回答三个问题：外部 API 挂了怎么办？系统慢了怎么定位？代码量增长后基础设施逻辑散落各处怎么维护？

### 10.1 工具熔断 + 分布式限流（ResilientDispatcher）

**问题**：CoinGecko 免费 API 限 30 次/分钟，NewsAPI 限 100 次/天。高并发下一旦超限，工具连续失败，LLM 会重复调用已不可用的工具，浪费 token 并拖慢整个 pipeline。

**解决方案**：四层嵌套的弹性调度层，包装在 `ToolDispatcher` 之上：

```
请求进入
    │
    ├─ ① 分布式限流（Redis 滑动窗口）
    │   └─ go-redis/redis_rate/v10，Lua 脚本原子操作
    │   └─ 超限则阻塞等待 res.RetryAfter，context 取消可中断
    │
    ├─ ② 熔断器（进程内滑动窗口，三态）
    │   └─ Closed → 30s 内 5 次失败 → Open（快速失败 60s）→ HalfOpen（放行 1 个探测请求）
    │   └─ 探测成功 → Closed；失败 → 继续 Open
    │
    ├─ ③ 指数退避重试
    │   └─ 500ms → 1s → 2s，最多 3 次
    │   └─ context.Done() 时立即中止
    │
    └─ ④ Fallback 降级函数
        └─ 熔断开启 或 重试耗尽 时调用
        └─ 例：search_crypto_news fallback 返回空新闻列表，pipeline 继续运行
```

**每个工具独立配置限流阈值**：

| 工具 | 限流 | 原因 |
|------|------|------|
| `get_crypto_price` | 30/min | CoinGecko 免费 tier |
| `search_crypto_news` | 100/hr | NewsAPI 免费 100/天 |
| `search_social_media` | 10/min | Twitter Basic |
| `get_onchain_data` | 60/min | blockchain.com |
| `get_macro_indicators` | 12/min | alternative.me ~1/5s |
| `rag_search` | 20/s | 本地 Milvus，宽松 |

**面试加分点**：限流用 Redis Lua 脚本实现滑动窗口（`go-redis/redis_rate/v10`），天然支持分布式多实例部署。熔断器用进程内滑动窗口，零网络开销。两者组合覆盖**跨实例限流 + 单实例快速失败**两个维度。

实时查询所有工具熔断状态：`GET /api/v1/tools/status`

### 10.2 全链路可观测性 — Prometheus + Grafana + Span Tracer

**问题**：一次分析涉及 10+ 个节点、5-8 次工具调用、3-5 次 LLM 请求。用户反馈"慢了"或"结果不对"时，如何快速定位是哪个环节出了问题？

**解决方案**：三层可观测性体系。

#### 10.2.1 内置 Span Tracer（零外部依赖）

```go
// 一行代码创建 span，自动传播 trace_id
ctx, span := observability.Start(ctx, "react.execute", "task_id", taskID)
defer span.End()
span.SetAttr("tool", "get_crypto_price")
span.RecordError(err)
```

- 零依赖（纯 stdlib），不需要 Jaeger/Zipkin
- Ring buffer 存最近 500 个 span
- 自动传播 `trace_id → span_id → parent_id`（树形调用链）
- `GET /api/v1/traces?n=50` 实时查看最近调用链
- 接口设计兼容 OpenTelemetry，未来可无缝切换

#### 10.2.2 Prometheus 全量指标（18 个指标）

所有指标通过 `promauto` 自注册，无需手动 `Register`：

| 指标名 | 类型 | 说明 |
|---|---|---|
| `crypto_agent_requests_total{status}` | Counter | HTTP 请求总数 (ok/error/bad_request) |
| `crypto_agent_request_duration_seconds` | Histogram | 端到端延迟分布 (P50/P95/P99) |
| `crypto_agent_active_requests` | Gauge | 当前并发请求数 |
| `crypto_agent_workflow_node_duration_seconds{node}` | Histogram | 每个节点耗时 |
| `crypto_agent_workflow_node_errors_total{node,optional}` | Counter | 节点错误 (区分 optional/required) |
| `crypto_agent_workflow_node_skips_total{node}` | Counter | 节点跳过次数 |
| `crypto_agent_tool_calls_total{tool,status}` | Counter | 工具调用 (ok/error/fallback/circuit_open) |
| `crypto_agent_tool_duration_seconds{tool}` | Histogram | 工具调用延迟 |
| `crypto_agent_circuit_state{tool}` | Gauge | 熔断状态 (0=closed, 1=half-open, 2=open) |
| `crypto_agent_rate_limit_hits_total{tool}` | Counter | 限流触发次数 |
| `crypto_agent_llm_calls_total{purpose,model}` | Counter | LLM 调用量 (按用途+模型拆分) |
| `crypto_agent_llm_tokens_total{purpose,model,direction}` | Counter | Token 消耗 (prompt/completion) |
| `crypto_agent_reflect_score` | Histogram | 报告质量分数分布 |
| `crypto_agent_reflect_retries_total{reason}` | Counter | Reflection 重试 (low_score/failed_subplan) |
| `crypto_agent_subplan_total{status}` | Counter | SubPlan 执行结果 (success/failed) |

指标端点：`GET /metrics`（Prometheus 标准格式）

#### 10.2.3 Grafana Dashboard（自动 Provision）

Docker Compose 启动即可用，无需手动配置：

```bash
docker compose up -d prometheus grafana
# Grafana: http://localhost:3000 (admin/admin)
# Prometheus: http://localhost:9090
```

Dashboard 自动 provision 4 个 Row：

| Row | 面板 |
|-----|------|
| **📊 Overview** | 活跃请求 Gauge、成功率 Counter、P95 延迟 Histogram、Reflection 重试率 |
| **🔄 Workflow** | 每节点 P50/P95 延迟、错误率、跳过次数、SubPlan success/failed 饼图 |
| **🔧 Tools** | 工具调用量 Top-N、P95 延迟条形图、熔断器状态面板（红/黄/绿）、限流热图 |
| **🤖 LLM & Quality** | LLM 调用量 (purpose×model)、Token 消耗趋势、报告质量分数分布、重试原因饼图 |

**面试加分点**：整个监控栈（Prometheus scrape 配置 + Grafana datasource + dashboard JSON）全部通过 Docker volume mount 自动 provision，`docker compose up` 即开箱即用，不需要手动导入 JSON 或配置 datasource。

### 10.3 基础设施层分离（infra/ 包）

**问题**：随着功能增长，Redis 连接逻辑散布在 `memory/short_term.go`、`workflow/checkpoint.go`、`tools/resilience.go` 三处；MySQL 的 GORM 模型定义和 CRUD 混在 `memory/long_term.go` 的业务逻辑中；Milvus 连接代码嵌套在 `rag/vector_store.go` 里。代码重复、职责模糊。

**解决方案**：抽离 `infra/` 包，遵循**单一连接源 + 业务层委托**的设计原则：

```
infra/                            ← 纯基础设施逻辑，无业务依赖
├── redis/
│   ├── client.go                 ← 唯一连接入口：New(cfg) → *Client
│   ├── session.go                ← Key 格式定义 + 会话/缓存 CRUD
│   ├── checkpoint.go             ← 通用 JSON 快照存取
│   └── rate_limit.go             ← ResilientDispatcher（熔断+限流+重试+Fallback）
├── mysql/
│   ├── client.go                 ← 唯一连接入口：New(cfg) → *DB + AutoMigrate
│   └── repository.go             ← 4 个 GORM 模型 + 全部 CRUD 方法
└── milvus/
    └── client.go                 ← 唯一连接入口：New(cfg) → *Client + EnsureCollection + Store/Search
```

**上层业务包变成薄适配层**：

| 业务包 | 改造前 | 改造后 |
|--------|--------|--------|
| `memory/short_term.go` | 直接 `redis.NewClient` + 手写所有 key/value 操作 | 一行调用 `infraredis.AppendMessage(ctx, rdb, ...)` |
| `memory/long_term.go` | 直接 `gorm.Open` + 定义 model + 写 CRUD | 一行调用 `m.db.SaveAnalysis(ctx, record)` |
| `rag/vector_store.go` | 直接 `milvusclient.NewClient` + schema 定义 | 接收 `*inframilvus.Client`，注入 `llm.Embed` 函数 |
| `tools/resilience.go` | 300+ 行熔断/限流/重试逻辑 | 70 行薄适配层，委托 `infra/redis.ResilientDispatcher` |
| `workflow/checkpoint.go` | 直接 `redis.Client.Set/Get` + State JSON 序列化 | 委托 `infra/redis.CheckpointStore`，只做 `*State ↔ JSON` 转换 |

**依赖方向（严格无循环）**：
```
cmd → agent, api, memory, rag, tools, workflow, infra/milvus
memory → infra/redis, infra/mysql
rag → infra/milvus, llm          ← embedFn 通过参数注入，避免 infra/milvus 依赖 llm
tools → infra/redis
workflow → infra/redis
infra/* → config, model           ← infra 只依赖配置和数据结构
```

**面试加分点**：Milvus 的 `Store/Search` 方法需要 embedding 向量，但 embedding 由 `llm.Client.Embed` 生成。如果 `infra/milvus` 直接 import `llm`，会形成 `infra → llm` 的依赖，打破"infra 只依赖 config/model"的原则。解法：`embedFn func(ctx, string) ([]float32, error)` 作为参数注入，`rag/vector_store.go` 在创建时传入 `llmClient.Embed`——这是**依赖倒置原则（DIP）** 的典型应用。

---

### 10.4 P3 亮点补充（亮点 14-17）

### 亮点 14：MCP Skills（领域知识注入）

9 个 Markdown 文件定义了领域专家 prompt 模板，按任务类型自动注入 Agent 的 system prompt：

| Skill 文件 | 注入场景 |
|---|---|
| `crypto_price_analysis.md` | data 类型 SubTask |
| `technical_analysis.md` | data 类型 + 技术分析相关 |
| `sentiment_analysis.md` | sentiment 类型 SubTask |
| `onchain_analysis.md` | 链上数据分析 |
| `macro_analysis.md` | 宏观经济分析 |
| `risk_assessment.md` | 风险评估 |
| `report_writing.md` | Synthesise 生成报告 |
| `multi_asset_comparison.md` | 多资产对比 |
| `devils_advocate.md` | Reflect 反事实质疑 |

**注入机制**：Skill 文件用 `---` YAML 头声明 name/category/tags，支持 `{{symbol}}` 变量替换。`SkillProvider.Resolve(taskType, vars)` 自动匹配 category 并渲染模板。

**设计意图**：把**领域知识**从代码中解耦到独立文件，非开发者（如分析师）可以直接编辑 Markdown 模板来调整分析策略，无需改代码、编译、部署。

### 亮点 15：四层嵌套弹性调度

这不是简单的"加个 retry"，而是一个完整的弹性调度体系：

```
① 分布式限流（Redis Lua 滑动窗口）   ← 跨实例共享，防止超出 API 额度
② 进程内熔断器（三态滑动窗口）        ← 零网络开销，快速失败
③ 指数退避重试（500ms/1s/2s）        ← 可恢复的瞬时故障
④ Fallback 降级函数                   ← 不可恢复时返回 best-effort 数据
```

每一层解决不同类型的故障，缺一不可：
- 只有重试：API 限速时重试只会加剧问题
- 只有熔断：短暂网络抖动也会被误判为故障
- 只有限流：API 本身故障时限流不起作用
- 只有降级：正常情况下也会走降级路径

### 亮点 16：Docker 一键可观测性

一条命令启动完整的**采集 → 存储 → 可视化**链路：

```bash
docker compose up -d   # 启动 7 个服务：Milvus+etcd+MinIO + Redis + MySQL + Prometheus + Grafana
```

- Prometheus 自动 scrape `host.docker.internal:8080/metrics`
- Grafana 自动 provision Prometheus datasource + 预制 Dashboard
- Dashboard 覆盖 4 个维度、16 个面板
- 零手动配置，`docker compose up` 即可在 `localhost:3000` 看到实时监控

### 亮点 17：全局 LLM Token 预算

复杂查询（N 个 SubPlan × 多次 Reflect 重试）可能导致 LLM 调用失控。`MaxLLMCalls`（默认 60）作为硬性上限：

```go
// workflow/reflect_step.go — 超限直接 accept
if wf.MaxLLMCalls > 0 && wf.LLMCallCount >= wf.MaxLLMCalls {
    wf.ReportQuality = &model.ReportQuality{
        Score: 0.8, Assessment: "budget-limited", ShouldRetry: false,
    }
    return nil
}
```

效果：即使 MetaPlanner 拆出 5 个 SubPlan，每个 SubPlan 内部的 Reflect 又想触发重试，总 LLM 调用也不会超过 60 次。防止单次请求的成本失控。

### 亮点 18：语义意图路由（Semantic Intent Router）

在 `meta_plan` 之前插入一次极轻的 LLM 调用（走轻模型，~150ms），将用户问题分类为 5 种 intent，并注入 `PlanHint` 导向后续规划层：

| Intent | 触发示例 | Pipeline 行为 |
|---|---|---|
| `price_query` | "BTC 现在多少钱" | 只生成 data 任务，跳过新闻/情绪，节省 60%+ token |
| `comparison` | "对比 BTC 和 ETH" | 强制走 `meta_plan` 复杂路径 |
| `macro_analysis` | "加息对 BTC 的影响" | 优先调用 `get_macro_indicators`，加重宏观推理任务 |
| `onchain` | "BTC 链上数据怎么样" | 优先调用 `get_onchain_data`，链上分析置前 |
| `simple_analysis` / `unknown` | 单资产常规分析 | 默认 pipeline，无特殊导向 |

**实现细节**：
- `routing.Router.Classify()` 输出 `RouteResult{Intent, PrimarySymbol, Symbols[], Confidence, Reason}`
- `RouteResult.PlanHint()` 按 intent 生成自然语言 hint，由 `PlanStep` 拼接到用户问题前送给 Planner
- 路由失败（LLM 超时/JSON 解析错误）自动降级为 `unknown`，主流程完全不感知
- 与 `meta_plan` 的分工：**route 解决"做什么类型分析"，meta_plan 解决"需不需要拆多个 sub-plan"**

**面试加分点**：一次轻量分类调用（走轻模型，约 150ms），让 `price_query` 这类简单问题跳过完整 9 节点 pipeline，同时让 Planner 的 system prompt 更有针对性。`comparison` intent 甚至能提前锁定 `meta_plan` 路径，避免 MetaPlanner 再做一次结构性 LLM 判断。

---

## 十一、测试策略

项目包含三个层级的测试：

| 层级 | 说明 | 运行方式 |
|------|------|---------|
| **单元测试** | 不需要外部服务，测试数据结构/工具注册/波次计算/plan解析/merge逻辑 | `go test ./... -short` |
| **集成测试** | 调用真实外部 API，验证工具能否正常获取数据 | `RUN_LIVE_TOOLS=1 go test ./tools/` |
| **评测回归** | 模拟完整分析流程，检查报告质量（8 个标准 TestCase） | `eval.Evaluator.RunAll()` |

当前 9 个测试包、129 测试用例全部通过。

---

## 十二、面试常见追问与应答

### Q1: "如果工具调用全部失败怎么办？"

分四层处理：
1. **单次失败**：ReAct Agent 将错误信息作为 ToolMessage 反馈给 LLM，LLM 可能换工具/换参数重试
2. **连续失败**：连续 2 次工具错误触发 Task 级 Reflection，LLM 重新评估策略
3. **Required 任务失败**：`cancelWave()` 中止整个波次，向上报错
4. **Optional 任务失败**：只记日志，不影响后续流程

### Q2: "如何保证报告不会产生幻觉？"

三道防线：
1. **程序化事实核查**（代码级）：正则提取报告中的价格/百分比/RSI，与原始工具数据交叉验证
2. **LLM 多维度评审**（模型级）：FactualAccuracy 维度专门评估数据准确性
3. **反事实质疑**（逻辑级）：Devil's Advocate 强制考虑反面论据

三者形成**代码 → 模型 → 逻辑**的递进式防御。

### Q3: "多个用户并发请求时怎么保证安全？"

每个请求创建独立的 `State` 和 `GraphEngine` 实例，不共享可变状态。波次内并发通过 `sync.Mutex` / `sync.Once` / `context.WithCancel` 保证安全。Redis/MySQL 本身线程安全。

### Q4: "这个架构能扩展到其他领域吗？"

可以。核心是 **GraphEngine + ReAct + Reflection** 的通用架构，只需要：
1. 替换工具集（如换成股票 API、医疗数据库等）
2. 调整 Plan-and-Solve 的 system prompt
3. 调整 Reflection 的评分维度
4. 替换 RAG 知识库内容

### Q5: "和直接调用 ChatGPT API 相比有什么优势？"

1. **实时数据**：通过 7 种工具获取实时价格、新闻、链上数据
2. **自主推理**：LLM 根据中间结果决定下一步行动（ReAct 多轮循环）
3. **质量保证**：三道防线确保报告准确、全面、平衡
4. **持续学习**：通过 RAG 增量入库和时序记忆积累历史分析经验
5. **结构化输出**：生成包含多个章节的完整投研报告

### Q6: "MetaPlanner 具体怎么处理多资产对比？"

两层 DAG 并发执行，而非把所有任务合并到一个 plan 里：

1. **MetaPlanStep**：`Decompose("对比 BTC 和 ETH")` → 3 个 SubPlanSpec，声明 DependsOn 依赖关系
2. **MetaExecuteStep**：用 `buildSubPlanWaves()` 拓扑排序出波次 DAG
   - Wave 0（并发）：sub_1(分析 BTC) ‖ sub_2(分析 ETH)，各自跑完整独立 pipeline（plan→react→synthesise→reflect）
   - Wave 1（串行）：sub_3(对比)，prior=[BTC报告, ETH报告] 注入 Planner + Synthesiser 上下文
3. **合成**：所有 SubPlanResult 汇总到 `state.WF.SubPlanResults`，最终 Synthesise 合并为一份对比报告

**关键设计**：每个 SubPlan 内部由 `Runner.RunSubPlan()` 运行独立的 `GraphEngine`（flat pipeline，禁止递归 meta 拆解），SubPlan 内的 SubTask 又有自己的 DAG 波次并发。形成**SubPlan DAG → SubTask DAG** 两层并发结构。SubPlan 失败不阻塞后续波次，降级为空结论，Reflect 扣分但不中断整个流程

### Q7: "为什么选择 Milvus 而不是 Pinecone/Weaviate？"

1. 开源自托管，数据不出网
2. Docker 一键启动
3. Go 客户端成熟
4. HNSW 索引在十万级文档量下检索 < 10ms
5. Pinecone 按量计费，Milvus 自托管免费

### Q8: "为什么需要分布式限流？进程内限流不够吗？"

不够。进程内限流只对单实例有效，多实例部署时各实例各自计数，总调用量仍然可能超限。`go-redis/redis_rate/v10` 用 Redis Lua 脚本实现原子化滑动窗口计数，所有实例共享同一个 Redis key，确保总调用量精确受控。而进程内熔断器（三态滑动窗口）的价值在于**零网络开销的快速失败**：当某个 API 连续返回 5xx 时，不等 Redis 响应就直接返回错误，避免堆积请求。两者各有不可替代的作用。

### Q9: "infra/ 包的分层设计解决了什么问题？"

三个问题：

1. **连接管理重复**：Redis 连接在 `memory/short_term.go`、`workflow/checkpoint.go`、`tools/resilience.go` 三处创建。抽离后只有 `infra/redis.New()` 一个入口。
2. **职责混乱**：GORM 模型定义、CRUD 查询、业务编排逻辑全混在 `memory/long_term.go` 里。抽离后 `infra/mysql/repository.go` 只管数据，`memory/long_term.go` 只管调度。
3. **循环依赖风险**：`rag/vector_store.go` 需要 Milvus 连接和 LLM embedding。如果 infra 直接 import llm，会形成 `infra → llm → config ← infra` 的循环。解法：`embedFn func(ctx, string)([]float32, error)` 参数注入，这是**依赖倒置原则（DIP）** 的典型应用。

### Q10: "Prometheus 指标是怎么和业务逻辑关联的？"

通过**最小侵入性埋点**。核心逻辑不直接依赖 Prometheus 库，而是通过 `observability.M.XXX.Inc()`/`.Observe()` 调用全局注册的指标对象。这些指标用 `promauto.NewXxx()` 自注册，不需要手动 `prometheus.Register()`。

关键埋点位置：
- `GraphEngine.runNode()` → `NodeDuration` / `NodeErrors` / `NodeSkips`
- `ResilientDispatcher.Execute()` → `ToolCallsTotal` / `ToolCallDuration` / `CircuitState` / `RateLimitHits`
- `ReflectStep.Run()` → `ReflectScore` / `ReflectRetries`
- `api.Handler.Analyze()` → `RequestsTotal` / `RequestDuration` / `ActiveRequests`

### Q11: "MCP Skills 和直接在代码里写 prompt 有什么区别？"

三个核心区别：

1. **非开发者可编辑**：分析师直接修改 `mcp/skills/technical_analysis.md` 的内容即可调整分析策略，不需要改代码、编译、部署。
2. **按任务类型自动匹配**：`SkillProvider.Resolve(taskType, vars)` 根据 SubTask 类型自动注入对应领域知识。一个 `data` 类型任务会自动获得价格分析 + 技术分析的专家 prompt，而 `sentiment` 类型任务获得情绪分析的专家 prompt。
3. **支持变量替换**：模板中的 `{{symbol}}`、`{{display_name}}` 在渲染时自动替换为实际值，实现一份模板适用所有币种。

### Q12: "Docker Compose 里的 Grafana 是怎么实现零配置自动展示的？"

三层 volume mount 实现自动 provision：

1. `monitoring/grafana/provisioning/datasources/` → Grafana 启动时自动创建 Prometheus datasource，指向 `http://prometheus:9090`
2. `monitoring/grafana/provisioning/dashboards/` → 告诉 Grafana 从 `/var/lib/grafana/dashboards/` 目录加载 Dashboard
3. `monitoring/grafana/dashboards/crypto-agent.json` → 预制的完整 Dashboard JSON（4 个 Row、16 个面板、所有 query 已写好）

效果：`docker compose up -d grafana` 之后，打开 `localhost:3000` 登录即可看到完整的监控面板，无需任何手动操作。Prometheus 的 `scrape_configs` 同样通过 volume mount 自动配置，指向 `host.docker.internal:8080/metrics`。

### Q13: "route 节点和 meta_plan 节点有什么区别？能合并成一个吗？"

不能合并，两者职责不同：

| | route | meta_plan |
|---|---|---|
| **核心问题** | "这是哪类分析？" | "需不需要拆成多个 sub-plan？" |
| **输出** | intent 字符串 + PlanHint 文本 | MetaSpecs（SubPlan DAG JSON）|
| **模型用量** | 轻模型，单次调用（~150ms）| 轻模型，JSON 解析更复杂 |
| **失败行为** | 自动降级 `unknown`，透明无感 | 降级为空 MetaSpecs，走简单路径 |

**关键的先后关系**：route 先运行，将 `PlanHint` 写入 `state.WF.PlanHint`；meta_plan 和随后的 PlanStep 在运行时已能读到这个 hint，从而生成质量更高的任务列表。两者形成 **意图分类 → 结构决策** 的流水线，不是可互换的替代关系。

`comparison` intent 是最典型的协同案例：route 发现是多资产对比 → 注入 hint 提示"需要并行分析多个 symbol" → meta_plan 更倾向于拆出 SubPlan DAG → meta_execute 并发执行。三个节点各司其职，缺一不可。

---

## 十三、总结

这个项目的核心价值在于：

1. **架构完整**：不是简单的 LLM 套壳，而是一个完整的 Agent 系统，包含**规划 → 执行 → 反思 → 记忆**四个层次，附加**层级规划**处理复杂问题
2. **工程质量**：Go 强类型 + 接口抽象 + 并发安全 + 优雅降级 + infra 层分离 + 129 测试用例（9 包全通过）
3. **成本可控**：轻/重模型路由 + 工具输出预处理 + 全局 LLM token 预算，实际成本仅为暴力方案的 30%
4. **质量闭环**：程序化事实核查 + 多维度 Reflection + 反事实质疑，三道防线消除幻觉和片面分析
5. **复杂问题处理**：层级规划（两层 DAG 并发）+ 自适应重规划 + SubPlan 缓存 + priorResults 上下文注入
6. **生产就绪**：SSE 流式、断点续跑、分布式限流 + 熔断器、Prometheus + Grafana 全链路监控、Docker 一键部署
7. **领域知识可编辑**：MCP Skills 系统，9 个 Markdown 领域专家模板，分析师可直接编辑无需改代码
8. **可扩展**：新增工具只需实现 `Tool` 接口；新增 LLM 提供商只需在 `llm/models.go` 添加映射；新增监控指标一行 `promauto.NewXxx()`

> 如果要用一句话概括：**这是一个用 Go 实现的、具备自主规划、自我纠错、持续学习和生产级运维能力的多 Agent 投研系统**。

