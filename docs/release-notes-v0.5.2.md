# v0.5.2

修复一轮全量功能复盘中确认的数据一致性问题。P0/P1 都有可复现的合成 fixture
回归测试；P2 补齐了文档、CI 测试与主要面板的中文文案。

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

## P3：复核后保持现状的项

- **`total_credit_cost + total_acu_cost`**：两者按现有代码相加。本轮没有
  真实付费样本可以判定二者是否会同时非零；在拿到样本前不改动金额语义，
  以免把一个可能的双计改成另一个错误。
- **Schema 上限 17**：保持严格拒绝与
  `DEVINMONITOR_ALLOW_UNKNOWN_SCHEMA=1` 逃生口；v18 适配器需要等 Devin
  实际发布后再做。
- **`ToolCallStates`**：仍未被报表使用，但保留为 `tool_call_state` 表的唯一
  入口，等「工具为什么失败」报表落地时启用。

## 验证

```
go build ./...            ✅
go vet ./...              ✅
gofmt -l .                ✅
go test ./...             ✅ 20 个包通过，0 失败
coverage-gate.sh          ✅ 总覆盖率 44%+，各核心包达标
```
