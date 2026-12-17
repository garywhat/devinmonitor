# v0.5.2

补丁版本：包含全量功能复盘的数据一致性修复、Devin CLI schema v18–v21 支持，以及 live 面板有界启动与请求速率口径修正。

## P0：成本归日与时长仍使用不可信的 `last_activity_at`

v0.5.0 的说明曾把「幽灵成本行」列为已修复，但实际代码仍在
`internal/report/report.go` 用 `sessions.last_activity_at` 给会话成本分桶、
计算时长。该列会被 Devin 的后台维护批量覆盖：真实库里多个会话共享同一个
时间戳，其中一个比最后一条消息晚 38 天。

修复：`reader` 聚合完消息后，用最新消息时间替换 `LastActivityAt`
（`internal/reader/v1.go`，新增 `model.Session.LastMessageAt`）。所有下游
（daily/weekly/monthly、status、budget、burn-rate、projection、live 时长、
git/yield 关联）都读同一个字段，因此一次修复覆盖全部投影。

验证（`internal/reader/activity_test.go`）：

```
会话创建 2026-08-05 09:00，最后消息 10:00，last_activity_at 被推到 09-20
修复前：daily 出现 09-20 | 0 sessions | 0 reqs | $42.00（幽灵行）
修复后：daily 只有 08-05 | 1 session  | 1 req  | $42.00
        duration = 1h（修复前 1118h20m）
```

## P1：transcript 第二数据源只接入了一半

`readTranscript` 只填会话级字段，不构造 `Messages`，于是
`daily`/`models` 等按消息聚合的报表看不到 transcript 恢复的会话，而
`sessions`/`cost` 能看到。同一台机器上两个总量相差正好是 transcript 的
token 数。

修复：

1. 每个 agent step 生成一条 assistant `model.Message`，携带该 step 的
   `prompt_tokens - cached_tokens`、`completion_tokens`、`cached_tokens`
   与 tool calls，再走与数据库会话相同的 `aggregate()`。
2. `SessionListItem` / export 文档新增 `source`（`sessions_db` /
   `transcript`），消费者可以区分两种记录。
3. 价格表新增 `Pricing.Priced()`：未知模型的价格是「未知」，不是 0。
   新增 `report.SessionCostInfo` 三态（官方 / 估算 / 未知）与
   `FormatCostState`，未知成本显示 `n/a`，不再显示 `free`。
   `sessions`、`models`、`projects`、`top-cost`、`cost` 面板与 export
   都使用同一判定。

验证（`internal/reader/transcript_messages_test.go`）：

```
DB 会话 1.1M tokens + transcript 会话 1.1M tokens
修复前：sessions/cost 2.2M，daily/models 1.1M
修复后：sessions/cost/daily/models/projects 全部 2.2M
        cost 列：DB 行 $42.00，transcript 行 n/a
```

## P2：文档、CI 与本地化

- README（中英）与 DESIGN 更新为「sessions.db 主源 + transcripts 补全；
  ACP 事件流未读取」，并承认 transcript 行没有成本记账。
- i18n 目录补到 351 个键，`cost`/`budget`/`cache`/`analytics`/`blocks`/
  `status`/`trends`/`errors` 的面板标题、指标标签与表头已中文化；
  `i18n.T` 在没有显式 `Init` 的库调用与测试里也会懒加载，不再退化成 key。
- CI 新增 `go test` 与 `scripts/coverage-gate.sh`：总覆盖率下限 40%，
  `report`/`reader`/`status`/`share`/`budget`/`integration` 各有下限。

## Schema v18–v21 支持（#2）

基于真实 Devin CLI 3000.16.11 数据库验证，v18–v21 对 v1 适配器读取的列均为增量变更（新增 `tool_call_state.source_node_ids`、`message_search` FTS 表、`live_row_times`、`session_window_tools`），已将 `MaxSupportedSchema` 提升至 `21`，同时继续对更高版本保持 fail-closed 与 `DEVINMONITOR_ALLOW_UNKNOWN_SCHEMA=1` 逃生口。

## Live 模式有界启动与请求速率修正（#3）

- **有界工作集启动**：首次轮询仅解码最新会话让首帧立即渲染，后续轮询增量预热最近活跃的 10 个数据库会话（`DefaultLivePreloadSessions = 10`）；工作集筛选与返回排序均按消息自身时间戳（`liveSelectionActivity`），避免受后台维护批量改写 `sessions.last_activity_at` 干扰。新增 `live --full-history` 逃生口恢复全量历史加载（含 transcript）。在 2.9 GB 参考库上 `live --once` 从 27.8 s / ~888 MB RSS 降至 0.19 s / ~29 MB RSS。
- **请求流与延迟去重**：`Request Stream`、`Latency`、TTFT sparkline 与滚动速率统一使用与 token 聚合相同的 `message_id → request_id → node_id` 去重键，不再把同一逻辑请求的流式+终态多个 message node 重复计数。
- **拆清两类速率标签**：Token 面板滚动吞吐改标为 `60s rate` / `60秒速率`，单请求瞬时解码速率改标为 `decode N tok/s` / `解码 N tok/s`（含 Latency 面板 `decode p50=N tok/s`）。

## 复核后保持现状的项

- **`total_credit_cost + total_acu_cost`**：两者按现有代码相加。本轮没有
  真实付费样本可以判定二者是否会同时非零；在拿到样本前不改动金额语义，
  以免把一个可能的双计改成另一个错误。
- **`ToolCallStates`**：仍未被报表使用，但保留为 `tool_call_state` 表的唯一
  入口，等「工具为什么失败」报表落地时启用。

## 验证

```
go build ./...            ✅
go vet ./...              ✅
gofmt -l .                ✅
go test -count=1 ./...    ✅ 全部测试包通过
coverage-gate.sh          ✅ 总覆盖率 45.3%（reader 61.0%），各核心包达标
```
