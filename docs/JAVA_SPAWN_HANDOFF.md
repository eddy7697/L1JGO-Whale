# Java 生怪資料與排程對齊（audit 1-19／2-5）

本批從本機 `master c95b4fd` 建立 `codex/java-audit-spawn-data`。2026-10-15 成功同步 origin，遠端仍為 `f95af7d`；本機 master 已包含上一批拍賣與覺醒整合。

## 來源與比對

Java `E:/L1JTW-Eddy/.env` 的 `L1J_DB_URL` 指向 `l1jtw`。本批只讀取本機 `mysql8.0` 容器內這個資料庫的 `spawnlist`、`spawnlist_npc` 靜態表，未修改資料庫、玩家資料或執行中伺服器。

| 資料表 | 原始筆數 | count > 0 | count = 0 | 啟用 count 加總 |
|---|---:|---:|---:|---:|
| spawnlist | 11,729 | 6,744 | 4,985 | 27,058 |
| spawnlist_npc | 2,380 | 2,349 | 31 | 2,349 |
| 合計 | 14,109 | 9,093 | 5,016 | 29,407 |

舊 Go YAML 為 7,810 筆、count 加總 50,142；Java 基底重建為 9,093 筆、29,407。另保留 54 筆／675 隻 Go 專屬內容，合計 9,147 筆／30,082。這是基礎生成數量，不包含怪物群體成員、地圖倍率、地圖通行檢查或事件開關的影響，不能直接當作線上實體數。`data/runtime/gm_spawn_list.yaml` 執行期 GM 增補未修改。

Claude 交叉審查發現直接替換會移除既有副本入口，因此將舊基底中「NPC 在 Java 兩張完整表都不存在（包含 count=0 列）」的 54 筆移到版控檔 `spawn_extra_list.yaml`。包含漢 46180、愛德納斯 46181 入口與地圖 7785 的 16 筆生成，原座標、數量、spread 與其他欄位全部保留；共 17 種 NPC。`source=extra`、ID 900000001–900000054，可由 `.tospawn` 查詢。啟動先載 Java 基底，再載 extra，最後載 GM runtime；缺少／無效 extra 或其 NPC 已出現在新 Java 基底時報錯，避免靜默遺失或重複生成。

Java 只有停用列的 NPC 不列入 extra（舊檔有 343 列，其中也有原已停用列），因此沒有因保留 Go 內容而重新啟用 Java 明確停用的怪物。這 54 筆屬為維持既有 Go 功能而保留的資料差異，沒有把其數量算入 Java 基底驗收。

主要數量修正（NPC ID：舊 → 本批合計）：45136：615 → 162；45041：635 → 184；45144：465 → 87；45147：340 → 27。這些變更採 Java count，實機應留意密度。Java NPC 表的單點資料直接使用原始座標／randomx/y；舊資料的 `spread: point` 不混入 Java 基底，extra 的既有設定保留。

青蛙 45005 實際為 88 筆，其中 46 筆啟用、95 隻，原 audit 的 93 筆不正確。全部啟用資料已以獨立 Python 比對逐欄驗證，停用資料全部排除，沒有多餘資料或重複的 `(source,id)`。

Java 儲存庫 `db/l1jtw_InnoDB.sql`（SHA-256 `0db85c89dbb9df6668c058064f5e90d33c243456de1582b1c822728299b890f4`）與現行 DB 有七筆數值差異：`spawnlist.id=1300001..1300007`、地圖 13，DB 的 min/max 為 20/30 秒、respawn_screen=1；舊 SQL 為 0/0、0。本批採 DB 值。重新以舊 SQL 匯入會退回這七筆，因此優先從現行 DB 匯出。

比對用數值快照 SHA-256：`67920bbfbfd4d2f743ded43b61944b7f16caeba21c6ec6e8c0c74884873746a8`。計算方式為兩表依序、各自按 id 排序，排除 location，其餘欄位依原表順序以十進位數字、逗號分隔、UTF-8/LF（包含最後換行）編碼。

## 可重現匯入

新增 `go run ./cmd/sqlconv spawnjava -sqldir <SQL目錄> -outdir data/yaml`。SQL 目錄可含完整的 `spawnlist.sql` 與 `spawnlist_npc.sql`，或只有 `l1jtw_InnoDB.sql`；不允許一張新表搭配另一張舊快照。既有 `spawn`／Yiwei 保留 NPC 的工作流程仍保留。

