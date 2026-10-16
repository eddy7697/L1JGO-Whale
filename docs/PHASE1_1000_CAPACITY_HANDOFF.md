# 第一階段千人容量修正交接（2026-10-17）

## 使用者最新目標與本文件範圍

使用者要求：「下個session繼續處理資料庫同步等待跟世界更新的瓶頸，目標是讓1000人通過第一階段，修完再重測，先不要進第二階段。」

本次只更新記憶與交接，沒有啟動新一輪修正或壓測。上一輪「完成容量調查」已結案，不代表千人已通過；下一輪是新的效能修正任務，必須持續修正、驗證、重測到上述目標達成或有明確阻礙。先維持伺服器同機 loopback 驗收；不開始網路延遲、圖形客戶端或第二階段。不要再問使用者是否要繼續既定修正，也不要自行新增定時排程。

閱讀順序：本文件 → [第一階段完整報告](PHASE1_WORLD_LOAD.md) → 下列原始證據。根目錄 [MEMORY.md](../MEMORY.md) 已加入最新入口；其他較舊記憶中的未清理狀態、下一個 Java audit 任務建議，不是本次目標。

## 接手基準與已完成收尾

- 專案主目錄 `E:/L1JGO-Whale`，主分支 `master`。第一階段整合提交 `2f2c009261b70176851f771f4a2322185db4e902`；原任務 tip `d32655078a5bbcf8b9e2ebf8a9a1893eea352fb6`。本交接文件會另外提交、合併，所以下次 HEAD 應更晚；先重新查狀態。
- 2026-10-17 寫交接前 fetch 成功；`origin/master f95af7db6f24927238032dccb0d01e254043e94f` 已在本機 master 歷史中，沒有待納入的遠端 master 提交。
- 原 `phase1-world-load` 受管理工作樹已封存；原 Claude `E:/L1JGO-Whale-phase1-testbot` 已移除；`codex/phase1-world-load`、`codex/phase1-testbot` 已刪除。不要復用已移除的路徑或舊程序 session ID。
- 下一輪依 `AGENTS.md` 從最新可取得的 master 建立專屬 `codex/phase1-1000-capacity` 分支及獨立工作樹；若名稱已有任務，先核對歸屬。所有編輯、建置、測試與提交在該工作樹進行，最後合併本機 master、驗證、封存並刪除已合併任務分支。
- `java-parity-companions-elf`、`java-parity-items-inn`、`world-light-flicker` 是其他任務，勿修改或清理。主目錄若有新變更／並行使用，先保留並協調，不得 reset、強制切換或自動 stash。
- 上輪完整 `go build ./...`、`go vet ./...`、`go test ./... -count=1 -timeout 180s` 通過；合併後 build、vet、受影響套件測試再次通過。本機當時沒有 Go race 所需 C 編譯器，未跑 race。沒有推送、部署或修改正式服務。

## 已取得的容量證據

各場 300 秒暖機，正式 1200 秒；100 人熱點長測為 7200 秒。分散與 30% 熱點分開測，以下只列最新代表證據，所有歷史失敗仍保留。

| 人數 | 證據／判定 | 熱點移動 p95／p99 | 熱點近戰 p95／p99 |
|---|---|---:|---:|
| 100 | 分散 repeat7 通過；熱點 soak8 兩小時 basic／assets／capacity 全過 | 8.8353／19.8024 ms | 12.8307／20.9504 ms |
| 300 | repeat8 熱點 basic／assets 過；兩個逐人操作尾端延遲失敗，無空白玩家分鐘 | 13.6448／28.0918 ms | 17.3758／33.0166 ms |
| 500 | formal6 分散／熱點未過；逐人延遲失敗，熱點另有傳送 timeout | 27.2569／49.5080 ms | 35.6876／53.1562 ms |
| 1000 | repeat8 熱點 basic／assets 過；整體延遲、1710 個逐人操作 SLO、5 個空白玩家分鐘未過 | 74.8585／107.0987 ms | 86.9970／112.4915 ms |

500 人使用 v10，其餘表中熱點使用 v12；不能把不同版本／場次差額稱為純伺服器加速比例。100 人 PASS 也不等於每次操作零抖動，長測移動 max177.619 ms，仍有約160 ms 同步提交。

