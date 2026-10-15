# Java 生怪資料對齊（audit 1-19）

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

此項完成資料對齊，標為「待驗證」，不代表整套生成行為已對齊。audit 2-5 仍待實作：min/max 隨機重生、417 筆 near_spawn、spawnlist_time、delay_interval。現階段保留 Go 的 `respawn_delay=max(min,max)`；原始 min/max 另存，避免下輪遺失來源。地圖 MonsterAmount、Java 事件開關（Halloween、JpPrivileged、TalkingScrollQuest、GMshop）與其他第六節設定也未在本批新增；原始 count>0 資料沒有按這些開關裁切。

V-19 應在測試伺服器重啟載入後確認青蛙、地圖 13 的七組怪物、商人／傳送師／盟屋管家、Go 副本入口與 `.tospawn`，檢查地圖或模板缺失警告、密度與出現位置。量測與重生排程差異分開記錄。未部署、未重啟現有遊戲伺服器。

## 自動化證據

- `cmd/sqlconv/spawn_java_test.go`：完整匯入、原始欄位、跨表同 ID、重複座標、停用／殘留排除、NPC 表怪物、近玩家旗標、重跑一致、錯誤來源不覆寫與不混合快照。
- `internal/data/java_spawn_snapshot_test.go`：實際 YAML 的數量、所有模板引用、唯一來源 ID、青蛙 46 點／95 隻、七筆現行 DB 修正，以及 Java/extra 合併、兩個副本入口、7785 內容、GM 查詢與衝突拒絕。
- `5d24cc7` 與 Claude 的 `86f4a46` 整合為 `ab07e33` 後，`go build ./...`、`go vet ./...`、`go test ./... -count=1` 全部通過（system 99.047 秒），`git diff --check` 通過。Claude 唯讀審查提出的 Go 入口遺失問題已以 extra 資料與回歸測試修正。