從已認證的 MySQL 環境以 `mysqldump --single-transaction --no-tablespaces --set-gtid-purged=OFF --no-create-info --skip-extended-insert --skip-add-locks --skip-disable-keys --skip-comments l1jtw <table>` 分別匯出兩表。匯出期間應確保靜態表沒有編輯者；不要匯出帳號或角色資料。工具要求單列 positional INSERT，拒絕錯誤欄位數、不合法數值、重複 ID、缺少 NPC 模板與空表，來源驗證失敗時不覆寫既有 YAML。

- 保留原始 id/source，兩表相同 ID 不衝突；`.tospawn` 可使用 Java ID，NPC 來源仍依既有邏輯優先。
- 依表名區分來源，不以 `L1Monster` 判定：`spawnlist` 的非怪物與 `spawnlist_npc` 的怪物都保留；相同座標的不同 ID 也不擅自合併。
- `near_spawn` 是靠近玩家重生，不能當成避開玩家。匯入時 `avoid_pc` 依 Java `L1Spawn` 的怪物類別與 `respawn_screen` 推導；原始 near_spawn 另存。
- 固定排序後重跑輸出完全相同，不累積舊資料；所有啟用資料的 NPC 模板均存在。
- 所有群體 ID 皆存在；地圖 8011 的兩個 NPC 缺少 map_list 資料，舊版也已有這兩筆，列入實機檢查而未臆造地圖資訊。

## 後續範圍與實機驗證

此項資料對齊標為「待驗證」。第五批已補 audit 2-5 的 min/max 隨機、417 筆 near_spawn 與 spawnlist_time，詳見下節；原始 min/max 已供執行期使用。地圖 MonsterAmount、Java 事件開關（Halloween、JpPrivileged、TalkingScrollQuest、GMshop）與其他第六節設定仍未新增；原始 count>0 資料沒有按這些開關裁切。

V-19 應在測試伺服器重啟載入後確認青蛙、地圖 13 的七組怪物、商人／傳送師／盟屋管家、Go 副本入口與 `.tospawn`，檢查地圖或模板缺失警告、密度與出現位置。量測與重生排程差異分開記錄。未部署、未重啟現有遊戲伺服器。

## 自動化證據

- `cmd/sqlconv/spawn_java_test.go`：完整匯入、原始欄位、跨表同 ID、重複座標、停用／殘留排除、NPC 表怪物、近玩家旗標、重跑一致、錯誤來源不覆寫與不混合快照。
- `internal/data/java_spawn_snapshot_test.go`：實際 YAML 的數量、所有模板引用、唯一來源 ID、青蛙 46 點／95 隻、七筆現行 DB 修正，以及 Java/extra 合併、兩個副本入口、7785 內容、GM 查詢與衝突拒絕。
- `5d24cc7` 與 Claude 的 `86f4a46` 整合為 `ab07e33` 後，`go build ./...`、`go vet ./...`、`go test ./... -count=1` 全部通過（system 99.047 秒），`git diff --check` 通過。Claude 唯讀審查提出的 Go 入口遺失問題已以 extra 資料與回歸測試修正。

## 第五批：生成排程（audit 2-5）

基準為本機 `master cf4f349`；2026-10-15 成功 fetch，origin/master 仍為 `f95af7d`。Codex 使用 `codex/java-spawn-scheduling` 獨立工作樹整合；同一右側 Claude Code session 使用 `codex/java-near-spawn` 實作選點並交叉審查排程。Claude 提交 `72dc9cf`／`e3fbdb4` 在整合分支分別為 `6362115`／`f727a46`。

### 資料與執行期

