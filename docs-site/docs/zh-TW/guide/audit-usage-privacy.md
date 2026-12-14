# Audit、用量與隱私

Audit 與 usage 回答的是不同問題：

- Audit 說明 Discord 與 bot 內發生了什麼。
- Usage 說明是哪個 Discord 使用者觸發了可計量的 agent 工作。

## Audit 儲存

Audit 預設啟用，SQLite 預設路徑是 `DATA_DIR/audit/discord.sqlite`，除非用 `AUDIT_LOG_DB` 覆寫。

Recorder 會記錄 Discord gateway 活動與 bot-side events，包含 message create、update、delete、reaction、channel/thread events、interaction、command reply、WebShare share lifecycle 與 delegated actions、agent lifecycle、final response，以及 delivery success/failure metadata。

Typing event 只有在 `AUDIT_LOG_RECORD_TYPING=true` 時才會記錄。

MCP policy 變更會記錄為 `mcp_policy_updated`；系統升級 migration 使用 `source=migration`。Bot-managed agent job 內觀察到的 tool calls 會使用通用 `agent_tool_call` 與 `agent_tool_result` events。獨立的外部 MCP server 不會自動寫入這個 database；詳見 [Discord MCP 的 Audit 邊界](mcp-discord.md#audit-邊界)。


## 訊息刪除歸屬

Discord gateway 的 `message_delete` event 能確認某則訊息消失，但不會指出刪除操作者。若 bot 先前已記錄原訊息，audit query 可以顯示原作者；在內容保留已啟用且查詢明確要求時，也能顯示短內容摘要。原作者不等於刪除者，也不能單獨證明是自刪。

管理員或 bot 刪除他人訊息時，可能會出現在 Discord Guild Audit Log 的 `MESSAGE_DELETE` 或 `MESSAGE_BULK_DELETE`，但那是另一個 Discord audit-log 資料來源，欄位有限且有保留期限。使用者自行刪除自己的訊息，通常無法只靠 Discord gateway event 證明。

## 內容紀錄

`AUDIT_LOG_RECORD_CONTENT=true` 會把訊息文字與完整 Discord embeds（包含 title、description、author、footer、URL 與 fields）存入 audit projection。受 target scope 限制的 `bot_query_channel_history`，以及管理者授權的 `bot_query_audit include_content:true`，可以回傳這些已保留 embeds，但不會暴露 raw audit tables 或 `raw_json`。若部署環境不適合保留內容，請設為 `false`；之後的新 raw payload 會同時移除 message `content` 與 `embeds`，scoped queries 也不能搜尋或回傳它們。

用 `AUDIT_LOG_RETENTION_DAYS` 控制舊資料清理。預設 `0` 表示全部保留。

## WebShare Audit 與隱私

WebShare audit events 會識別 share ID、opener Discord user、可用時的 remote browser display name、target channel/thread、action type、allow/deny result 與 revoke reason。不得保存完整 control/view links、fragment secrets、write tokens、relay host tokens、CDN signed URLs 或 raw local filesystem paths。

Browser-originated Discord messages 會刻意顯示為 delegated output，例如 `Alice via WebShare`。Relay 本身保持 content-blind，但 operators 仍應把 relay access logs 視為敏感 metadata，因為 room IDs、IP addresses、user agents、frame sizes 與 timing 可能透露使用模式。

## Audit 指令行為

`/audit` 僅支援 slash command：

- `/audit <limit>` 會私密回覆目前 channel 或 thread 的最近 audit rows。
- `/audit <prompt>` 會啟動私密 audit investigation agent，並要求它使用 `bot_query_audit`。
- `!audit` 不會回傳 audit rows，因為 Discord text command 無法保證私密回覆。

Audit 管理需要與敏感 channel controls 相同的 channel/admin 授權。

## Usage 歸屬

Usage record 是 agent work 完成後追加寫入的 ledger。若工作來自使用者 command、prompt、mention、WebShare delegated action、audit prompt、compact、clear 或 scheduled command context，會歸屬到觸發的 Discord 使用者。

Runtime usage 資料保存在獨立的 `DATA_DIR/usage/usage.sqlite`。升級後首次啟動會以 transaction 匯入舊的 `DATA_DIR/usage/*.jsonl`，成功後移至 `DATA_DIR/usage/archive/` 作為遷移備份；runtime 不再查詢或寫入這些 JSONL。若舊檔格式損壞，啟動會中止，該檔案不會只匯入一部分。

Cron job 會使用 job owner 或設定的 user context。Kiro usage 會加總 `credit` 或 `credits` metering metadata；OMP usage 會加總 `usage_update` 回傳的 USD cost metadata。

如果 engine 沒有對某個 turn 回傳 metering metadata，`/usage` 仍會計入該 turn，但會顯示缺少 metadata。這代表 turn 有發生，只是 bot 無法從缺失的 ACP metadata 推算 credits 或 cost。

## 彙總方式

`/usage` 預設以私密回覆列出 requester 自己在全伺服器本月的用量。具備管理伺服器或系統管理員權限的成員可列出本月所有有紀錄的使用者，或指定其他成員；超過 Discord 訊息限制時會自動送出額外的 ephemeral 分段。報表會盡可能依 resolved Discord user ID 分組。若舊紀錄只有 username，只有在能明確對應時才會合併到 user row；有歧義的名稱會保留分開，避免誤歸屬。

`/usage-history` 會在 Discord 私密顯示聚合摘要，並支援使用者、彈性時間範圍、狀態、來源與 CSV 匯出 filters。`period` 支援 `90d` 這類天數以及 `this-month`、`last-month`；相對天數上限為 `3650d`。可選的 `from`/`to` 支援 `USAGE_TIMEZONE` 內的 `YYYY-MM-DD`、本地日期時間或 RFC3339，並會覆蓋 `period`；設定 `to` 時必須同時設定 `from`。一般成員預設看自己；具備管理伺服器或系統管理員權限者可留空查詢所有使用者或指定其他成員。設定 `export:true` 會產生完整逐筆 CSV；CSV 會包含可讀 Discord 使用者顯示名稱、user IDs/usernames 與 metering metadata。若舊版遷移資料列只有目標 Discord username、沒有 user ID，詳細歷史只會在所選時間窗同時存在該 username 與目標 user ID 的新版綁定、且沒有其他 user ID 共用該 username 時納入 legacy rows。

使用 `/usage-history` filter 時，WebShare-originated agent work 會出現在 `webshare` source，usage 仍歸屬於被委派 Discord authority 的 opener。

報表時間窗：

- 今天：`USAGE_TIMEZONE` 的本地午夜起算。
- 本週：週一本地午夜起算。
- 本月：每月 1 日本地午夜起算。

## 集中維運報表

設定 `OPS_REPORT_ENDPOINT` 後，部署會依排程送出一份涵蓋整個 deployment 的今日、本週、本月截至當下彙總。相同報表也包含 bot version、uptime、Gateway health、agent／queue 數量、usage database health、metering coverage，以及 engine/source 總量。Kiro credits 與 OMP direct USD 保持為不同單位。

Canonical report 與 transport 解耦：`discord_webhook` 會轉成 Discord 訊息，`http_webhook` 則直接將 JSON object 送至維運方控制的 collector。`OPS_REPORT_DISPLAY_NAME` 是維運方管理的來源名稱；每份報表會自動產生 `event_id`，重試期間維持不變。報表不包含 prompts、responses、usernames、Discord IDs、本機路徑或原始錯誤；需要 user-level 明細時仍在來源部署使用 `/usage-history`。

用 `USAGE_RETENTION_MONTHS` 清理線上 SQLite 的舊資料列；預設 `0` 表示永久保留。此設定不會刪除封存的舊 JSONL 遷移備份。

Usage limit 是可選的每使用者 effective USD gate。Bot 會在新 agent 工作開始前檢查目前今天、本週與本月總量；若已達任一已設定上限，該工作會被拒絕且不新增 usage。OMP 的 USD cost 直接計入，Kiro credits 以 `credits * USAGE_CREDIT_USD_RATE` 換算。`BOT_GM_USER_IDS` 內的 ID 會 bypass 這些 gate。
