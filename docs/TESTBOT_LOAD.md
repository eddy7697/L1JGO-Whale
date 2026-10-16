# Testbot 隔離壓測

使用真正的 3.80C TCP 封包、加解密、登入與遊戲處理路徑。每個 bot 都有獨立帳號及連線，不需要啟動圖形客戶端。`cmd/testbot` 的原有功能測試模式保留。

## Windows / Docker 執行

在本任務的獨立 worktree 編譯：

```powershell
go build -o bin/l1jgo.exe ./cmd/l1jgo
go build -o bin/testbot.exe ./cmd/testbot
go build -o bin/loadfixture.exe ./cmd/loadfixture
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/testbot_load.ps1 -ServerExe bin/l1jgo.exe -Clients 12 -Scenario mixed -DurationSeconds 60 -WarmupSeconds 10 -Label candidate
```

需要 Docker Desktop 與 `postgres:15-alpine`。執行腳本每次建立新的容器、隨機密碼與 `l1jload_` 資料庫，DB 和遊戲伺服器只綁定 `127.0.0.1` 的動態埠。腳本不讀取 `server.local.toml`，也不使用既有遊戲資料庫。子程序會清除繼承的 `PG*` 設定；啟動前使用伺服器本身的設定解析器檢查 DSN、loopback 綁定與帳號設定，避免文字替換失敗時回退至正常環境。結束時只停止自己建立的程序及容器；輸出保留在 `bin/load-results/`，產生的含密碼設定會刪除。

參數 `Scenario` 支援 `move`、`trade`、`warehouse`、`mixed`；`Clients` 為偶數，mixed 建議使用 6 的倍數。`Slots` 預設 32，可調整為 2 至 100；背包大小會影響完整快照的存檔成本。首次先以少量玩家跑短測，再增加人數和時間。

## 固定測試資料

- 普通玩家，無 GM 權限；每帳號一名騎士，等級 50、STR/CON 18。
- 每角色金幣 1,000,000、治癒藥水 100，另有 `Slots-2` 件匕首。使用獨立物件 ID。
- 地圖 4 替換為 512 × 512 的可通行安全區。配對玩家相鄰、面對面，每對相隔 12 格；附近有個人倉庫 NPC 60001。
- 移除怪物、其他 NPC、光源、門、陷阱與限時生成規則。保留相同遊戲系統、物品定義、反作弊與封包速率限制。
- 系統 tick 200 ms、輸入輪詢 2 ms、資料庫連線池 20/5；線上上限調成 1024、禁止自動建帳號、log 等級 warn。

這是經濟操作與移動的可重現負載，不能直接外推成完整正式世界的容納人數。怪物 AI、戰鬥、跨網路延遲、不同硬體與資料庫磁碟仍需另測。

## 通過條件與輸出

Bot 以收到的成功封包及狀態變化確認操作，移動由另一名玩家收到的廣播確認。登入、暖機、測量窗口分開計數；錯誤或逾時不能算成成功。延遲百分位只反映成功操作，必須連同錯誤率一起判讀。

每輪輸出：

- `bot.json`：操作成功數、錯誤／逾時、吞吐量、延遲分位數與有限事件記錄。
- `assets.json`：等待所有帳號完成登出存檔後，從 PostgreSQL 核對背包＋倉庫的物品總量、扣除每次提領 30 金幣後的總金額、正數數量、物件 ID 唯一性、倉庫歸屬與未處理 WAL 為零。提領數含暖機。
- `server-process.json`：每秒取樣的伺服器累積 CPU 秒、working set 與 private bytes。此原始序列包含登入／暖機，分析時須標明窗口；不等於 tick 或 SQL 延遲。
- `run.json`：測試參數、二進位 SHA-256 與執行環境資訊。
- `*.log`：伺服器、bot 與核對錯誤。失敗時保留診斷，腳本以非零狀態結束。