已完成：攻擊／施法在 2 ms 輸入輪詢後處理，不再等200 ms世界 tick；分散定期存檔並保留期限；移除部分 debug 格式化、加密配置、空伴隨物與門 AOI 重複工作。有效同條件短 A/B protocol13 的移動／近戰／攻擊施法 p95 分別下降25.9%／21.9%／23.4%，兩輪仍未通過千人容量。不要把已修過的排隊問題當成尚未實作。

## 剩餘瓶頸：證據與未證實部分

### 1. 經濟交易同步 COMMIT 阻塞共同輸入路徑

`repeat8-hotspot-world-300-0efbe7929973`：load029 自療 p99=296.2751 ms（n87）、load214 喝水 p99=238.1129 ms（n55），都在台灣時間22:13:16.780左右完成。原始 `slow_success_count` 與 `slow_successes` 都是 **39筆，不是41筆**，完成時間集中於22:13:16.779～.782。

14:13:17.165 UTC 的迴圈桶：`inventory.mutation.commit`324.8342 ms、total330.9735 ms、packet25 330.9735 ms、Input332.0643 ms、input_tick332.6024 ms。支持一筆同步持久化拖住共同輸入處理；底層等待是磁碟、WAL、鎖、連線池或虛擬化排程，尚未拆清，不能先下結論或只改資料庫參數。

### 2. 世界更新與定期保存仍共用單一世界狀態處理迴圈

`repeat8-hotspot-world-1000-a140d3d9620d`：world_tick最大261.2324 ms、Persistence最大183.2658 ms同在14:37:50.490 UTC桶，input_schedule_lag259.6576 ms也在同桶；input_tick最大110.371 ms、commit72.1487 ms、AI65.9652 ms各在其他桶。這些是巢狀／分桶最大值，**不可相加，也不能說同秒桶必為同一個 tick**。

硬體是 Ryzen9 3900X，12核心／24執行緒，約63.9 GiB RAM；Docker當時可用約31.3 GiB。千人 server平均CPU231.33%是單核心100%口徑，約2.31核心；工作集峰值439.06 MiB。bot平均113.82%。CPU與RAM有餘裕不代表單一處理路徑沒有串行等待；server、bot、Docker DB同機也不等於獨立發壓機硬體極限。

### 3. 千人工作負載有獨立的活動覆蓋缺口

同場 load245第14分鐘、load407第11與12分鐘、load545第11分鐘、load781第14分鐘，attempted／completed／failed皆0。四位都是分散區PvE角色；當窗缺少足夠位置／目標證據，原因未證實。不能用最終座標或怪物出生點推定卡路原因，也不能把沒有成功活動的分鐘剔除。

v12已修正：資產入帳以同鎖單調assetSeq判定快照前後（避免等時掉落重算）；PvE離家30秒無真實成功操作時用既有回城流程恢復。後者不涵蓋在家條件，且在其他角色有觸發不代表這四位已修好。先補低成本、有界的 idle 原因／位置／目標／observer／恢復狀態證據，確認工具行為後修正；不能把 idle、送封包或恢復排程算成功。

## 程式與診斷入口

| 路徑 | 接手重點 |
|---|---|
| `cmd/l1jgo/main.go` | 世界tick、inputPoll、持久化註冊、GM／關機強制保存；兩個ticker仍在同一goroutine |
| `cmd/l1jgo/diagnostics.go` | 有界迴圈診斷、CPU profile；`L1JGO_LOOP_DIAGNOSTICS` 等選用開關 |
| `internal/core/system/runner.go` | `Tick`、`PollInput`、`Observe`；權威世界狀態依目前模型串行更新 |
| `internal/system/persistence.go` | `nextAutoSaveBatch`、`savePlayer`、`SaveAllPlayersWithError`、WAL cleanup；已分散但仍同步 |
| `internal/system/economy_inventory.go` | `persistInventoryMutation` 及交易／物品狀態快照入口 |
| `internal/persist/item_repo.go` | `SaveInventoryMutation`、`saveInventories`、batch／checkpoint／commit |
| `internal/persist/warehouse_repo.go` | `ApplyTransfer`；倉庫與背包同一交易及不確定提交處理 |
| `internal/persist/inventory_diagnostics.go` | 同步observer的階段量測；若引入worker，不能直接從多執行緒寫現有迴圈診斷 |
| `internal/system/npc_ai.go`、`internal/world/` | profile證實後再定位AI、鄰近查詢、世界集合遍歷的成本 |
| `cmd/testbot/world_runner.go`、`world_progress.go`、`world_client.go`、`world_ledger.go`、`world_report.go` | 活動、恢復、資產序號與逐人容量判定 |
| `cmd/loadfixture/`、`scripts/testbot_load.ps1`、`scripts/analyze_world_load.ps1` | 隔離資料、真實TCP發壓、持有量核對與分析 |

