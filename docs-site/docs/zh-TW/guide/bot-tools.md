# Bot Tools MCP

每個已初始化的頻道都會取得內建 `bot-tools` MCP server。它把 bot 原生能力提供給 active ACP agent，同時仍然套用目前 Discord channel、thread、MCP policy 與 safe egress 規則。

這個 server 與 MCP catalog 裡的外部 MCP server 是分開的。

## 預設工具權限

第一次完成頻道設定時，預設會啟用這些安全工具。`bot_a2a_*` 各列只有在 A2A 已設定並啟用時才會加入：

| Tool | 類型 | 用途 |
| --- | --- | --- |
| `bot_data_summary` | Read | 摘要 bot data directory，不包含訊息內容。 |
| `bot_list_channel_data` | Read | 列出已知 channel data folders 與 metadata 是否存在，不包含訊息內容。 |
| `bot_current_time` | Read | 回傳 bot 在 `CRON_TIMEZONE` 下的精確目前日期時間、星期、時段與本週範圍。 |
| `bot_resolve_date_range` | Read | 用結構化欄位解析 calendar range，避免 agent 自己心算日期。 |
| `bot_resolve_mentions` | Write, non-destructive, task-scoped | 將成員名稱解析成目前 bot task 最終 Discord delivery 可使用的 verified placeholders。 |
| `bot_list_cron` | Read | 列出目前頻道的排程任務。 |
| `bot_list_monitor` | Read | 列出目前頻道的背景監控。 |
| `bot_send_file` | Write, non-destructive | 將 sanitized file upload 排入 Discord delivery queue。 |
| `bot_send_image_url` | Write, non-destructive | 從允許的 non-secret URL 抓取 JPEG/PNG 圖片並排入 Discord delivery queue。 |
| `bot_create_cron` | Write, non-destructive | 排入建立 scheduled task 的請求。 |
| `bot_update_cron` | Write, non-destructive, idempotent | 排入修改既有 recurring cron job 的 name、schedule、prompt 或 enabled state。 |
| `bot_create_reminder` | Write, non-destructive | 排入一次性提醒，交由 bot scheduler 到期發送。 |
| `bot_update_reminder` | Write, non-destructive, idempotent | 排入修改尚未執行的一次性 reminder：name、delivery time、content、enabled state 或 mentioned user。 |
| `bot_create_monitor` | Write, non-destructive | 排入建立背景監控的請求；它會靜默檢查，只在條件命中時通知。 |
| `bot_update_monitor` | Write, non-destructive, idempotent | 排入修改既有 monitor 的 name、schedule、check prompt、notify condition 或 enabled state。 |
| `bot_query_channel_history` | Read | 搜尋或分頁讀取目前 channel/thread context 的已儲存歷史。 |
| `bot_query_usage` | Read | 以目前 requester 或具 guild 管理權限時的所有使用者／指定使用者範圍，摘要 guild 用量。 |
| `bot_memory_list` | Read | 列出目前 parent channel 的 persistent memory rules。 |
| `bot_memory_add` | Write, non-destructive | 排入使用者明確要求、且已 audit-recorded 的 channel memory rule。 |
| `bot_skills_search` | Read | 搜尋 visible scoped skills，不暴露 raw bot data paths。 |
| `bot_skills_effective_list` | Read | 列出目前 channel/project scope 的 effective skills。 |
| `bot_skill_get` | Read | 通過 scope 與 required-tool checks 後讀取一個 visible skill。 |
| `bot_skills_server_search` | Read | 搜尋 visible server-wide skills。 |
| `bot_skills_server_get` | Read | 讀取一個 visible server-wide skill。 |
| `bot_skills_server_inventory` | Read | 在 authorized context 下摘要 server-wide skill inventory。 |
| `bot_skills_server_effective_for_channel` | Read | 顯示會套用到 channel 的 server skills。 |
| `bot_a2a_peers` | Read | 列出已知 A2A runtime peers、可呼叫 channel refs、policy-derived callable skills、wakeability 與 delivery readiness。 |
| `bot_a2a_task_status` | Read | 讀取 durable A2A TaskStore state 與 task 或 recent outbound tasks 的 event history。 |
| `bot_a2a_trust_peer` | Write, non-destructive | 只帶 `target_agent` 時，直接允許一個已知 runtime 傳工作到此頻道；進階 trust/policy fields 會在這個工具上被拒絕。 |
| `bot_a2a_delegate` | Write, non-destructive | 用 `target_agent` 與 `message` 對另一個 bot/channel 排入一般 task；仍套用 policy、quota 與必要 remote confirmation checks。 |
| `bot_a2a_cancel` | Write, destructive | requester 或 channel manager 可取消 nonterminal A2A task。 |
| `bot_a2a_input_reply` | Write, non-destructive | 對 `TASK_STATE_INPUT_REQUIRED` 的 task 傳送使用者提供的 input。 |
| `bot_a2a_auth_reply` | Write, non-destructive | 對 `TASK_STATE_AUTH_REQUIRED` 的 task approve 或 deny，不攜帶 raw long-lived credentials。 |

