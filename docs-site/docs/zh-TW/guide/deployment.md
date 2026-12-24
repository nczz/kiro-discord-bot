# 部署

## 本機 Foreground 啟動

建立 service 前，先用 foreground 啟動：

```bash
set -a
. ./.env
set +a
./kiro-discord-bot
```

確認 bot 登入、slash commands 註冊成功，並能回應 `/doctor`。把 foreground command 轉成服務前，先檢查 [環境變數參考](environment.md)。

## Gateway Runtime invariant

每個 Discord bot token / bot identity 同一時間只能有一個 gateway runtime 上線。Dual-engine 部署是單一 `kiro-discord-bot` process 依 channel/thread 的 `Session.Engine` 選擇 Kiro 或 OMP ACP dialect；不是兩個 bot processes 共用同一 token。

部署或 rollback 時，必須先停止舊 runtime，再啟動替換後的 runtime。reply smoke test 前，先用 process/service metadata 確認唯一 gateway；若要跨主機比對 token，只能比對 token hash，不得輸出 token 明文。健康狀態是：一個 bot identity、一個 gateway process、active scope 只有一個 selected ACP child。

## macOS launchd

macOS 建議用 LaunchAgent，明確透過 shell source `.env` 後執行 release binary。若 private LAN MCP server 在互動 shell 可連，但 launchd 下 `/mcp manage` scan 失敗，請檢查 proxy 變數、Local Network 權限與 service identity。完整 runbook 請看 [macOS MCP 網路](macos-mcp-networking.html)。

## Linux systemd

Linux host 使用 service unit 設定 `WorkingDirectory`、`EnvironmentFile` 與 release binary 路徑。Production 環境應設定 `PREFLIGHT_MODE=strict`，並明確設定 `KIRO_AGENT_ENGINE=v2`；只有通過 release smoke 才切換 V3。先 build/test，再 stop service、替換 binary、start service，最後用 `/doctor` 驗證。

Gateway watchdog 預設啟用。請保留 service manager restart policy，讓無法復原的 Discord Gateway 僵死轉為乾淨的 process restart：

```ini
Type=notify
WatchdogSec=180s
Restart=on-failure
RestartSec=10s
StartLimitIntervalSec=300
StartLimitBurst=5
```

`Type=notify` / `WatchdogSec` 在 systemd host 上屬於可選但建議啟用。Bot 會在 Discord Gateway open 成功後送出 `READY=1`，且只會在 Gateway ready 與 heartbeat ACK 新鮮時送出 `WATCHDOG=1`。啟動後用 `/doctor` 確認 Gateway watchdog 狀態、heartbeat ACK age、reconnect attempts 與 last reconnect error。

### 替換 binary 前先 drain

仍有已接受的 agent 任務正在排隊或執行時，不得停止服務。先載入 service 使用的相同環境，並在 `systemctl stop` 前立即執行 release binary 內建 gate：

```bash
set -a
. ./.env
set +a
./kiro-discord-bot deployment-drain-check
sudo systemctl stop kiro-discord-bot
```

Exit code `1` 代表仍有已接受的工作，部署必須等到工作進入終態。不得刪除 runtime state 來繞過 gate。收到 `SIGTERM` 後，bot 會停止接受新工作、取消 active work、把 active 與 queued Discord jobs 標記為已中斷、記錄終態 audit events，最後才停止 ACP processes。`TimeoutStopSec` 必須維持 `45s` 或更長，避免 systemd 提前中斷這個順序。

若 process 或 host 在 graceful shutdown 完成前 crash，下一次 Discord Gateway 成功啟動時會把持久化的 progress message 與來源 reaction 標記為已中斷。Bot 不會自動重播 prompt，因為先前的 tool calls 可能已產生 side effects；重試前必須先檢查討論串。

## Docker

Compose 設定使用 host networking，掛載所選 engine 的 authentication state 與 project roots，並讓 runtime MCP config 和全域 catalog sources 隔離。Catalog servers 仍需透過 `/mcp` 依頻道啟用。`stop_grace_period` 必須維持 `45s` 或更長，避免 Compose 在 job 終態處理與 recovery state 持久化完成前送出 `SIGKILL`。

## A2A NATS 部署

第一次設定請先看 [使用 NATS 啟用 A2A](a2a-nats-setup.md)，內容從 NATS server、`.env` 到 Discord policy 操作。啟用 bot A2A 變數前，先部署 NATS/JetStream。內部輕量部署使用一個 private JetStream node，搭配 TLS、token authentication、persistent storage、localhost-only monitoring 與 host/network firewalling；強化部署則應使用 `NATS_CREDS_FILE` NKey/JWT credentials、選用 TLS CA validation、每個穩定 bot/base identity 對應一組 credential，且 ACL 必須授權由該 base identity 衍生的 runtime ID subjects，並設定 `A2A_PRODUCTION_SECURITY=true`。透過 service manager 或 container environment 注入 A2A 變數，restart 或 drain bot，然後用 `/doctor` 與 rollout smoke checks 驗證。Setup 與 rollout gates 準備好前，保持 `NATS_URL` 為空。Identity、subject、task、policy 與 delivery model 見 [A2A 協議模型](a2a-protocol.md)。

## WebShare Relay 部署

啟用 WebShare 後會多一個 process：純 Go `webshare-relay` binary。Relay 可放在 nginx、Caddy 或 Traefik 後方，同時提供 TypeScript web UI 與 WebSocket room endpoint。Bot 會以 authenticated host 主動 outbound 連到 relay，因此不要為 WebShare 開 inbound bot port。

Production deployment 應該：

- 在 reverse proxy 或 relay 終止 TLS；
- 將 `RELAY_HOST_TOKEN_FILE` 與 matching `WEBSHARE_HOST_TOKEN_FILE` 放在 repository 外；
- 透過 proxy 保留 WebSocket `Upgrade`、`Connection`、`Authorization`、`Host` 與 `X-Forwarded-Proto` headers；
- 使用足夠長的 WebSocket read/send timeouts；
- 除非已實作 sticky room routing，否則每個 public hostname 只跑一個 relay process；
- restart 後執行 `/webshare status` 與 `/doctor`。

nginx、systemd、Docker Compose、bot env 與 relay env 範例見 [WebShare](webshare.md)。

## Release 更新

tag 或部署 release 前，先執行：

```bash
scripts/release-preflight.sh
```

停止 production service 前，使用 service environment 對 staged release binary 驗證實際 enabled-engine 組合；此命令不會開啟第二個 Discord Gateway：

```bash
./kiro-discord-bot --version
./kiro-discord-bot preflight
```

KDB 與跨越文件支援邊界的 agent CLI 必須視為同一個 compatibility set：一起 stage、一起驗證、保留兩者舊 binary，失敗時一起 rollback。若有修改 ACP、MCP policy、bot tools、cron 或部署行為，請執行 [Release Runbook](release.html) 中對應的 smoke checks。