建議先拆分同步等待成本，再挑小步可驗證的改動。若採持久化worker／佇列，先設計不可變快照、每角色／跨角色操作排序、有限佇列與背壓、主迴圈套用完成結果、斷線重登／關機drain、失敗重試與不確定commit處理。不得直接讓worker修改共用世界物件、先向玩家報成功再忽略提交失敗，或讓舊保存覆蓋新交易。這是設計方向，尚未實作，不是已決定必須採用的架構。

世界更新若切片／分散，保留AI、戰鬥合法冷卻、buff到期、掉落、碰撞與保存期限，不得單靠降低活動頻率或停用系統讓容量通過。避免未量測就全面重寫成多執行緒世界模型。

## 下一輪執行與完成標準

1. 讀取本文件與完整報告；重新檢查master、狀態、其他工作樹及遠端。建立新分支／工作樹，保存本輪基準的程式commit、設定與server／bot／fixture SHA256。
2. 使用同一版bot與fixture做修改前後配對診斷，優先重現300熱點同步commit尖峰與1000熱點整體延遲。短測或CPU profile只算診斷；必要時分離SQL／COMMIT／鎖等待與世界階段，不能用CPU profile代表I/O等待時間。
3. 先修正並以有意義的回歸驗證經濟原子性、WAL、Dirty版本／重試、交易與倉庫、斷線重登及強制保存。隔離DB故障測試必須涵蓋提交成功但回覆不確定、保存進行時又有新變更等競態。工具修正與server修正分開記錄，保留所有失敗。
4. 修完跑build、vet、受影響套件測試及隔離PostgreSQL回歸。正式負載期間不並行編譯、全套測試或大量分析，避免污染結果。
5. 凍結候選版本，重跑100／300／500／1000 × spread／hotspot八格矩陣，每格300秒暖機＋1200秒正式測量。修正失敗後重跑受影響格；最後用同一候選完成可比較驗收。
6. 千人分散及熱點都滿足門檻後，做1000熱點300秒暖機＋7200秒長測，驗證所有完整玩家分鐘、逐人SLO、資產及退出／WAL。若仍失敗，繼續診斷與修正，不能只靠低CPU、平均延遲或資產正確宣告通過。
7. 更新報告與記憶、保存原始證據和SHA256；納入最新master、重新驗證、合併本機master、確認提交包含關係並清理本任務。未通過千人時明確報阻礙，不啟動第二階段；不自動推送或部署。

沿用驗收，不得偷偷放寬：移動／攻擊／施法／聊天p95≤50 ms、p99≤100 ms；撿物／喝水／換裝100／200 ms；交易最後確認／單次倉庫／NPC／組隊200／500 ms；登入／轉圖1000／2000 ms。每位玩家每個完整分鐘至少一個真實成功操作；同一玩家同一操作≥20樣本也套同門檻。missed≤5%、idle≤25%、各操作明確拒絕≤1%；資源不足、超重、observer fallback、意外斷線／溢出／未解釋資產變動不能忽略。

角色與場景仍為普通Lv50法師、+0裝備、原世界spawn／AI／掉落／碰撞／存檔啟用。活動比例PvE50%、移動20%、NPC／道具10%、交易10%、倉庫5%、社交5%；30%玩家放入40×40熱點，地圖0／4。完整fixture參數以manifest與既有報告為準；不是全體同一時間做同一動作，也不是GM無敵或無限資源。

## 可重用命令（在新任務工作樹內執行）

以下是接手範本，本交接未執行負載；檢查每個native command的exit code，任一步失敗即停止依賴步驟。