這些工具存在，但預設不啟用：

| Tool | 類型 | 用途 |
| --- | --- | --- |
| `bot_send_message` | Write, non-destructive | 排入額外 Discord message。 |
| `bot_delete_cron` | Write, destructive | 排入刪除 scheduled task 的請求。 |
| `bot_delete_monitor` | Write, destructive | 排入刪除背景監控的請求。 |
| `bot_query_audit` | Read, sensitive | 查詢 scoped audit timeline rows。 |
| `bot_memory_remove` | Write, destructive | 排入移除一筆已列出的 persistent memory rule。 |
| `bot_memory_clear` | Write, destructive | 排入清空目前 channel 所有 persistent memory rules。 |

| `bot_skill_usage_record` | Write, audit | 記錄 agent 使用了特定 skill ID/version。 |
| `bot_skill_create` | Write, non-destructive | 對任何「建立技能」意圖建立已安裝但停用的 skill。Agent 必須自行研究 URL/Gist/repo/file，最後只提交整理後的乾淨 Markdown 與 source refs；建立後要等 manager 啟用才可使用。 |
| `bot_skills_channel_inventory` | Read/admin | 讓已驗證的 channel manager 列出 channel/project 已安裝 skills，包含已停用項目。 |
| `bot_skills_channel_enable` / `bot_skills_channel_disable` / `bot_skills_channel_remove` / `bot_skills_channel_restore` / `bot_skills_channel_rollback` | Write/admin | 使用 channel management permission 管理 channel/project skill lifecycle。 |
| `bot_skills_server_disable` / `bot_skills_server_remove` / `bot_skills_server_restore` / `bot_skills_server_rollback` | Write/admin | 管理 server-wide skills；預設關閉且 server-management scoped。 |


排程工具是否暴露，就是一般頻道使用的授權邊界。Channel policy 暴露對應的 `bot_list_*`、`bot_create_*` 或 `bot_update_*` 後，任何透過該頻道 agent 發話、且具有已驗證本地 Discord 身分的成員，都可以列出、建立或更新該頻道的 cron jobs、reminders 與 monitors。具破壞性的 delete tools 仍預設關閉；即使暴露，刪除仍只允許 immutable creator 或 channel manager。

`/audit <prompt>` 會暫時只授權 `bot_query_audit` 給私密 audit investigation agent。該 agent 不能使用一般 Discord egress tools。

## Scope Enforcement

`bot-tools` session 會綁定目前 channel 或 thread target。工具呼叫若嘗試操作其他 channel，會回傳 channel-scope error。

