# Godot 與 Eddy 行為驗收紀錄

2026-12-13 的結論為 **功能、行為、可調參數和容量均未全面達標**。這次用同一個 Godot 客戶端在兩套隔離伺服器重跑部分操作。下表只對實際斷言負責。即使選單能打開，仍須分別驗證成功、失敗、取消、超時、斷線和重登。

## 驗收基準

- Go 從本機 `master a72f96b` 開始。當時 `origin/master f95af7d` 落後 148 筆。現有部署的 TOML 與本機私有設定維持原樣。
- Eddy 使用 `E:/L1JTW-Eddy` 的 `test/godot-1208 349b20b`、該目錄既有 JAR，以及在隔離 MySQL 8.0.46 匯入的 SQL 與 32 份遷移。JAR SHA-256 為 `0990545CB76A7EBB8DA97471BED8F3CF4373B603FC1F0284D559BE788AB1CDAD`。未以正式資料庫取樣。
- Godot 4.7.2 以 headless 執行 `E:/L1J-godot-client/godot` 的 3.80C NetClient。工作期間客戶端從 `7ec9122` 到 `a78da5a`，差異包含世界顯示和 UI。兩端最終比對採用本機 editor DLL，SHA-256 為 `EADD66A87E3B9AE9B3B6779CB0338F8C6B66B6D0B15A4AEE8C599641084CD26E`。未覆蓋使用者的介面設定，也未驗收原版客戶端。
- 雙端以測試用兩名 50 級法師登入，測試帳號的屬性和物品由腳本建立。Eddy 使用 properties，Go 使用 [server.godot.toml](../config/server.godot.toml)。測試時兩端開啟四個 Godot 專用開關，關閉自動註冊。Eddy 不載入正式 .env。Go 測試環境沿用負載腳本將人數上限設為 1,024。沒有以這些條件宣稱營運設定已相同。

## 雙端 Godot 實測

最後一輪 Go 連線紀錄為 `godot-move-2-a4214f24019b`，與最終千人短測使用同一份伺服器執行檔。Eddy 測試使用相同腳本與 DLL。Go 在 `godot-move-2-9e91256cae16` 的嚴格模式已因血盟回覆差異回傳失敗。即使其他斷言通過，仍未達到完整對齊。

| 同一段客戶端操作 | Eddy | Go | 判讀 |
|---|---|---|---|
| 登入、選角、進世界 | ID 10000，地圖 4，HP 1000/1000，MP 100/100 | 相同 | 指定角色成功 |
| 8 筆背包反轉、斷線再登入 | 順序保留 | 順序保留 | 逐筆檢查物件 ID、數量和名稱非空。未比對每件物品的全部說明文字 |
| 組隊先拒絕，再接受 | 雙方 0 人再 2 人 | 修正後相同 | 原 Go 將序號當答案，序號 0 時按同意也無法成隊。測試工具現在回送完整格式 |
| 附近、隊伍、密語 | 接收端頻道 0、11、1 | 相同 | 繁中內容和發話者格式一致 |
| 無血盟角色查詢加入設定 | action 1、code 11 | 1.2 秒後無回覆 | **已重現差異**。Go 未註冊 241，嚴格驗收會失敗 |
| 施放技能 13 | 500 ms 共用冷卻，其他技能剩餘時間大於 0 | 相同 | 客戶端未提供本地冷卻表，讀取 PacketBox 243 |
| 施放技能 3 | 0.6 秒後可再次送出 | 相同 | 測試只證明 10 ms 技能的再次送出，未斷言兩次效果都套用 |
| 登入期間未處理的編號 | 250 一次 | 未觀察到 | 250 有多個子動作，必須取得子碼再判定影響。背包更新版號也曾分別為 3 與 2 |

另由 JDK 25 實際執行 Eddy JAR 的 `getContent()`，抽樣 18 組回覆。首次有 9 組不一致，修正技能頁碼、HP 為零的顯示、確認視窗序號和尾端補零後，**18 組逐位元組相同**。涵蓋效果、冷卻、學習與登入技能、速度、勇敢、天氣、HP／MP、重置點數、組隊與決鬥。這些樣本不涵蓋所有回覆，亦不代表技能數值和施放條件相同。

## 已確認會影響玩家的差異

