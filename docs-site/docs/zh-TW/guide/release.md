# Release Runbook

Tag、publish 或部署新 release 前使用這份 runbook。

## 1. Preflight

執行標準 preflight：

```bash
scripts/release-preflight.sh
```

若修改 ACP、engine 整合、MCP policy、`bot-tools` 或 cron pending ingestion，也執行對應 smoke checks。`RUN_ACP_SMOKE=1` 會依序驗證 Kiro V2 與 V3；OMP 維持獨立 smoke：

```bash
RUN_ACP_SMOKE=1 KIRO_CLI=$(which kiro-cli) scripts/release-preflight.sh
RUN_OMP_SMOKE=1 OMP_PATH=$(which omp) scripts/release-preflight.sh
```

若修改 A2A NATS 行為或 rollout configuration，也執行：

```bash
go test ./a2a ./channel ./internal/botmcp ./bot ./audit ./locale -run 'Test.*A2A|TestDoctor.*A2A'
python3 - <<'PY'
from pathlib import Path
rollout = Path('docs/a2a-nats-rollout.md').read_text()
for required in ['local two-bot smoke', 'same-channel co-present smoke', 'cross-server proxy smoke', 'NATS restart smoke', 'credential revocation smoke']:
    assert required in rollout
print('a2a-rollout-guide-ok')
PY
```

## 2. Review Diff

Tag 前確認：

- 文件與行為變更一致。
- 新增 `.env` 變數已文件化。
- 測試覆蓋改動的 contract。
- 部署注意事項包含必要 migration。
- 產物檔沒有被 staged。
- 確認部署注意事項保留 gateway invariant：每個 Discord bot token / bot identity 只對應一個在線 gateway runtime，即使 Kiro 與 OMP 同時 enabled。

若這次包含 agent-engine 架構變更，也要確認：

- 記錄每個 enabled engine 的 `kiro-cli --version` 與 `omp --version`，並對照 [Agent Engines](agent-engines.md) 的支援表；低於最低版本者先升級，高於最新驗證 baseline 者先跑真實 runtime smoke。
- Kiro-only 升級不需要新增環境變數。
- OMP 仍是 opt-in，並明確記載需要先安裝且認證 `omp` binary。
- `AGENT_ENGINE` 預設為 `kiro`，`AGENT_ENGINES_ENABLED` 只控制 `/engine` 可切換的清單。
- Kiro 與 OMP runtime isolation 都已文件化：`DATA_DIR/kiro-agent-runtime` 與 `DATA_DIR/omp-agent-runtime/sessions`。
- `OMP_PROFILE` 沒有被描述成必填；若使用，必須由執行 bot 的同一個 OS service user 先完成認證。
- `/status`、`/models`、`/model`、`/agent`、`/thinking`、`/usage`、`/audit prompt`、MCP policy、cron 與 thread agents 都有針對變更的 engine path 做測試或 release smoke check。

## 3. Tag and Push

```bash
git tag vX.Y.Z
git push origin main vX.Y.Z
```

Release workflow 會為 Linux/macOS、amd64/arm64 建置 archives。每個 archive 應包含：

- `kiro-discord-bot`
- `mcp-discord` 或 `mcp-discord-server`
- `mcp-media` 或 `mcp-media-server`
- `webshare-relay`

## 4. 驗證 GitHub Actions

```bash
gh run list --workflow release --limit 1
gh run view <run-id>
gh release view vX.Y.Z --json tagName,name,isDraft,isPrerelease,url
```

Release 尚未存在、仍是 draft，或 artifacts 尚未可用前，不要部署新 tag。

## 5. 部署

Systemd hosts：

1. 下載 release archive，並用 `checksums.txt` 驗證。
2. Stage 新 binaries，不先覆蓋正在執行的版本。
3. 載入 service environment，並以 service user 對 staged binary 執行 `kiro-discord-bot --version`、`kiro-discord-bot preflight` 與 `kiro-discord-bot deployment-drain-check`。
4. 備份目前 KDB binaries 與本次要升級的每個 enabled Kiro/OMP binary，記錄版本及 hash。
5. Drain gate 通過後才停止 service。
6. 原子替換完整 compatibility set。
7. 啟動 service。
8. 驗證 startup version、strict preflight、logs、`/doctor`、restart count 與 one-gateway invariant。