Recurring cron administration 會正規化到 parent owner channel。一次性 reminder 會同時保存 owner 與 exact delivery target。MCP 排程列表以 owner scope 在不同 creator 間共享，但只有 requester 能查看 delivery channel/thread 時才會包含該 reminder；private-thread reminder 因此仍要求 private-thread membership 或 Discord thread-management permission。List/create/update 必須具有已驗證的本地 Discord context，remote A2A 與背景 scheduled-agent context 一律拒絕。共享更新不會改寫 immutable creator；最後實際改變執行內容、時間或恢復啟用的成員，會承擔後續 usage。Delete 仍只允許 creator 或 channel manager。

這個 MCP 契約不會放寬 Discord slash commands、buttons 或 WebShare controls；那些 surface 保留既有 creator/manager 規則與 thread-local 顯示。每筆已接受的 MCP 排程 mutation 都必須先持久化包含 authenticated actor 與 action ID 的 `bot_schedule_change_queued` audit event；scheduler 套用時再記錄 `bot_schedule_change_applied` 或 `bot_schedule_change_rejected`。Audit 無法持久化時，MCP mutation 不會進入 queue。

Persistent memory 是 parent-channel scope。`bot_memory_add` 只在使用者明確說「記住」時預設可用，會拒絕看似 secret 的文字，透過 pending bot-side queue 寫入，並在 main bot 套用前先記錄 audit event。`bot_memory_remove` 與 `bot_memory_clear` 預設不啟用。

「10 分鐘後提醒我」、「明天 09:00 提醒某人」、「2026-08-13 14:25」、「8/13 14:25」這類一次性提醒應使用 `bot_create_reminder`。需要修改尚未執行的提醒時使用 `bot_update_reminder`；更新會先排入 queue，通常由 scheduler 在 60 秒內套用，已開始執行的提醒不能再更新。一次性提醒執行完成後，scheduler 會將它從 storage 與 `/cron-list` 移除。每次執行都應公開可見的每天、每週或週期性自動化才使用 `bot_create_cron`。週期性背景檢查、且只有另一個 `notify_when` 條件命中才應公開發訊時，使用 `bot_create_monitor`。

## A2A Bot Tools

預設 `bot_a2a_*` tools 會綁定目前 Discord guild/channel context，且必須通過目前 A2A policy、已驗證的 manager permission（需要時）、quota 與 runtime-readiness checks。Expert A2A policy planning/apply tools 已從 bot-tools 退役；一般 receiver-side `bot_a2a_trust_peer` consent 只帶 `target_agent` 時會立即套用。

宣稱另一個 bot 可以接工作前，先用 `bot_a2a_peers` 檢查。回應內容以目前 Discord guild/channel runtime 為視角：`peerPolicy.enabled=true` 代表 policy summary 目前有效，`peerPolicy.inboundAllowedRuntimes` 表示哪些 exact runtimes 可送工作進此 channel，`peerPolicy.legacyInboundAllowedAgents` 另外列出舊版 bot-agent 授權，`peerPolicy.outboundDelegateTargets` 表示明確 persistent outbound targets，單一 peer 的 `inboundAllowed=true` 表示該 peer 可送工作進來，`delegationAllowed=true` 表示目前 channel policy 明確允許對該 runtime 呼叫 `bot_a2a_delegate`。Peer 的 `skills` array 來自 outbound policy；如果 peer card 沒有宣告 callable skill，會以一般任務能力 `task` 回報，不會阻擋 policy-authorized delegation。Remote runtime 仍可能因自己的 receiver policy、quota 或 delivery checks 拒絕。`trusted=true` 只代表 trust display state；same-channel collaboration 仍需要 receiver policy 與 Discord permission readiness。

針對「允許 X 委派」這類 receiver-side consent，使用 `bot_a2a_trust_peer`，且只帶 `target_agent`。它會針對 exact runtime 套用 immediate inbound allowlist consent。這個高階工具不再接受 relationship、skill、channel reference、result visibility 或 transcript fields。