- 新增必要的 `data/yaml/spawn_time_list.yaml` 與 `go run ./cmd/sqlconv spawntime -sqldir <SQL目錄> -outdir data/yaml`。接受 `spawnlist_time.sql` 或完整 `l1jtw_InnoDB.sql`，先驗證再取代輸出；不合法時刻、等長起訖、重複 ID、錯誤欄位數及布林值皆拒絕。
- 只讀現行 Java DB 與 repo SQL，五筆時間資料相同：62086、62087、62088、62089、62092，全部是遊戲時間 `[18:00:00,04:00:00)`、`delete_at_endtime=1`。62092 在 Java 沒有對應生成點，保留來源列並於啟動警告；實際掛接四筆，全部 `mob_group_id=0`。只用 `source=mob` 的 ID 聯結，不會誤掛到相同 ID 的 npc／extra。
- 開服在時段外時保留不可見、無碰撞的生成名額；遊戲時鐘（6 倍速度）進入區間時生成。跨午夜採開始包含、結束不含。到期立即移除外觀、碰撞與聊天，不觸發擊殺、掉落、經驗或副本死亡事件；同一名額隔日重用，避免重複增生。
- 正常、GM 及離線主人之寵物／召喚獸擊殺皆排入同一重生流程。屍體消失後才抽整數秒 `[min,max)`；`max<=min` 用 min，Java 0/0 在下個 tick 重生。extra／舊格式仍保留固定 `respawn_delay` 和零值不重生。舊 GM runtime 僅有正值 delay 時仍為固定值；新 `.insert mob` 保存 Java 的 60～119 秒範圍，重新啟動後不丟失。`source=npc`（含 GM 插入）的 0/0 永久點也對齊 Java，從舊 Go 不重生改為屍體消失後重生。
- `delete_at_endtime=false` 時活怪不刪除，時段內已排定的重生可跨結束時間；時段外才完成屍體刪除的名額等下一次開始。復活會取消待重生旗標，不能復活尚未出現的等待名額；`.cleartest` 不會刪掉 Java 0/0 永久生成點。
- `near_spawn=1`：立即初次配置採原點／區域，所有延後的 SpawnTask（含延後初次配置）則在同地圖、同 ShowID 的隨機玩家 30 格內取點；無玩家走一般區域。畫面內避開玩家的候選或沒有可用點時，3 秒後重試。near 的回退仍需可通行、未被佔用且避開同 ShowID 玩家，不會退回牆內。

### Java 對照與明確界線

`L1Spawn.java:263-278` 隨機延遲／6 倍時鐘、`:297-325` 初次配置、`:365-427` near／玩家可見重試、`:436-438` 永久重生、`:531-548` 到期刪除；`L1NpcInstance.java:1270-1324` 屍體刪除後排程；`TimePeriod.java:14-31` 半開時間區間；`SpawnTable.java:102-103` near 與時間表掛接。

Go 以 200ms tick 管理名額；到期刪除不等待 Java 的下一個遊戲分鐘，且 delete=true 時不讓舊計時器暫時在時段外生成。Java `_mobs` 保留舊死亡物件、到期可能再次排程同一名額的瑕疵不搬移。near 保留 Go 格子佔用與 ShowID 隔離；取樣採拒絕地圖外座標，Java 則先裁切取樣框，邊界機率略有差異。非 near 的既有寬鬆選點回退本批未重寫。

群體子怪依 Java 不加入限時根名額清單，不隨根名額直接刪除；既有 Go 群組解散／晉升與根名額重生模式保留。Java `remove_group_if_leader_die=false` 必須等整組全滅才重生的完整群組週期仍是既有差異，不影響本批四筆 group=0 的生效限時資料。日期區間（Java 原碼註解停用的 period_start/end）、事件開關與 MonsterAmount 不屬本批。

新增自動化涵蓋：實際五列快照／四列掛接與跨來源隔離、跨午夜／秒邊界、非法 SQL 不覆寫、開服時段內外、三個日週期名額不膨脹、到期外觀與碰撞清理、同 ShowID 封包、屍體後抽延遲、0/0、固定／反向區間、delete=false 跨窗、near 延後與 3 秒重試、牆內回退拒絕、GM 持久化重載及舊 extra 相容。客戶端流程見 V-20；未部署、未重啟執行中伺服器。

排程實作提交 `6218922`，與 Claude 原分支歷史整合為 `5331d96`（整合前後程式樹無差異）。`go build ./...`、`go vet ./...`、`go test ./... -count=1` 全通過，system 101.954 秒；`git diff --check` 通過。Claude 最後唯讀審查沒有阻擋問題。舊的無呼叫者 `spawnNpcs` 已標示棄用，啟動只走含排程的 `spawnNpcsSafe`。
