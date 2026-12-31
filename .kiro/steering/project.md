---
name: project-contract
description: Use for ANY code change, build, debug, or architecture question in this Go project.
---

# kiro-discord-bot — Project Contract

`AGENTS.md` at the repository root is the cross-agent entrypoint. This Kiro steering file is the deeper project contract for architecture, recurring rules, and verification details. If `AGENTS.md`, `.kiro/steering/*`, and docs disagree, stop and resolve the source-of-truth drift before implementation.

## Build & Run

- Build: `go build -o kiro-discord-bot .`
- Build MCP server: `go build -o mcp-discord ./cmd/mcp-discord/`
- Test: `go test ./...`
- Single package test: `go test ./acp/`
- Release preflight: `scripts/release-preflight.sh`
- Local ACP smoke: `RUN_ACP_SMOKE=1 KIRO_CLI=$(which kiro-cli) scripts/release-preflight.sh`
- Run: `systemctl start kiro-discord-bot` (systemd, recommended) or `export $(grep -v '^#' .env | xargs) && ./kiro-discord-bot` (manual)
- Config: bot settings from `.env`, see `config.go` `loadConfig()`; Discord MCP-only settings are read in `cmd/mcp-discord/`
- Diagnostics: `/doctor` or `!doctor` checks `kiro-cli`, default cwd, cwd allowlist, data dir writeability, and ACP preflight

## Architecture Boundaries

```
main.go          → loadConfig + bot.Start + signal wait
config.go        → .env → Config struct (mustEnv / envOr / envInt / envBool)
bot/             → Discord gateway, slash commands, message routing
  handler.go     → message + slash command dispatch (不放業務邏輯)
  handler_cron.go→ /cron Modal, /cron-list Button, /remind
  notifier.go    → shared botNotifier (Notify+IsSilent) embedded by all adapters
  health_adapter → heartbeat.HealthDeps bridge
  cron_adapter   → heartbeat.CronDeps bridge
  ops_report_adapter → heartbeat.OpsReportDeps bridge + runtime snapshot/audit
  thread_cleanup_adapter → heartbeat.ThreadCleanupDeps bridge
  channel_cleanup_adapter → heartbeat.ChannelCleanupDeps bridge
channel/         → per-channel lifecycle
  manager.go     → session + worker + agent 生命週期管理中樞、cwd allowlist enforcement
  worker.go      → job queue goroutine, thread-based execution
  session.go     → SessionStore JSON persistence
  logger.go      → JSONL conversation log
acp/             → kiro-cli ACP child process (JSON-RPC over stdio)
  agent.go       → spawn, handshake (session/new or session/load), ask, cancel, stop, set_model, set_mode
  jsonrpc.go     → ndjson transport
  ringbuf.go     → thread-safe ring buffer for stderr capture
  protocol.go    → ACP constants, capability structs, PromptContent (protocol version 1)
heartbeat/       → background task loop
  health.go      → agent liveness check + auto-restart
  gateway.go     → Discord Gateway heartbeat ACK watchdog + reconnect/escalate
  cleanup.go     → expired attachment removal
  cron.go        → cron scheduler + temp agent execution
  cron_store.go  → cron job JSON persistence
  schedule.go    → natural language → cron/time parser
  thread_cleanup.go → idle thread agent eviction
  channel_cleanup.go → idle channel agent eviction
  ops_report.go → persisted daily deployment report scheduling, retry, and deduplication
cmd/mcp-discord/ → optional pure Discord REST MCP server + direct formatting/file/mention guards
internal/opsreport/ → transport-neutral report model, persisted delivery state, Discord/generic HTTP webhook sinks
internal/discordperm/ → target-aware Discord channel/thread permission resolution
scripts/         → repeatable local release/preflight checks
docs/release.md  → release and deployment safety checklist
.github/         → CI preflight workflow for push/PR checks
.kiro/steering/360-review-handoff.md → evidence-first review, fix, verification, and handoff loop
.kiro/steering/review-examples.md → concrete examples of rigorous review and reuse discipline
.kiro/steering/decision-failure-patterns.md → architecture decisions, non-goals, recurring failures, regression expectations
```