Sender-side delegation 一般使用 `bot_a2a_delegate`，只帶 `target_agent` 與 `message`。Persistent 或 scheduled delegation 必須由目前 channel 的 outbound `delegate_targets` policy 授權。直接人類訊息、thread 訊息或 `/a2a ask` 可以對已 discovery、非 stale 的 runtime 排入一次性 task，不會修改 `delegate_targets`；cron 與 remote A2A jobs 仍在沒有 persistent policy 時 fail closed。省略或未宣告的 skill 預設為一般 `task` 能力。同一個 Discord channel/thread 代表對話協作，不同 channel 代表 receiver 在自己的 channel/thread 工作並把結果回傳。成功呼叫只代表 task 已 durable queued，不代表 accepted 或 completed。回報成功前，使用 `bot_a2a_task_status` 搭配 `local_id`、`task_id` 或 `message_id` 查權威狀態。

Continuation 場景中，只有 task 在 `TASK_STATE_INPUT_REQUIRED` 時使用 `bot_a2a_input_reply`；只有 task 在 `TASK_STATE_AUTH_REQUIRED` 時使用 `bot_a2a_auth_reply`。一般操作不要直接檢查或編輯 `data/a2a/*.sqlite`。


## 時間脈絡工具

Agent prompt 會包含由 `CRON_TIMEZONE` 產生的 `[Current datetime]` 區塊。簡單的「今天」、「星期幾」、「現在上午還下午」應直接使用這個區塊。

需要計算區間時，agent 應把使用者的日期片語拆成 `bot_resolve_date_range` 的結構化欄位並呼叫工具，不要靠模型記憶自行計算星期或月週邊界。MCP 工具不解析任意自然語言日期文字；結構化 range 欄位不依賴 agent 回答語言，結果可重現。例如「下個月第二週」應拆成 `range_type=month_week`、`offset=1`、`week_index=2`。

因此 `CRON_TIMEZONE` 是 cron、reminder、prompt 注入目前時間與時間輔助工具共用的 bot business timezone。`USAGE_TIMEZONE` 只保留給 usage report aggregation。

## 安全 Discord Egress

`bot_send_message` 與 `bot_send_file` 不會在 MCP call 裡直接寫 Discord。它們會建立 safe egress action，再由 bot 透過正常 Discord path 投遞。

這與 `mcp-discord` direct write tools 刻意不同。`discord_send_message`、`discord_reply_message`、`discord_send_embed`、`discord_edit_message`、`discord_send_file` 不套用 bot safe-egress redaction/sanitization，同時仍執行 MCP write policy、Discord 長度處理與 mention controls。只有在工作流程明確需要 direct Discord REST side effects 時才使用那些 tools。

File egress 採保守設計：

- Plain text 會先 redaction 再上傳。
- JPEG 與 PNG 圖片會先驗證，再用 copied temporary file 上傳；其他工具回傳的 image URL 應直接交給 `bot_send_image_url`，不要讓 agent 複製 base64。
- `bot_send_image_url` 會由 bot server-side 抓取 non-secret HTTP(S) 圖片 URL，不做 host 或 path allowlist。URL path 不需要包含圖片檔名；Discord 顯示名稱由 `filename` 參數決定。bot 仍會拒絕 URL credentials，並在 queue delivery 前驗證抓回來的 bytes。
- PDF、DOCX、XLSX 會轉成 sanitized text 再上傳。
- `bot_send_file` 不會把原始 binary 文件傳回 Discord。
- Private audit job 與靜默 monitor check 會停用 bot-tools write actions。Monitor check 期間 agent 可以讀取已授權內容，但不能排入 Discord egress、cron/reminder 變更、monitor 變更或 persistent memory write。

## Incoming Discord Attachments

傳入的 Discord 附件 path 一律會以 JSON-lines manifest 列在 agent prompt，包含 filename、MIME type、size，以及可取得時的圖片尺寸。為避免 context window overflow，bot 只會在小型視覺批次使用 ACP image blocks：最多 3 張圖片，且圖片總大小最多 1 MiB。更大的圖片批次會維持 path-only，讓 agent 依 user prompt 需要再讀取或批次處理檔案。