macOS launchd hosts：

1. 驗證 archive checksum，將 binaries stage 到 local install directory，並保留 `.env`、data 與 launchd plist。
2. 載入 LaunchAgent environment，對 staged binary 執行 `kiro-discord-bot --version`、`kiro-discord-bot preflight` 與 `kiro-discord-bot deployment-drain-check`；不得開啟第二個 Gateway runtime。
3. 備份目前 KDB binaries 與本次要升級的每個 enabled Kiro/OMP binary。
4. 重啟前先重新簽署替換後的 Darwin binaries，避免 macOS AppleSystemPolicy 殺掉 MCP child process，導致 agent 只看到 `Transport closed`：

   ```bash
   for bin in kiro-discord-bot mcp-discord mcp-media mcp-discord-server mcp-media-server; do
     [ -e "$bin" ] && codesign --force --sign - "$bin"
   done
   ```

   請在 install directory 內、複製 release binaries 後執行；簽署會改變已安裝檔案 hash，所以需要和 release asset 比對時要先比對再簽。
5. `launchctl kickstart -k` service。
6. 確認 `Bot running as ...`、strict preflight、`/doctor`，且在有啟用 `mcp-discord` 時執行 MCP smoke，例如 `/mcp manage` 或簡單 agent reply。

## 6. Post-deploy Checks

- 確認每個已部署 Discord bot token / bot identity 只有一個 gateway runtime 在線；跨主機檢查時只能比對 token hash，不得輸出 token 明文。
- 在一般 parent channel 執行 `/doctor`。
- 測試簡單 agent reply。
- 測試 `/status`。
- 如果 MCP 有變更，開 `/mcp manage` 掃描 configured server。
- 如果 cron 有變更，跑一個安全的 `/cron-run`。
- 如果 thread 行為有變更，開新任務並在 thread 內延續。
- 如果 engine 行為有變更，在每個 enabled engine 的 channel/thread scope 測 `/engine`、`/models`、`/model`、`/agent`、`/thinking`、`/status` 與 `/usage`。
- 如果 A2A NATS 有變更或正在啟用，請完成 [A2A NATS rollout gates](../../guide/a2a-nats-rollout.md)：local two-bot smoke、same-channel co-present smoke、cross-server proxy smoke、NATS restart smoke、credential revocation smoke 與 rollback smoke。

完整 channel/thread 與 Kiro/OMP checklist 請使用 [操作矩陣](operation-matrix.md)。

## 7. Rollback

新 release 通過 live checks 前，保留上一版 binaries。若只更新 KDB，還原上一版 KDB release binaries；若 KDB 與 agent CLI 一起跨越文件支援邊界，必須還原完整 compatibility set：KDB 加上該次交易中變更的每個 Kiro/OMP binary。不得 rollback auth/config/data directories，也不要刪除 `DATA_DIR`、Docker volumes、`.kiro/` 或 `.env`。

還原後先執行 standalone preflight，再啟動 service。A2A rollback 時，將 `NATS_URL=""`，restart 或 drain bot，保留 `DATA_DIR` 下的 A2A stores/audit rows 供 postmortem，執行 `/doctor`，並驗證簡單的非 A2A Discord reply。

Rollback 後重啟 service 並跑 `/doctor`。

## 8. Agent CLI 升級

Kiro CLI 與 OMP 都是外部 agent CLI。這個 repository 不發布也不更新這兩個 CLI；請使用各自工具更新，並在更新後重啟 bot。

```bash
kiro-cli update -y
kiro-cli --version

omp update --check
omp update
omp --version
```

不要在 bot 運行中直接替換 agent CLI，否則新 channel/thread 可能在 rollout 完成前啟動已變更的 binary。先 stage 新 KDB 與 agent CLI，以 service user 執行 standalone preflight，drain 後在 service 停止期間替換完整 compatibility set。任一 agent CLI 升級後都要重啟 bot，讓 strict startup preflight 與後續 agent sessions 使用新的 binary。重啟後執行 `/doctor` 驗證 enabled engines。