- handler 只做路由和轉發，業務邏輯在 channel/manager
- acp/ 以外不直接操作 agent process
- heartbeat/ 透過 interface (HealthDeps, GatewayDeps, CronDeps, MonitorDeps, OpsReportDeps, ThreadCleanupDeps, ChannelCleanupDeps) 與 bot 解耦

## Design Principles（設計原則）

- **Silent mode 適用 channel-targeted 背景通知**：idle cleanup、agent 斷線、health restart 等非使用者主動觸發且送回工作 channel 的通知必須遵守 silent。部署層維運報表是由 operator 明確設定 endpoint 才啟用的 out-of-band sink，不屬於任何工作 channel，因此以「endpoint 未設定即停用」作為 suppression boundary。
- **排程 owner 與 delivery target 必須分離**：parent channel 是 recurring job 與 reminder 的 administration/runtime owner；建立 reminder 的 exact channel/thread 是 delivery target。Discord slash/buttons/WebShare 保留 creator/manager 規則與 thread-local presentation。Bot-tools MCP 在對應 schedule tool 已暴露時，授權同 owner channel 的 authenticated local member 跨 creator 列出、建立與更新，但 private-thread reminder 必須先通過 view/membership 檢查，delete 仍限 creator/manager。Scheduler mutation 必須重驗 caller surface 帶入的明確 authorization mode、scope、running lock，且 queue 前必須持久化 actor audit；不得再以單一 channel ID 同時承擔 owner、CWD、delivery 與 list scope。
- **Root AGENTS.md 是跨 agent 入口**：任何 agent 進入專案時先讀 repo root `AGENTS.md`，再依任務讀本檔、`360-review-handoff.md`、`decision-failure-patterns.md` 或 feature-specific docs。`.kiro/steering` 是 Kiro 深層 steering，不應成為唯一跨 engine 契約。
- **BotConfig 嵌入 ManagerConfig**：新增 Manager 設定只需改 `ManagerConfig` + `main.go` 兩處，不需逐欄位複製。
- **Adapter 共用 botNotifier**：所有 heartbeat adapter 嵌入 `botNotifier`，Notify / IsSilent 不重複實作。
- **CWD policy 在 Manager 層統一執行**：`/start`、`/cwd`、thread agents、cron temp agents 都必須走 `ValidateCWD`，不得在 handler 或 heartbeat 層自行繞過。
- **Project steering 路徑在 Manager 層控管**：Discord `/steering` 與初始化完成 shortcut 只能操作目前 channel CWD 底下的 `.kiro/steering/<project>.md`，不得在 handler 層自行拼接任意使用者路徑。
- **ACP tool permission 預設由本地策略決定**：只有 `TRUST_ALL_TOOLS=true` 才能讓 client 從 agent 已 advertised 的 options 選擇 one-time allow；否則一律 deny/cancel。`TRUST_TOOLS` 只傳給 Kiro V2 作為 launch-time allowlist，Kiro V3/OMP 不得因其非空而 blanket approve。不得合成 agent 未提供的 permission option。
- **ACP version negotiation 與 feature gating**：Client 只實作 ACP major v1；`initialize` 必須在任何 session setup 前協商為 v1，legacy 字串 `"1"` 可相容，v2、未知與 malformed version 一律終止 child 並 fail closed。Kiro V2/V3 adapter 不得從 protocol version 推測。`session/load`、image prompt 與所有 optional session lifecycle method 必須先檢查 agent 的 `agentCapabilities`；`session/options`、`session/set_title`、`session/delete` 不得從 agent 名稱或版本推測。Model、mode 與 generic config option 必須用最新 catalog 驗證 ID；agent 支援 `sessionCapabilities.options` 時，inactive catalog probe 應優先用不建立 session 的 `session/options`，否則保留 temporary-session fallback。Kiro V3 optional request 只能在 `agentCapabilities._meta.kiro.extensionMethods` advertised 後呼叫；不能從 CLI version 或 ACP protocol version 推測。不能只信任 RPC success，agent 可能在下一個 prompt 才暴露 invalid selection。
- **模型目錄與切換由 Manager 統一**：Discord `/model` 與 `/models` 的互動面板只能呈現目前 target engine 透過 active ACP、Kiro CLI fallback 或 inactive ACP probe 回報的結構化目錄。Kiro `auto` 與 model family 可作 presentation group；OMP 必須保留精確 provider route，不得把 OMP role 當 model 或把 `kiro/*` provider 誤稱為 Kiro engine。面板 state 必須綁 requester/guild/target/engine、使用短 token、到期並於 apply 時重新驗證；active/queued work 必須在 Manager 層阻擋面板與直接 ID 的 model reconfiguration。
- **Session continuity 優先用 session/load**：agent 重啟時，如果 store 中有 SessionID 且 agent 支援 `loadSession`，優先用 `session/load` 恢復完整對話歷史。失敗時 fallback 到 `session/new` + `historyPrefix`。
- **雙引擎與 Kiro harness 都以 ACP adapter 分流，非第二種 agent 型別**：kiro-cli 與 omp 都是 `*acp.Agent`；`AgentOptions.Dialect`（zero value = `DialectKiro`）選擇 backend，`AgentOptions.KiroAgentEngine`（zero value = V2）再選擇 Kiro V2/V3 adapter。Kiro V2/V3 都協商 ACP v1，絕不能用 protocol version 判斷 generation。`dialectProfile` 擁有 launch args、session inputs、model/mode setter、cancel framing、session parsing、compaction 與 metrics 差異。產品形態為 M2（單一 bot 身份、單一 DATA_DIR、`/engine` per-channel/thread 切換）。引擎解析沿用 cwd/model 的繼承鏈（default `AGENT_ENGINE` → channel → thread → `/engine` override），存於 `Session.Engine`；所有 session 重建點都必須保留 `Session.Engine`。純 omp runtime（`AGENT_ENGINE=omp`、`AGENT_ENGINES_ENABLED=omp`）不得依賴 kiro-cli：preflight 只檢查啟用的引擎、`KIRO_HOME`/`KIRO_MCP_CONFIG` 與 `kiro-agent-runtime` 僅在 kiro 啟用時建立/注入。用量分引擎不可混算：kiro=credits、omp=USD cost（per-turn = 累計差值），footer 與 `/usage` 分別呈現。steering 寫入會鏡像到專案根 `AGENTS.md` 的受管區塊（kiro+omp 都讀），`.kiro/steering` 維持 kiro 進階用途。詳見 `docs/dual-engine-integration-plan.md`。
- **部署 identity invariant**：每個 Discord bot token / bot identity 在同一時間只能有一個 gateway runtime 上線。dual-engine 是同一個 bot process 內由 `Session.Engine` 選擇 kiro 或 omp ACP dialect；不得用兩個 bot processes（一個 kiro、一個 omp）共用同一 token 來達成切換。部署與 rollback 必須先停止舊 runtime、替換 binary、啟動唯一 runtime，並在 post-deploy 以 process/service metadata、token hash 比對（不可輸出 token 明文）、`/doctor`、`/status`、簡單 reply 驗證「一個 bot identity → 一個 gateway process → 目標 scope 一個 selected ACP child」。
- **Discord MCP 安全邊界**：`mcp-discord` 是純 Discord REST MCP server；`/mcp manage` / MCP proxy 決定暴露哪些 `discord_*` tools，Discord bot token 與 Discord API 權限決定 guild/channel resource 範圍與操作成敗。不得在 `mcp-discord` 重新加入本地 guild/channel allowlist、read-only env cap、write-tool env cap、destructive env cap 或 bot-tools target binding authorization。
- **Bot peer catalog 不等於 target 授權或 delegation**：啟動時的 guild-wide bot discovery 只建立 catalog。每個 channel/thread job 必須用當下 target 的有效 `ViewChannel` + 回覆權限篩選 `peer_bot` prompt 與 mention refs；權限撤銷時必須同步清除 worker/session 與動態 mention bridge 中的 stale peer refs，不得把 guild member 名單描述成同頻道 bot。Peer mention ref 只可用於人類明確要求的可見通知；bot-authored Discord 訊息一律不得進入 agent job ingress。跨 runtime 委派、review、比較與協作只能走 A2A task state，不得把 Discord mention 重新當作 handoff protocol。
- **Discord target 權限必須集中解析**：channel 與 thread 的有效權限一律透過 `internal/discordperm`。Thread 必須在 parent channel scope 套用 overwrites，再檢查 private membership 與 locked archived constraints；不得直接用 `discordgo.UserChannelPermissions(threadID)` 判斷 peer eligibility、audit authority、webhook capability 或 bot-tools target access。此解析不得另加 TTL cache，權限撤銷必須在下一次判斷生效。
- **Conversation lease 延續對話但不轉移權限**：full-listen 仍接受一般 human message，但開頭 mention／reply 其他 human 且未明確 mention 本 bot 時必須在 reaction、附件、queue、ACP 前忽略。Mention-only 只要求明確 activation 才能開始對話；human 直接 reply 本 bot 也屬明確 activation，即使 reply 關閉 author ping 或只有附件。附件必須沿用既有 download/manifest/image-capability 路徑，replied-to 與近期討論只作 untrusted context。之後由 runtime-only、10 分鐘 sliding participant lease 延續同一 actor，Discord-confirmed agent final reply 可加入新 participant，active bot task thread 使用 room lease。`/pause`、runtime/agent cleanup、thread archive/delete 與 expiry 必須清除對應 lease。每則 admitted message 保留自己的 Discord actor，lease 不得繼承 activator 的 command、confirmation、MCP、usage 或 audit authority。
- **Discord 回覆格式化必須復用既有工具**：任何會送到 Discord 的長文字、MCP tool output、safe egress、thread/final response、reply、embed description，都不得自行實作分段、Markdown 降級、code fence 修補或分段 prefix。必須復用 `internal/discordfmt.Split` 與 `internal/discordfmt.WithPartPrefix`，或復用已建立在它們之上的專案封裝（例如 `bot` / `channel` 既有長訊息送出 helper）。若現有 helper 不足，先擴充共用 helper 並補測試，不要在 feature code 中複製一份 split 邏輯。
- **Job reaction 必須由單一 state machine 收斂**：`channel` package 的 `jobReactionState` 是來源訊息 progress/terminal reaction 的唯一 owner；inline、thread、fallback、timeout、cancel、read-error 與 delivery-failure 不得各自發出獨立 remove/add pair。Transition 必須序列化、保留 failed-removal state 供後續 reconciliation、terminal 後拒絕 late callback；queued marker 必須在 enqueue 前建立並在 enqueue failure rollback。Remote A2A message ID 不是本地 Discord reaction target，不得對它送 reaction。
- **MCP / egress security 與 audit 不可繞過**：Discord 寫入路徑必須保留對應的 MCP proxy tool exposure、Discord API permission behavior、AllowedMentions 防護、delivery error handling 與 audit/語意事件紀錄。`bot_*` safe egress、一般 bot delivery、A2A proxy delivery 必須保留 secret redaction、sanitized file handling 與 bot-owned queue；`discord_*` direct REST tools 則不得套用 bot safe-egress redaction 或 sanitizer，除既有 mention-control escaping 與分段 prefix 外應保留呼叫者提供的 message/embed/file 內容。若需要 safe direct variant，新增明確命名工具與測試，不得暗中改寫既有 direct tool 語意。
- **Audit content retention 包含 Discord embeds**：Gateway message create/update 的 title、description、author、footer、URL 與 fields 必須由 `audit.Store` 依 `AUDIT_LOG_RECORD_CONTENT` 統一投影。啟用時只透過 scoped `bot_query_channel_history` 或 manager-authorized `bot_query_audit include_content:true` 回傳；停用時 raw payload 與 projection 都不得保留 message `content` 或 `embeds`。持久化不改變 webhook ingress：embed-only 或未通過 leading-mention gate 的 webhook 仍不得自動觸發 agent。
- **Discord MCP upload denylist**：`discord_send_file` 雖是 direct original-file upload，但必須先套用 source-path denylist。預設 deny bot `DATA_DIR`、偵測到的 bot deployment directory、mcp-discord executable directory、`KIRO_HOME` / `KIRO_MCP_CONFIG`、`OMP_SESSION_DIR` 與常見 OMP config root；`MCP_DISCORD_UPLOAD_DENY_PATHS` 只能追加 wildcard patterns。命中時拒絕，不自動切換為 redacted copy。不要把 `DEFAULT_CWD`、download dir 或其他 user-content workspace 放進 `DATA_DIR`；混用 user-transferable files 與 bot-owned runtime state 不是最佳實踐，會增加後續傳輸敏感 state 或要求 upload-guard 例外的風險。需要 sanitized delivery 時使用 `bot_send_file`。
- **Agent capacity uses dynamic host pressure, not a fixed deployment count**：`THREAD_AGENT_MAX=0` means no legacy fixed thread cap. Before starting channel/thread/temp agents, `channel.Manager` checks live memory and CPU/load signals; if capacity is constrained it reclaims idle non-active agents first, then refuses the new start if resources are still constrained. If an explicit `THREAD_AGENT_MAX>0` cap is full, the manager also closes inactive thread agents before refusing and reports the still-working thread agents. Never evict active work for capacity.
- **Release preflight 不碰 runtime state**：preflight script 只能 build/test/check artifacts，不得停止/啟動 bot、修改 `DATA_DIR`、刪除 Docker volumes、改寫 `.env` 或觸發 Discord side effects。
- **使用者可見的時間輸出必須顯式指定時區**：任何 `time.Format()` 呼叫若其結果會出現在 Discord 訊息、thread 標題、embed 或 slash command 回覆中，必須先 `.In(loc)` 明確轉換到 `CRON_TIMEZONE`（或對應的使用者時區），不允許依賴 `time.Now()` 的隱式本地時區或 RFC3339 parse 後的隱式 offset 保留。
- **i18n format string 的動態內容不得裸接內部字串**：當 locale format string 含 `%s` 且其值來自 Go error、技術名詞或程式內部狀態時，必須經過 reason map 或等效翻譯機制，將已知的內部字串映射為對應 locale key；未知值才 fallback 顯示 redacted 原始內容。不允許直接把英文 error message 嵌入中文 i18n 模板造成語言混搭。
- **重大決策不可只留在對話中**：當修復方向被放棄、架構邊界被確認、已知限制被接受、或 runtime 事故暴露可重複模式時，必須同步更新 `.kiro/steering/decision-failure-patterns.md`，留下決策、取捨、非目標、未來觸發條件與 regression expectation。
- **Steering 文件必須跟著專案演進**：新增 package、共用 helper、架構層、runtime 模式、部署目標、MCP tool 類型、已知限制或事故模式時，必須重新檢查 `.kiro/steering/` 是否仍反映當前真實架構。若 steering 文件彼此描述衝突，先決定 source of truth 並修正 drift，再宣告可提交或發布。
- **版控文件必須以角色敘事並去識別**：事故、部署 smoke、範例與進度紀錄進入版控前，必須移除真實 host alias、bot/account 名稱、private channel/project label、Discord snowflake、local runtime path 與 private topology。首次出現時用行為關係定義角色（例如 delegator、executor、originating channel、receiving channel、credential owner），同一紀錄保持角色一致；不得用無法讓公開讀者理解的隨意專有名詞、未定義 A/B 或 opaque placeholder 取代。