Human 只用附件直接 reply 本 bot 時，即使 Discord reply 關閉 author ping 也會被接受。Replied-to message 與近期討論會以 untrusted context 連同附件 manifest 一起提供。若 context 仍不足以判斷需求，agent 應提出一個精簡的釐清問題，不應靜默忽略訊息或臆測圖片內容。

## Mention Resolution

Default bot-tools setup 會在 bot-owned MCP server 中啟用 `bot_resolve_mentions`。Resolver 會把「Wendy」這類名字解析成目前 bot task 可用的 verified `[[discord:user:...]]` placeholders。它會逐一執行 fresh Discord member search，再於每次 tool call 執行一次 bounded guild-member scan，以交叉檢查 exact 或 unique matches。它會更新 dynamic mention refs，final delivery 仍受 `AllowedMentions` 保護；ambiguous 或 missing names 必須請使用者確認。`BOT_TOOLS_MENTION_MEMBER_SCAN_LIMIT` 可調整預設 5000-member cross-check bound。獨立的 `discord_search_members` 只供 administrative read-only lookup，絕不授予 bot-task mentions。

## Channel History Tool

`bot_query_channel_history` 是 read-only，且限制在目前 bot-tools channel 或 thread context。`target_id` 只能使用 context 中目前的 channel/thread ID：parent channel ID 會包含 child threads，thread ID 則只查該 thread。

`query` 是 optional。若要 broad/exhaustive review 已保留的歷史可省略；若要篩選，則提供 keyword/phrase 搜尋 stored message text、webhook embed text 與 fields、bot responses 及 timeline metadata。Audit content retention 啟用時，結果會在 compact message snippets 之外包含 webhook identity metadata 與完整 stored embeds。結果是 paginated JSON page，包含 `limit`、`offset`、`returned`、`has_more`、`next_offset` 與 compact `results`；要整理完整歷史時，必須用 `offset=next_offset` 持續查到 `has_more=false`。

## Usage 查詢工具

`bot_query_usage` 是 read-only，且限制在目前 Discord guild context。一般成員只能查自己的用量；`scope: all` 或查其他 `user_id` 需要管理伺服器、系統管理員或 bot GM context。

回應是給 agent 對話使用的聚合 JSON：records、active users、credits、USD cost、duration、context usage、status/source/engine buckets，以及小型 top-user summary。它不回傳 row-level message IDs 或原始逐筆用量；管理者需要完整 CSV 明細時請用 `/usage-history export:true`。`period` 支援 `7d`、`30d`、`90d` 這類相對天數，以及 `this-month`、`last-month`；相對天數上限為 `3650d`。可選的 `from`/`to` 支援 `USAGE_TIMEZONE` 內的 `YYYY-MM-DD`、本地日期時間或 RFC3339，自訂日期會覆蓋 `period`；設定 `to` 時必須同時設定 `from`。Source filters 包含 `all`、`message`、`webhook`、`webshare`、`command`、`cron`、`reminder` 與 `monitor`。


## Audit Query Tool

`bot_query_audit` 是 read-only 且限制在目前 bot-tools context。支援：

- `limit`，範圍 1 到 100。
- `event_type`，exact match。
- `contains`，搜尋 metadata 欄位；授權 caller 啟用 content search 時，也會搜尋已保留的訊息與 embed 內容。
- `target_id`，只能是已綁定 channel 或 thread context。
- `include_content`，針對 manager-authorized audit question 明確要求時，回傳已保留訊息文字、完整 embeds 與 deleted-message snippets。

刪除事件 row 會在可取得時提供 `original_author_id`、`original_author_username` 與 `content_snippet` 來描述被刪訊息；批量刪除 row 會提供 `deleted_message_count` 與 `deleted_message_ids`。`deletion_note` 會說明歸屬限制。這個工具回傳 timeline rows，不提供任意 SQL access。