| 項目 | 目前證據 | 驗收時要檢查的結果 |
|---|---|---|
| 道具身分 | 遷移後的 Eddy 以 600001、600002、600003、600100 表示自動練功機器人、背包整理券、主城傳送符、進階變身手冊。Go 使用同一批編號表示三種力量符石及潘朵拉神聖涼鞋 | 先核對背包、裝備、倉庫及交易紀錄並設計可回復的 ID 遷移。這次未重新指派這些編號 |
| 血盟及聯盟 | `C_PledgeExt.java` 有查詢、加入設定、申請、清單、審核、取消六個動作。Go 缺 241。另 `attr.go` 的聯盟同意 223 仍是空分支 | 分別用無盟角色、盟主、一般成員重跑六個動作，包含權限和重登保留 |
| 聊天與查詢 | Godot `Session380::say` 與 Eddy `C_Chat` 使用 13 傳聯合血盟訊息。Go `ChatAlliance` 是 15，收件範圍也不同。`/who` 查指定線上玩家時 Eddy 用全域聊天 type 8，Go `who.go` 用訊息 71/166 | 按玩家階級核對收件人、文字和欄位，另測拒收和黑名單 |
| 戰鬥與死亡 | Eddy `L1Attack.calcErEvasion` 抽 1 到 100，Go `scripts/core/tables.lua` 抽 1 到 3000。輸入 30 時，單次額外迴避判定分別為 30% 和 1%。觸發條件也有差異。Go `applyDeathExpPenalty` 扣經驗，未見相同的降級重算 | 按職業、距離、裝備和狀態比較命中分布及死亡跨級後的等級、HP、MP、AC、MR |
| 變身與 NPC | Eddy `C_NPCAction` 的 `polylv`、`advpoly` 專用選單及 NPC 範圍限制未在 Go 同一路徑完整對應。50 個變身模板的武器與防具限制不同 | 比較清單、使用條件、消耗、變身後裝備、跨地圖及遠距對話 |
| 釣魚與拾取 | Eddy `C_ItemUSe` 在地圖 5300／5301 用 41293、47103，初次等待 10 到 14 秒。Go `fishing.go` 使用 83001、83014、83024 等，`fishing_sys.go` 週期為 80 秒。自動分配、召喚獸歸屬和拾取範圍也須核對 | 測試魚餌、位置、成功失敗、組隊掉落及寵物最後一擊 |
| 角色與倍率 | Eddy 本機 .env 將萬能藥單項上限與次數設為 50／50，properties 為 35／5，Go `item_use.go` 固定 45／20。Go 生命與魔力封包上限固定 20 億 | 逐項測上限前、達到上限與超出上限，含改設定重啟 |
| 背包及存檔 | 兩邊都限制一秒一次重排。Eddy `L1PcInventory.applyClientOrder` 立即寫入，Go 在經濟操作存檔、自動存檔或離線時保存 | 正常重登通過，程式異常終止可能遺失最後排序。另需壓測多玩家同時存檔 |

### 覆蓋範圍與未驗證項目

- [封包入口逐項對照](EDDY_PACKET_AUDIT.md) 涵蓋 Eddy 90 個一位元組分派編號。Go 缺 173、185、241。Godot 型別宣告含共用指令樣板，與 Eddy 交集為 53 個，其中僅 241 沒有 Go 入口。入口註冊不驗證子動作或封包內容。155 的回覆路徑另待核對。
- [遷移後 18 張表](EDDY_MIGRATED_AUDIT.md) 與 [原始 SQL](EDDY_CONTENT_AUDIT.md) 分開記錄。遷移後 253 個技能中 239 個比對欄位全同，4 個只有名稱差異，10 個另有其他欄位差異。Eddy 的 10,115 組掉落鍵和 1,648 個傳送入口在所比欄位全同。另有 200 張地圖的傳送旗標不同、51 個防具和 3 個變身 ID 僅 Eddy 有。各表列有未比對欄位，資料差異不能直接換算為遊戲功能數。
- 未進行相同畫面下的鍵鼠、路徑、轉向、障礙、瞬移、攻速、施法動畫及介面回饋比對。仍需完整核對七職建角、技能全表、PvE、PvP、死亡重生、寵物、任務、商店、強化、交易、倉庫、血盟戰、攻城及長時間遊玩。舊版 [Java 功能盤點](JAVA_PARITY_AUDIT.md) 只作為待查索引。

## 參數與本次伺服器變更