## Collaboration（協作方式）

- **語言**：繁體中文溝通，commit message 用英文 conventional commits
- **版本慣例**：`vX.Y.Z` — minor 遞增代表功能新增或行為變更；patch 遞增代表 bug fix 或文件修正。用 `git tag vX.Y.Z` + `git push origin vX.Y.Z` 觸發 GoReleaser。
- **功能性變更先討論**：先提方案和 tradeoff，確認方向後再實作。簡單 bug fix 或明確指令可直接動手。
- **完成後主動審視**：功能完成後主動提出重構建議或維護性改善，不需等使用者問。
- **測試要求**：新增功能或 bug fix 應附帶對應測試。至少 exported function + 關鍵邏輯路徑要有覆蓋。純 refactoring 或文件變更免測試。

## NEVER

- 在 `acp/` 以外直接 spawn 或管理 kiro-cli process
- 在 Manager `ValidateCWD` 以外接受使用者提供的 agent cwd
- 新增 Discord MCP channel/guild 操作但未檢查 allowlist
- 自行手寫 Discord 訊息分段、Markdown 包裝或 prefix 格式，而不是復用 `internal/discordfmt` 或既有長訊息 helper
- 新增 Discord/MCP 寫入路徑但繞過 policy guard、AllowedMentions、防嵌入設定、delivery audit，或混淆 `bot_*` safe egress 與 `discord_*` direct payload 語意
- 忽略 Go error return（`err` 必須處理或顯式 `_ =` 標註理由）
- 在 handler 層放業務邏輯（應透過 manager 操作）