`loadfixture` 僅接受明確的 loopback PostgreSQL URL 與 `l1jload_` DB 名稱；seed 拒絕非空資料庫，verify 必須有 fixture 標記。它不會替測試修正金幣、物品或線上狀態。資料核對本身有 PostgreSQL 回歸，刻意多出 1 金幣、重複 ID、未登出帳號、未處理 WAL 或錯誤倉庫歸屬都應失敗。等待登出最多檢查 30 次、間隔 1 秒，單次資料庫核對上限 2 分鐘；失敗的查詢保留診斷並重試，不會中止第一次尚未完成的存檔。

## 修正前後比較

從兩個精確提交的獨立 worktree 分別編譯 server，將兩個 exe 傳給相同版本的腳本和 testbot。每輪重新建立資料庫；使用相同 clients、slots、scenario、duration、warmup，交替前後版本順序並重複測量。勿同時跑兩個版本的效能測試，以免互相競爭 CPU／磁碟。

先確認兩邊操作和資產檢查都通過，再比較每種操作的 p50/p95/p99、最大延遲、成功吞吐量及 CPU／記憶體。若有逾時或拒絕，該輪不能當作「更快」的正常成功結果。這些情境採用有限同時操作，吞吐量會受 bot 節奏與回應等待影響，並非宣稱已找到伺服器極限。

防複製使用原子交易與完整背包快照，本身可能增加 DB 寫入與尾端延遲。比較必須使用真實修正前後版本，不能關閉安全機制模擬基準。強制中斷／DB 故障恢復另由經濟安全回歸驗證；本腳本在正常登出存檔後核對資產，不將停止空伺服器當成 crash recovery 測試。

可用下列指令彙整通過的輪次（失敗輪次應另讀 log，不能默默當成缺漏數據）：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/summarize_testbot_load.ps1 -ResultsRoot bin/benchmark-results -OutputFile bin/benchmark-summary.json
```

彙整只使用 `measured_started_at` 至 `finished_at` 之間的 CPU 取樣。`server_cpu_percent_one_core=100` 代表使用一個邏輯核心，不是整機滿載；bot 的 CPU 也另外列出。PostgreSQL 容器 CPU 不包含在 server CPU 中。倉庫情境目前為個人倉庫，沒有把血盟倉庫單人鎖定當成多人並行吞吐量測試。

## 有界 CPU 採樣（只供診斷）

`testbot_load.ps1` 可選 `-CPUProfileDelaySeconds 180 -CPUProfileSeconds 120`；預設採樣秒數為 0，正式驗收保持關閉。啟用後在隔離伺服器遊戲迴圈啟動起算的延遲後採樣，輸出本輪目錄的 `server-cpu.pprof`，到期主動結束並封存檔案。整輪執行時間須足以包含延遲及採樣時間，讀取失敗或檔案未完成時不能當成有效 profile。檔案不覆蓋既有路徑，也不開啟 HTTP 監聽。

伺服器選項為 `L1JGO_CPU_PROFILE`（新檔路徑）、`L1JGO_CPU_PROFILE_DELAY` 與 `L1JGO_CPU_PROFILE_DURATION`（Go duration）。runner 清除外部繼承的這三項設定，只套用本輪明確參數，結束後還原。啟用輪次的 `run.json` 記錄 `diagnostic_only=true`；world 分析器強制標為 `diagnostic_only`，即使 bot 百分位偶然達標，也不當作正式容量通過。採樣與結束 profile 本身會影響時間，修正後仍須無採樣重測。

既有 `L1JGO_LOOP_DIAGNOSTICS` 計時另包含 `inventory.save.*` 與 `inventory.mutation.*` 的 begin（含取得連線）、batch、checkpoint、commit 和 total。多角色交易會有多次 batch／checkpoint；total 包含子階段，不應相加重複計算。未啟用診斷時不讀取這些階段的時鐘；計時不更動交易、WAL、錯誤或不確定提交時的停機保護。