[設定對照](EDDY_SETTING_AUDIT.md) 盤點六份 properties 的 199 個鍵名。此版支援明確轉接 89 個，包含 7 職 HP／MP 上限和等級 50 到 99 的經驗除數。其餘 110 個含執行環境、日誌、其他 Go 寫法及未實作的玩法設定。不能據此計算功能完成率。

| 來源 | 經驗倍率 | 金幣倍率 | 掉寶倍率 | 世界聊天等級 | Godot 四開關 |
|---|---:|---:|---:|---:|---|
| Eddy properties | 100 | 10 | 1 | 1 | 關 |
| Eddy properties 加本機 .env 的指定遊戲鍵 | 32767 | 100 | 2 | 30 | 關 |
| Go 原 server.toml | 1 | 1 | 1 | 1（程式預設） | 關 |
| 本次 Go 比對範本 | 100 | 10 | 1 | 1 | 開 |

上表的 .env 欄是檔案比對與 Go 讀入驗證，未查詢營運中的 JVM。若要讀取 Eddy 設定，可將 `server.godot.toml` 複製為私有設定，於檔頭指定 `eddy_dir` 和選用的 `eddy_env_file`，再以 `L1JGO_CONFIG` 指向該檔。相對路徑以 TOML 所在位置為準。載入次序為 TOML、指定 properties、指定 .env、最後四個進程環境變數 `L1J_GODOT_BUFF_ICON_PACKET`、`L1J_GODOT_ITEM_DESC_NO_GFX_FALLBACK`、`L1J_GODOT_SKILL_DELAY_PACKET`、`L1J_GODOT_SHOP_BLESS_PREFIX`。Eddy 檔案可把開關改回關閉。`godot.enabled` 控制 Go 的客戶端封包格式。轉接器僅處理列入清單的純量，不執行 shell 展開，不讀入 Java 的資料庫連線、帳密及監聽位址。修改後需重啟。

本批同時調整建角、成長上限、經驗與友好度、商店價格和稅額、技能冷卻、增益、聊天、交易取消及背包排序。商店村稅仍無動態村長調整。附近玩家搜尋減少配置，角色、物品、增益和存檔確認在同一筆 PostgreSQL 交易完成。資料庫遷移 042 增加背包排序欄位。背包、技能、書籤、地圖時間或增益讀取失敗，以及物品缺少模板時，阻止該角色進場，避免將不完整狀態存回。需先修復缺少的模板或資料再重新登入。這些共用邏輯也影響其他設定檔，沒有驗收其他客戶端。

## 1,000 人、300 人熱點診斷

使用本機 TCP testbot、真實地形、綁定 NPC 和獨立 PostgreSQL 15。負載程式模擬封包，沒有執行 1,000 個 Godot 畫面。每輪暖機 20 秒、量測 90 秒。延遲以毫秒計，p95 表示 95% 的成功樣本在該時間內完成。這是短測，正式每輪至少要暖機 300 秒和量測 1,200 秒，還有逐人與長時間驗收。

- 較早的 `godot-diag-world-1000-a6b4cee3357b` 登入 1,000 人，18 項資產核對通過，移動 p95／p99 為 108.0／164.4，沒有成功的近戰樣本。
- `godot-parity-world-1000-7d5c6dd0b91e` 移動為 59.0／89.3。交易 449 次成功，基本操作無斷線，但舊版離線核對器要求未鑑定物品的祝福值一律為 3。例如大盾牌物件 500000766 在 Godot 和資料庫都是 1，核對器仍判失敗。逐筆比對 32,204 件後發現舊規則誤判 85 件。現依測試伺服器實際設定決定預期值，兩種格式仍會拒絕錯誤值。
- 獨立的 `godot-trade-trade-4-2e5a6c4ff22c` 是四人不停交易的極端測試。完成 70 筆後有兩條連線達每秒 121 包，超過 120 包限制而被斷開，資產總數正確。保留此失敗紀錄和既有上限。它和千人混合情境的操作頻率不同。
- 各輪版本、隨機戰鬥、測試工具及機器負載不完全相同，不能以兩次短測的差額推算優化幅度。

### 最終短測 godot-check-world-1000-d52f41871c5c

1,000 人全部登入，沒有操作錯誤、逾時或斷線。結束後核對 1,000 名角色持有物，18 項資產檢查通過，重複物件、無效列、錯誤倉庫歸屬及未完成 WAL 都是零。測試工具判定 `capacity_pass=false`，共有 589 組玩家與操作組合超標。