## ALWAYS

- 改完 `.go` 檔案後執行 `go build ./... 2>&1 | head -30` 確認編譯
- 改 acp/ 時確認 ACP 協議常數與 handshake 流程一致
- 新增 Discord command 時同步更新 `buildSlashCommands()` 和 handler dispatch
- 修改 struct 欄位時檢查所有 caller 是否同步更新
- 修改 Docker runtime 或 deployment env 時同步檢查 README、`.env.example`、`docker-compose.yml`
- 修改 Discord 發訊息、檔案、embed、MCP egress 或 agent final response 時，檢查是否復用 `internal/discordfmt` / 既有 helper，並補長訊息、code block、UTF-8、reply/thread target、redaction 或 direct-payload / policy guard 測試
- 發布或部署前跑 `scripts/release-preflight.sh`；需要真實 ACP 才加 `RUN_ACP_SMOKE=1 KIRO_CLI=...`
- CI workflow 只跑不需要 secrets 的檢查；ACP smoke 必須留在本機或部署主機執行

## Completeness Checklist（改動完整性）

每次改動完成後，檢查以下項目是否需要同步更新：

- [ ] i18n：`locale/lang/en.json` 和 `zh-TW.json` key 完全對齊
- [ ] `AGENTS.md`：跨 agent entrypoint、不可違背原則、架構邊界或驗證規則有變時同步
- [ ] README.md：英文段 + 中文段都更新（env 表格、Project Structure、Notes）
- [ ] `.env.example`：新增 env var 時同步
- [ ] `.kiro/steering/project.md`：架構圖或設計原則有變時同步
- [ ] `.kiro/steering/360-review-handoff.md`：review / debug / deploy / handoff 流程或品質門檻改變時同步
- [ ] `.kiro/steering/review-examples.md`：新增常見錯誤、review 模式或交接案例時同步
- [ ] `.kiro/steering/decision-failure-patterns.md`：重大架構判斷、非目標、已知限制、事故復盤或 regression expectation 改變時同步
- [ ] `INSTALL_MCP.md` + `.kiro/steering/discord-mcp.md`：Discord MCP 行為或安全邊界改變時同步
- [ ] `docs/release.md` + `scripts/release-preflight.sh`：發布門檻或部署流程改變時同步
- [ ] `.github/workflows/preflight.yml`：preflight 腳本或 CI 門檻改變時同步
- [ ] Steering drift scan：新增 package/helper/runtime path/deployment target/MCP tool category/known limitation 時，確認 `.kiro/steering/` 的 source of truth 沒有互相衝突
- [ ] 文件去識別：tracked incident/example 已移除環境名稱與 private IDs，角色在首次出現時有明確定義，且公開讀者不需私有脈絡即可理解因果、決策與驗證
- [ ] 新增 env var 完整路徑：`config.go` → `ManagerConfig` / `BotConfig`（若影響 runtime）→ `main.go` → `channel/doctor_env.go` (envSpecs) → `locale/lang/en.json` + `zh-TW.json` (doctor.env.desc.*) → README.md → `.env.example`
- [ ] 新增 Discord MCP-only env var：`cmd/mcp-discord` → README → `.env.example` → `INSTALL_MCP.md`
- [ ] `docs/listen-mode-matrix.md`：修改 pause/back/thread-mode/requiresHumanMention 邏輯時同步

## Verification（驗證閉環）

每次任務完成前，依變更範圍執行對應驗證：

| 變更範圍 | 必須通過 |
|----------|---------|
| 任何 Go 檔案 | `go build ./... 2>&1 \| head -30` |
| acp/ | `go test ./acp/ 2>&1 \| tail -20` |
| 邏輯變更 | `go vet ./... 2>&1 \| head -20` |
| 新增/修改 struct | 確認所有 caller 欄位同步 |
| handler 新增 command | 確認 slash command 註冊 + dispatch 都有 |
| i18n 變更 | 確認 en.json 和 zh-TW.json key 數量一致 |