```powershell
New-Item -ItemType Directory -Path bin -Force | Out-Null
go build -o bin/l1jgo-candidate.exe ./cmd/l1jgo
go build -o bin/testbot-candidate.exe ./cmd/testbot
go build -o bin/loadfixture.exe ./cmd/loadfixture

# 正式單格範本；依矩陣切換人數及layout，改用本輪唯一label。
& ./scripts/testbot_load.ps1 -ServerExe ./bin/l1jgo-candidate.exe -BotExe ./bin/testbot-candidate.exe -Scenario world -WorldLayout hotspot -Clients 1000 -Slots 32 -WorldTerrain -BindWorldNpcs -WarmupSeconds 300 -DurationSeconds 1200 -MaxEvents 100000 -Label phase1-next-1000hot

# 長測沿用相同候選／設定，DurationSeconds改7200；勿因只看到程序exit0就判容量通過。
& ./scripts/analyze_world_load.ps1 -ResultsRoot ./bin/load-results -OutputFile ./bin/phase1-next-analysis.json

# 獨立於正式負載執行的基礎驗證；變更涉及的經濟回歸另按套件補足。
go build ./...
go vet ./...
go test ./... -count=1 -timeout 180s
& ./scripts/test_world_fixture.ps1 -Suite fixture
& ./scripts/test_world_fixture.ps1 -Suite persistence
```

runner會建立隨機名稱、僅loopback的一次性PostgreSQL容器，測試專用帳號與runtime；不得讀正式`.env`、指向正式DSN、重啟正式遊戲服務。CPUProfileSeconds／Delay可用於獨立診斷場，該場標diagnostic_only，不算容量驗收。確認 `bot.json` 的basic／capacity、`assets.json`、`run.json`及分析結果，不能只看harness結束。

舊備份批次含固定archive位置及依`PSScriptRoot`推導的工作樹路徑；**不要直接在證據目錄執行舊run-phase1-final-v12.ps1或matrix腳本**。若重用，複製到新任務bin後改成本輪新archive及新label；原始歷史目錄不可覆寫。新的可分享證據只複製run根目錄公開檔案，不遞迴帶入runtime／臨時憑證。

## 證據索引與協作

永久本機證據：`E:/L1JGO-Whale/bin/phase1-world-load-20261016/`（Git忽略，另一台機器不會隨checkout自動取得）。

- `completion.json`：本機master合併、測試與清理完成；`sha256-index.json`含1051個檔案，不包含索引自身。
- `results/`：984個公開run根目錄檔案，已與原工作樹逐檔SHA256核對；`binaries/`有23個已核對的執行檔。
- `phase1-analysis.json`含完整歷史；`formal6-batch.json`、`repeat7-batch.json`、`repeat8-batch.json`、`soak8-batch.json`保留判定；`final-go-tests.log`、`master-integration-tests.log`是既有驗證。
- 代表run：`repeat7-spread-world-100-a3249cb9fee9`、`repeat8-hotspot-world-300-0efbe7929973`、`repeat8-hotspot-world-1000-a140d3d9620d`、`soak8-hotspot-world-100-e2effc5e9c74`。
- 固定server `l1jgo-warehousediag.exe` SHA256 `222C840E5AF94152AC7A1AD3CA96552C2D95478974271FD2A3AB13D751F74F1C`（source cf930c4）。fixture SHA256 `248598F1D99A6312FA802BB5F3971F6B8ED367F4F30469193E2306A3CA5FEFBD`（source7006227）。
- v12bot `testbot-world-v12.exe` SHA256 `18C68AA70E7CD6ABC3C70910E324270881F8C2670C1DC66E15E9EE5621AA9A79`，整合來源 `5a9aff89c960c33bbb76b6e6fc15d35f640f9a58`。伺服器與fixture在repeat8未改，不可把bot改版造成的差異都記為server改善。
- 既有Claude session：<https://claude.ai/code/session_01LFvLpLCCfzVM6vxJorwDvn>。使用者已明確允許向**該session**分享本輪壓測專案／結果路徑、synthetic玩家代號、延遲、活動紀錄與失敗原因，不含密碼或正式玩家資料。先讀其最新狀態再協調；它的原testbot分支已清理，若分工修改須新建獨立工作樹並由主代理整合，避免兩邊同時跑壓測。

本handoff沒有預先決定需要再讓Claude改程式；已有證據可先由接手session分析。沒有新的遠端推送、部署或第二階段授權。