| 操作 | 成功樣本 | p95 | p99 | 這次的判讀 |
|---|---:|---:|---:|---|
| 登入 | 1,000 | 880.2 | 989.9 | 低於 1,000／2,000 |
| 移動 | 68,779 | 57.5 | 89.1 | p95 高於 50 |
| 攻擊施法 | 13,450 | 66.8 | 93.0 | p95 高於 50 |
| 治療施法 | 75 | 64.0 | 99.3 | p95 高於 50 |
| 聊天 | 185 | 70.9 | 97.2 | p95 高於 50 |
| 組隊邀請 | 175 | 96.7 | 133.8 | 低於 200／500 |
| 交易流程 | 444 | 150.8 | 197.5 | 整段流程觀測值 |
| 交易最後確認 | 446 | 46.7 | 95.0 | 低於 200／500 |
| 倉庫存取循環 | 318 | 135.8 | 178.5 | 整段流程觀測值 |
| 近戰、傳送 | 各 0 | — | — | 缺樣本，無法判定 |

依 `bot.json` 量測起訖篩選 `loop.jsonl` 的 89 個每秒觀測點，共 448 次世界更新，平均 50.1 ms、最長 112.5 ms。NPC AI、可見範圍更新、持久化每次平均各 20.0、14.9、8.4 ms。輸入排程最長等候 110.6 ms。世界更新和輸入輪詢共用主迴圈，優先追查這些工作和同步存檔造成的等待。各計時區間可能互相包含，這些數字無法單獨證明某次操作的延遲原因。

執行檔 SHA-256 取自該輪 `run.json`。

| 程式 | SHA-256 |
|---|---|
| l1jgo | `91B58D52CAA3757983EDDA519B5C35C2D47369BDBDBE78E138CC2AB74AF22DAE` |
| testbot | `FA052109F8F0B8587CC66F6AA93C5636DA7071D09B687AF59824648E933BBC9C` |
| loadfixture | `F30767E3125926F0005BCF97190A21A5EC164A59D77F5E41740EFE7838B1D092` |

## 重現檢查

在本專案的獨立工作樹使用 PowerShell 7、Go、Python 3.11 與 PyYAML、Docker、JDK 25 和現有 Godot editor DLL。兩個連線腳本都使用新建的本機測試資料庫和一次性帳號，結束後清除容器。Eddy 腳本直接執行指定目錄的 JAR 及 SQL，只能使用可信的參照專案。原始設定檔不需修改。

```powershell
python -B tools/audit_eddy.py --eddy E:/L1JTW-Eddy --godot E:/L1J-godot-client
python -B tools/audit_eddy_content.py
python -B tools/audit_eddy_migrated.py
$env:L1J_EDDY_JAR = 'E:\L1JTW-Eddy\L1JServer.jar'
$env:L1JGO_TEST_EDDY_ROOT = 'E:\L1JTW-Eddy'
go build ./...
go vet ./...
go test -count=1 -timeout 6m ./...
./scripts/test_world_fixture.ps1 -Suite login
./scripts/test_world_fixture.ps1 -Suite persistence
./scripts/test_java_house_tax.ps1
New-Item -ItemType Directory -Force -Path bin | Out-Null
go build -o bin/ ./cmd/l1jgo ./cmd/testbot ./cmd/loadfixture
python -B tools/probe_eddy.py --eddy E:/L1JTW-Eddy --godot E:/L1J-godot-client/godot
./scripts/testbot_load.ps1 -ServerExe ./bin/l1jgo.exe -Clients 2 -Slots 8 -Scenario move -GodotProject E:/L1J-godot-client/godot -Label godot -StrictGodot
./scripts/testbot_load.ps1 -ServerExe ./bin/l1jgo.exe -Scenario world -WorldLayout hotspot -Clients 1000 -Slots 32 -WorldTerrain -BindWorldNpcs -WarmupSeconds 20 -DurationSeconds 90 -MaxEvents 100000 -Label godot-check -GodotProfile
```

`-StrictGodot` 會在所有操作跑完後對觀察到的差異回傳失敗。省略該參數可收集診斷，仍會留下 `GODOT_DIFF` 和 `run.json` 中的 `godot_differences`。Godot 腳本若跳過必要項目也視為失敗。千人短測處於容量不足或樣本不夠時會回傳失敗。完整容量標準與更長的驗證步驟見 [千人容量交接](PHASE1_1000_CAPACITY_HANDOFF.md)。
