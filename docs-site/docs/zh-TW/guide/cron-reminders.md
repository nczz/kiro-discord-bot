# Cron 與提醒

排程是 channel-scoped automation。適合有明確 owner、也有明確 Discord audience 的工作。

## 我該用哪個指令？

| 需求 | 指令 |
| --- | --- |
| 讓 agent 重複執行，且每次都公開結果 | `/cron-prompt <description>` 或 `/cron` |
| 只在未來某個時間提醒一次 | `/remind <time> <content> [agent]` |
| 重複檢查，但只有條件成立才通知 | `/monitor-prompt <description>` |
| 查看或管理排程 | `/cron-list` 或 `/monitor-list` |
| 立刻跑一次 | `/cron-run <name>` 或 `/monitor-run <name>` |

Recurring cron job 與 monitor 請在 parent channel 建立及管理。`/remind` 可在 parent channel 或 thread 建立一次性 reminder。兩者都由 parent channel 擁有；執行 `/remind` 的 exact channel/thread 則是 delivery target。

`/cron-list` 會依 scope 顯示：

- 在 parent channel 中，channel manager 可看到該 channel 擁有的所有 recurring jobs 與 reminders，包含投遞到 child threads 的 reminders。
- 在 thread 中，channel manager 可把 parent channel 的 recurring jobs 當成唯讀脈絡查看，並看到投遞到目前 exact thread 的 reminders；不會看到 sibling-thread reminders。Recurring job 必須回到 parent channel 管理。
- 沒有 channel management permission 的成員，只能在相同 parent/thread scope 中看到自己建立的一次性 reminders；不會看到 recurring jobs 或其他建立者的 reminders。

## 背景監控

需要安靜的週期性檢查時，用 `/monitor-prompt`：

```text
/monitor-prompt 每 10 分鐘檢查 CI，main 失敗才通知
/monitor-prompt 平日 09:00 檢查庫存，低於 5 才通知
```

一個 monitor 有兩段提示：

- **檢查**：背景 agent 要檢查什麼。
- **通知條件**：什麼情況才允許公開通知 Discord。

條件不成立時，bot 只記錄 private history 並安排下次檢查。不會建立 thread、不會貼進度、不會送出 tool output，也不會顯示 agent final response。

條件成立時，bot 會建立或重用 monitor thread、在 parent channel 貼 thread link，並把可見的監控訊息送到該 thread。

使用 `/monitor-list` 可以暫停、恢復、立即執行、編輯或刪除監控。編輯表單接受常見時間說法，例如 `每 10 分鐘`、`平日 09:00`、`每天 09:00`，也接受 5-field cron expression。

## 週期性 Cron job

每次執行都應該公開輸出時，使用 cron job。一般情況優先用 `/cron-prompt`：

```text
/cron-prompt 平日 09:00 檢查伺服器健康狀態並貼一段摘要
```

已經知道精確排程欄位時，再用 `/cron`。

## 一次性提醒

只需要未來送一次時，使用 `/remind`：

```text
/remind 明天 09:00 交 release checklist
/remind 30 分鐘後 檢查部署狀態
```

啟用 `agent` 時，到期會請 agent 工作；否則 bot 只送出提醒文字。建立完成訊息會列出絕對投遞時間與時區、exact delivery target、執行模式，以及 `/cron-list` 管理提示。不論走哪一種執行路徑，完成後一次性 reminder 都會從 storage 移除，也不再出現在 `/cron-list`。

`/cron-list` 會先依 next run、再依名稱排序，每頁最多四筆。每筆排程都會以獨立視覺群組顯示，該筆已授權的 pause/resume、edit 與 delete controls 直接位於內容下方；全部項目之後才顯示分頁 controls。Edit 可修改 reminder 的 name、未來 delivery time 與 content；若表單中的相對時間（例如 `+30m`）沒有變更，送出時會保留原本的絕對投遞時間。Reminder 建立者可從 parent-channel aggregate 或 exact delivery thread 管理自己的 reminder。Channel manager 可從兩種 view 管理 reminders，但 child thread 中的 parent recurring jobs 是唯讀資訊，必須回 parent channel 管理。

Delete 會先顯示包含任務類型與 delivery target 的確認畫面；確認時會再次檢查當下權限，通過後才永久刪除。

`/cron-run` 自動完成只列 recurring jobs，選擇後以穩定 job ID 執行。手動輸入唯一的完整名稱仍可使用；若多筆 recurring jobs 同名，bot 會拒絕任意挑選，並要求 manager 從自動完成清單選擇。

Scheduler 會在每次操作 control 時重新驗證權限。Agent-backed reminder 若投遞到既有 thread，會直接重用該 thread，不會再建立巢狀 scheduler thread。舊式文字 `!cron list` 不會公開排程 Prompt，而會引導 requester 改用私密的 `/cron-list` interaction。

## 進階：MCP 建立的排程

Agent 只有在 channel policy 暴露對應 bot-tools 時才能管理排程。Tool exposure 會把一般使用權授予該 owner channel 內每位具有已驗證本地 Discord 身分的成員：成員可跨 creator 列出、建立與更新 recurring cron jobs、reminders 與 monitors。Reminder 只有在 requester 可查看 delivery target 時才會列出，包含 private-thread membership 檢查。Remote A2A task 與 scheduled/background agent 不具這項權限。Delete tools 仍預設關閉；即使暴露，也只允許 immutable creator 或 channel manager：

- `bot_create_reminder`：建立一次性 reminder，例如「10 分鐘後」或「明天 09:00」。
- `bot_update_reminder`：修改尚未執行 reminder 的 name、未來 delivery time、content、enabled state 或 mentioned user。呼叫只會先排入更新；scheduler 通常在 60 秒內套用。
- `bot_create_cron`：建立每次都應公開貼結果的 recurring job。
- `bot_create_monitor`：建立只有 `notify_when` 命中才公開發訊的 recurring background check。

Create、update、delete 都會先寫成 pending action。排入 queue 前，bot 會同步記錄 authenticated actor、action ID、resource、operation 與 changed fields；audit 寫入失敗就拒絕呼叫。Maintenance loop 會重新驗證 scope 與 running state，套用到 slash commands 共用的 channel-scoped store，並記錄 applied 或 rejected。Immutable creator 保留作為 provenance；最後修改執行內容／時間或恢復啟用的成員，承擔後續 usage。Slash commands、buttons 與 WebShare 保留原本 manager/creator 授權，不會被這個 MCP-only 契約放寬。

靜默 monitor check 期間，bot-tools write actions 會被停用。Agent 可以讀取已授權內容，但不能排入 Discord egress、cron/reminder 變更、monitor 變更或 persistent memory write；bot 只會在解析 monitor JSON result 後自行決定是否通知。

## 維運原則

Cron job 與 monitor 都能在沒有人即時觸發時啟動未來 agent work。請綁定明確 channel owner、定期檢查 `/cron-list` 與 `/monitor-list`，並在只應讀資料的 channel 停用可寫 scheduler MCP tools。

Discord 刪除 owner channel 時，bot 會停用該 channel 擁有的全部排程。刪除 reminder delivery thread 時，只停用投遞到該 thread 的 reminders，不影響 sibling reminders 或 parent-channel recurring jobs。刪除 scheduler-created execution thread 時，只會清除可重用的 thread reference，下一次 recurring run 可重新建立。Lifecycle coordinator 也會取消受影響的 active evaluation、丟棄 queued actions 與 egress，並在 Gateway Ready 後 reconcile missing targets。
