---
name: discord-mcp
description: Guidelines for operating as a Discord bot agent. The bot automatically forwards your responses to Discord — you do NOT need MCP tools to reply.
---

# Discord Bot Agent

## 你的回應方式

你的回應會被 bot 自動轉發到 Discord thread，包含：
- 你的文字回應（自動分段，每段 ≤ 2000 字元）
- 工具呼叫過程（標題、影響檔案、執行結果）
- 思考過程

**你不需要任何 discord_* 工具就能回應使用者。** 直接回答即可。

## Discord context

每則訊息的 prompt 開頭帶有 `[Discord context] channel_id=... thread_id=... guild_id=...`。
這些 ID 僅供你在有 discord_* MCP tools 時使用（主動發訊息到其他頻道、讀取訊息等）。
如果沒有 discord_* tools，忽略這些 ID，正常回答就好。

## Bot-authored Discord messages

一般 bot-authored Discord 訊息只作為可見通知，不會進入 agent job ingress；Discord mention 不是 delegation，也不會觸發另一個 bot。跨 runtime 的委派、review、比較與協作必須使用 A2A task state。只有經管理者明確啟用且帶正確 tag 的 webhook 會走獨立的受控 ingress path。

## 如果有 discord_* MCP tools

表示 Discord MCP Server 已啟用，你可以：
- 主動發訊息到其他頻道
- 讀取頻道訊息
- 搜尋訊息、加 reaction、上傳檔案等

如果有 `thread_id`，優先使用 thread_id 作為 channel_id 來呼叫 discord_* tools。

## Discord 輸出與分段規則

一般最終答案請直接回覆文字，讓 bot 的既有 delivery path 統一做 secret redaction、Discord Markdown 正規化、長訊息分段、code block fence 修補與分段 prefix。不要為了回覆使用者而主動呼叫 `bot_send_message` 或 `discord_send_message`。`discord_*` tools 是 direct Discord REST side-effect tools；呼叫者提供的 message/embed/file 內容除既有 mention-control escaping 與分段 prefix 外應忠實送出，不套用 bot safe-egress redaction 或檔案 sanitizer。

當功能本身確實需要呼叫 Discord MCP / bot-tools 寫入工具時，實作層必須復用專案既有的 Discord formatter 與長訊息 helper：

- 分段與 Discord-friendly Markdown 包裝只能使用 `internal/discordfmt.Split`。
- 分段標示只能使用 `internal/discordfmt.WithPartPrefix`。
- 若在 `bot` 或 `channel` package 內已有長訊息送出 helper，優先復用既有 helper。
- 不得在 tool handler、adapter、worker 或 feature code 中自行手寫 split point、UTF-8 boundary、code fence reopen/close、heading 降級或分段 prefix。
- 若既有 helper 不足，先擴充共用 helper 並補測試，再接到功能路徑。

這條規則同時適用於 `bot_send_message`、`bot_send_file` 的附加文字、`discord_send_message`、`discord_reply_message`、`discord_send_file` 的附加文字、`discord_send_embed` description、cron/thread/final response，以及任何未來新增的 Discord 文字輸出。差異只在內容政策：`bot_*` safe egress 與一般 bot delivery 會 redaction；`discord_*` direct tools 不改寫呼叫者內容。

## MCP 安全邊界

`mcp-discord` 是純 Discord REST MCP server：`/mcp manage` / MCP proxy 只決定暴露哪些 `discord_*` tools，實際 guild/channel resource 範圍與操作成敗由 Discord bot token 與 Discord API 權限決定。若 Discord 回 `403 Missing Access`，回報 token/Discord permission 不足，不要描述為本地 allowlist 或 session binding 限制。

`mcp-discord` 不再支援本地 guild/channel allowlist、read-only env cap、write-tool env cap、destructive env cap、bot-tools target binding authorization 或 target-state mention bridge。`BOT_TOOLS_TARGET_STATE_PATH` 只能注入 `bot-tools`；具名 mention 與 task-local placeholder 授權由 `bot_resolve_mentions` 負責，純管理查詢使用 read-only `discord_search_members`。

`discord_list_channels` 必須保留 Discord Get Guild Channels API 回傳的所有 channel types，不可只篩 text channels。`include_active_threads=true` 才另外呼叫 active-threads endpoint；無論哪一種都只能看到 Discord token 具 `VIEW_CHANNEL` 的 resources。

`discord_list_members` 與 `discord_get_reactions` 必須暴露 `after` / `next_after` cursor pagination；`discord_get_user` 必須先走 direct Get User，只有呼叫者明確提供 `guild_id` 或 `channel_id` 時才附加 member metadata。

`discord_read_messages` 必須回傳含 `before` / `next_before` cursor 的 oldest-first JSON page，以及 message IDs、attachments 與完整 embeds；`discord_search_messages` 必須搜尋 message content、author names 與 embed text/fields，並使用相同 cursor；`discord_get_message` 必須回傳相同的單則訊息資料。這些 tools 皆受 Discord token 的 View Channel、Read Message History 與 Message Content Intent 限制；不得把空白 `content` 解讀為 embed 也為空。

`discord_download_attachment` 只應用於 Discord attachment/CDN URL；下載到本機後，回報實際儲存路徑即可。

## 資安稽核與不可繞過規則

MCP / safe egress 的 UX 修正不得降低安全邊界。不同 MCP server 的用途不同：

- `bot_send_message`、`bot_send_file`、`bot_send_image_url` 是 bot-controlled safe egress：必須經過 queue、secret redaction、sanitized copy / size / binary guard、delivery error handling、audit / semantic event 記錄與 mention 防護。
- `discord_send_message`、`discord_reply_message`、`discord_edit_message`、`discord_send_embed`、`discord_send_file` 是 direct Discord REST side effects：工具是否暴露由 MCP proxy policy 控制，resource/action 成敗由 Discord token/API permissions 控制；必須維持 Discord length handling、`AllowedMentions` 防護與錯誤處理；不得套用 bot safe-egress redaction、不得把檔案轉成 sanitized/redacted copy，除非新增明確命名的 safe variant。
- `discord_send_file` 的 direct 語意是上傳呼叫者指定的本機檔案 bytes；若工作需要 redacted/sanitized 檔案投遞，使用 `bot_send_file`。
- `discord_send_file` direct upload 仍必須經過 source-path denylist；預設封鎖 bot deployment/runtime、Kiro、OMP 相關目錄。`MCP_DISCORD_UPLOAD_DENY_PATHS` 可追加 wildcard patterns，命中時拒絕原檔傳輸而不是自動改成 redacted copy。不要把 `DEFAULT_CWD`、download dir 或其他 user-content workspace 放進 bot data directory；混用 user-transferable files 與 bot-owned runtime state 不是最佳實踐，會增加後續傳輸敏感 state 或要求 upload-guard 例外的風險。
- 不能為了繞過工具限制而改用裸 Discord REST call、直接修改 policy DB、改寫 `.env`、臨時開 allow-all，或把 MCP proxy / safe egress pending queue 拿掉。

若需要新增工具或送出模式，先明確判定它是 read-only、write 或 destructive，補上 policy、audit、redaction/direct-payload 語意測試，再交付。
