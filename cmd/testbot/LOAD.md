# testbot 負載模式

`cmd/testbot -load` 以多個無頭客戶端對**隔離測試環境**施壓，量測移動、交易、倉庫的
延遲與吞吐，並以伺服器回應封包驗證每一步成功，最後做資產守恆核對。
既有功能測試模式（不帶 `-load`）維持不變。

## 旗標

| 旗標 | 預設 | 說明 |
| --- | --- | --- |
| `-load` | false | 啟用負載模式 |
| `-addr` | localhost:7001 | 預設只允許 loopback，遠端需 `-allow-remote` |
| `-clients` | 2 | 連線數，必須為偶數（兩兩成對） |
| `-duration` | 30s | 量測時間 |
| `-warmup` | 5s | 暖身：不留延遲樣本，但錯誤／逾時仍統計，成功次數計入資產核對 |
| `-scenario` | mixed | move / trade / warehouse / mixed（mixed 至少 6 連線） |
| `-account-prefix` | loadbot | 帳號為 `prefix%03d` |
| `-account-start` | 0 | 起始編號 |
| `-password` | — | 未給時讀環境變數 `L1JGO_BOT_PASSWORD` |
| `-json` | — | 報告輸出路徑 |
| `-op-timeout` | 5s | 單一操作等待伺服器封包逾時 |
| `-move-interval` | 200ms | 同一玩家兩步最小間隔（避免 120 PPS 踢線），寫入報告 |
| `-trade-gold` / `-trade-item` / `-trade-count` | 1000 / 40010 / 5 | 每次交易雙方互給 |
| `-wh-item` / `-wh-count` / `-wh-fee` | 40010 / 5 / 30 | 倉庫每次存領數量與領出手續費 |
| `-warehouse-npc-gfx` / `-warehouse-npc-id` | 10669 / 0 | 以最近的該 gfx 物件為倉庫 NPC，或直接指定 objectID |
| `-data-dir` | data/yaml | 物品表（封包不含 itemID，需以名稱對應） |
| `-max-events` / `-max-samples` | 200 / 20000 | 事件與延遲樣本保留上限 |

## Fixture 約定

- 帳號 `prefix%03d`（從 `-account-start` 起）、每帳號一個角色，`access_level=0`、`warehouse_password=0`、`online=false`。
- 角色 level ≥ 5、非精靈（class_type ≠ 2），STR/CON 足以負重。
- pair p = i/2：A=(32020+(p%16)×12, 32020+(p/16)×12) heading 2，B=A+(1,0) heading 6（面對面，map 4）。
- 每對在 A+(0,2) 有倉庫 NPC 60001（impl L1Dwarf，gfx 10669）。
- 每角色：金幣 40308 ×1,000,000、治癒藥水 40010 ×100、匕首 item 1 ×30。
- 地圖可通行、無其他 spawn。

## 情境與完成判定

- **move**：A 往西再往東、B 往東再往西各一格。只有**對方收到 S_MOVE_OBJECT 且 objectID 為移動者**才算成功；移動者若收到自身 S_PUT_OBJECT 回彈視為被拒。
- **trade**：同一對串行、不同對並行。發起 → 對方收到 S_Message_YN(252) → 回覆 C_Attr → 雙方 S_Trade → 各加入金幣與藥水（等雙方各自的 panel 0/1 清單）→ 雙方確認 → 雙方收到 S_TradeStatus=0 → 背包金幣／藥水回到交易前數值。
- **warehouse**：每個 client 獨立。存入（等該 objID 的數量更新或移除）→ 重新 `retrieve` 取清單 → 領出 → 背包藥水回到原值且金幣扣手續費。`warehouse_deposit`、`warehouse_withdraw`、`warehouse_cycle` 分別統計。
- **mixed**：pair p%3 → move / trade / warehouse。

## 報告

JSON 欄位：`started_at`、`workload_started_at`（登入完成、warmup 開始）、`measured_started_at`（量測窗口開始，RFC3339Nano）、
`ops.<name>`（attempts/success/errors/timeouts、latency p50/p95/p99/max/mean、elapsed_s、throughput_per_s、warmup 計數）、
`totals.total_warehouse_withdrawals` 等（含 warmup 成功數，供 fee 核對）、`assets.item_<id>`（start/end/expected/ok，藥水含倉庫持有）、
`events`（上限 200）、`disconnects`、`packet_buffer_overflows`、`move_interval_ms`、`ok`、`failure`。

`ok` 嚴格判定：任何操作錯誤或逾時（含 warmup）、資產不符、斷線、結束時倉庫讀取失敗、收包緩衝溢出皆為失敗。
程序結束碼：0 通過；1 登入或設定失敗；2 登入成功但驗證失敗；3 JSON 寫入失敗。

## 範例

```
set L1JGO_BOT_PASSWORD=...
go run ./cmd/testbot -load -clients 32 -scenario mixed -warmup 10s -duration 60s -json out/load.json
```

## world 情境（第一階段混合負載）

`-load -scenario world -world-manifest <manifest.json>`：依 manifest 登入全部 actor，六種角色
（pve／move／npc／trade／warehouse／social）各自以**獨立理想時間軸**排程，所有操作以伺服器封包為成功證據。
舊 move／trade／warehouse／mixed 情境不受影響。`-world-manifest-example` 可輸出 schema v1 範例。

- manifest 欄位與預設值見 `world_manifest.go`（`exampleWorldManifest`）。actor 的 `observer_index` 負責收移動／施法／聊天廣播；
  trade／social 需 `partner_index`；npc／warehouse 需 `shop_npc`／`warehouse_npc`；move 可用 `bookmark_out`／`bookmark_home` 做書籤傳送。
- 每連線單一 dispatcher goroutine 收包：先更新狀態、再分發給所有 `expect` 的等待者，observer 與 actor 不競爭讀取。
- `-world-map-root <runtime 根目錄>`（含 `data/yaml/map_list.yaml` 與 `map/`）：PvE 施法前以伺服器同一套地形資料做靜態 LOS 預檢
  （`HasLineOfSight`），無視線不送施法改走位；追怪步只選 `IsPassable` 且步後仍在確認移動的 observer 目前位置 14 格內的朝向，並優先有視線的格；
  目標可達性同樣以 observer 錨定（observer 14 格＋攻擊距離），不可達的怪不選、不避開，無可達目標時記 `no_reachable_target` 的 idle；
  本格已回彈的朝向不盲目重送，對同一目標連續 3 次回彈／無合法步即避開 20 秒。預檢擋下的動作不送請求、不計 attempt／success，
  分別記 `los_preflight_blocked`／`step_preflight_blocked`（另列暖機數）。伺服器仍拒絕的施法照舊計 rejected 並留 `rejected_detail`
  （座標＋本地 LOS）。有給 root 但 manifest 用到的任何地圖缺 yaml 或 tile 檔、出生點不在 tile 範圍 → 啟動即失敗（不靜默退回）。
  未給 root 時由伺服器裁決（原行為），但 observer 範圍與回彈遮罩規則仍生效。
- social 送出前合法檢查：chat 需同圖、存活、連線中且 ≤15 格的真實旁觀者（固定 observer 或其他同圖 bot），party 只認固定 partner
  且須同圖、存活、連線中、≤7 格（伺服器 952 規則）；不成立就 pre-send idle（記 `social_preflight_blocked`、事件 `no_observer`／`partner_unavailable`），
  cycle 照常推進；送出後的錯誤仍照原規則計。交易同理：C_ASK_XCHG 不帶目標，伺服器 `findFaceToFace` 依 AOI 順序取 init 面前格第一個
  朝向相反的玩家（與 Java 相同，不改伺服器），partner 格若疊著另一個 bot（以 init 視野中其他 bot 的 charID 為證據）邀請可能送到第三者；
  送出前就 pre-send idle（事件 `partner_tile_shared`，同計 `social_preflight_blocked`），不送封包。非 bot 玩家或視野未同步的疊格無法事前判定，
  送出後的 YN 逾時仍是真逾時，`tradeAskDiag` 列出實際 recipient 與兩格物件。
- PvE 找不到目標：沒有可用 observer 且已離開出生點 → 走既有 noObserver 排入回家恢復（槽位仍計 idle，事件 `resync`）；
  有 observer 但連續 30 秒找不到可達目標 → 每滿 30 秒評估一次：已離家（地圖或座標 ≠ 出生點）就排入同一個回家恢復（事件 `resync`，
  本槽仍 idle，回家由 lifecycle 以真實卷軸封包與權威 PutObject 落點完成，只以 30 秒間隔限速、無次數上限，上次回家失敗也會在下一次滿 30 秒重排）；
  另留每 actor 最多 3 筆 `long_idle` 診斷（observer／自身位置、可見不可達活怪數），兩者獨立；不巡邏、不改目標選擇。
  （formal6-spread-1000 的 load028/029 離家 22 格、可見怪 0、observer 正常，舊規則只在無 observer 時回家，兩人整場 idle。）
- 絕對截止：teleport（S_MapID＋自身 PutObject 兩段）、potion、equip、heal 三證據、cast 受理階段與動作階段都以「送出前建立」的同一截止等待，
  階段切換不延長；等待中每 50ms（heal 20ms）核對自身死亡，截止前觀測到才是 interrupted；持 stateMu 讀取（isDead／vitals）返回後再核對截止，
  跨過截止後才成立的死亡或證據一律維持 timeout／失敗（舊 potion／equip 在逾時後以 isDead 翻案、舊 teleport 完全不監看死亡、
  舊 heal 計時自呼叫起且鎖內跨截止可回成功，皆已修正）。cast 受理階段的逾時診斷附有界 MP 序列與送出時／截止時 target 診斷及封包軌跡；
  目標在扣 MP 前消失不改分類。歷史 timeout 不回改。
- 施法節奏：伺服器全域施法冷卻 `PlayerInfo.SkillDelayUntil` 自處理時間起算、攻擊與治療共用（`handler/skill.go` 與 `system/skill.go` processSkill
  在冷卻內靜默丟棄，不回封包；skill_list.yaml 技能 10 reuse_delay=0 → skill.go 以 1000ms 代入，技能 1 reuse_delay=10）。manifest
  `pace.cast_reuse_attack_ms`／`cast_reuse_heal_ms`（預設 1000／10）。bot 下一次施法 not-before = max(上次送出＋`cast_interval_ms`,
  上次受理（MP 下降）＋該技能冷卻＋1ms)；受理即記 ack（含受理後目標失效），未受理／逾時不記；正常回覆時 1.5s 送出間隔主導、不降速，
  只有上一次受理因伺服器停頓晚到才補足。這是可獨立重現的排程風險（受理階段逾時診斷附上一筆受理摘要），不宣稱為任何歷史逾時的已證根因。
- 喝水節奏：伺服器治癒藥水有使用延遲（`pace.potion_delay_ms`，預設 500，對應 etcitem 40010 delay_time；`handler/item.go` hasItemDelay 在
  UseConsumable 前靜默 return，自伺服器處理時間起算）。bot 的下一瓶 not-before = max(上次送出＋`potion_interval_ms`, 上次成功證據＋delay＋1ms)；
  正常回覆時 1s 送出間隔主導、不降速；只有上一瓶因伺服器停頓延後處理（formal5-spread100 的 7 筆 potion 逾時：前一瓶 2 秒後才被處理，
  下一瓶立刻送出撞進冷卻）時才補足。ack 只在成功證據到達時記錄；操作延遲與既有逾時照實報，不回改。
- 等待中的狀態證據（不延長 5 秒、不以「MP 已扣」或「事後找不到目標」當成功或中立）：移動等待每 50ms 核對，自身死亡 → interrupted，
  旁觀者死亡／換圖／離開 15 格／斷線 → `observer_lost`（座標標為不可信並回家同步；與 interrupted 合併受 1% 門檻）；旁觀者仍合格而廣播沒來才是真逾時。
  攻擊／施法等待：自身死亡 → interrupted；目標 S_ACTION 8／屍體姿態或 S_REMOVE_OBJECT／換圖消失 → `target_lost`（伺服器對這些情況在扣 MP 後靜默返回）；
  其餘保留真逾時，錯誤附送出／截止時目標存在／死亡／座標／距離、caster 狀態與等待期間提及目標的封包軌跡（最多 8 筆）。
- 逾時診斷（不改判、不延長 5 秒）：trade 等 YN 逾時附上 init 收到的伺服器回覆、resp 收到的他人邀請、
  掃各 client 的 4 筆交易邀請小環找出本次 ASK 後實際收到 init 邀請的 recipient、雙方對彼此格子的物件觀測與座標／朝向／死亡／連線；
  chat 逾時附上 sender 是否收到自己的 S_SAY echo（伺服器對一般聊天會回送本人）與等待起始／逾時時雙方狀態。
- 自丟自撿：丟出後只接受「自己該 stack 扣 1 的 S_CHANGE_ITEM_USE 之後、緊接出現在腳下」的同名地面物（伺服器同一 handler 內
  依序送扣除→地面物，連線 FIFO），同格兩人同時丟同名物不會撿到對方的；逾時診斷標明是否已收到自身扣除證據。
- NPC 解析：manifest 的 NPC 可選 `object_id`（runner 以 fixture spawn_id 綁定後寫入 bound manifest）；>0 時解析與送出前驗證只認該 objectID，
  且仍須同圖、可見、gfx 相同、觀測座標等於 manifest 座標、距離 ≤5，任何不符即失敗／`npc_stale`，不退回同 gfx 其他 ID。
  省略（0）時：商人／倉庫 NPC 以 manifest 的 gfx＋精確座標在視野中解析（不再取「最近同 gfx」）；補給送 buy 前以即時狀態驗證快取 objectID
  （同圖、仍可見、gfx 相同、觀測座標等於 manifest 座標、對物件觀測座標 X／Y 各 ≤ 5，即伺服器 `HandleNpcAction` 規則），失效就重新解析並記 `npc_stale`，
  不對過期 objID 送出。精確座標是 fixture 的靜態契約：伺服器 `FindNpcSpawnPoint` 會在生成格被同批先生成的怪占用時把 NPC 改放到 1..3 格內
  （1000 熱點以原 spawn 順序模擬有 12 個服務 NPC 移位，static-first 為 0），這由 fixture 先生成服務 NPC、後生成怪解決；bot 端不以同 gfx 或距離猜測模板。
- 登入 backlog：登入期 backlog 上限 512，熱點登入時其他 bot 的廣播會把 enterworld 最早的封包（S_WORLD、S_OwnCharStatus、0x42 裝備欄）擠出；
  被淘汰的封包先經 `trackLoginState` 保住地圖／HP／MP／裝備狀態，淘汰總數記 `login_backlog_evicted`。否則該 actor 地圖為 0（找不到旁觀者）、
  裝備欄缺件（資產核對 equipped mismatch）。
- 排程：`scheduled_at` 時間軸獨立於操作完成時間；前一操作過長時略過槽位而不追趕，報告 `schedule.<role>` 的 offered／achieved／missed／idle 與 `lag.<op>`。
- 節奏：移動 ≥ 200ms、近戰 ≥ 1300ms、施法 ≥ 1500ms、藥水 ≥ 1000ms，每連線 ≤ 20 pps（`pace`）。MP 不足記 `resource` 事件並改近戰 30 秒。
- 資產：所有背包變動（含 warmup、掉落、消耗、商店、手續費）寫入 `<json>.events.ndjson`，報告含 `asset_aggregates`、`asset_checks`、每位 actor 的 `holdings`（背包與倉庫）。
  商店購買以列表價＋戰爭稅 15%＋`npcs[].castle_tax_rate` 核對。PvE 背包超過起始格數＋`loot_cleanup_slack` 時以 C_DESTROY_ITEM 清理超出起始數量的掉落物。
  購買／補給的精確核對以「基準餘額＋同一鎖下的資產事件序號」判界：只有提交序號大於基準、且已由 msg 143／813 證實的掉落增額才計入預期值；
  已含在基準裡的掉落（即使時間戳與快照相同）不重算，證據晚到的增額仍歸屬其原提交序號。不以時間戳判界（同一 tick 會重複計入或漏計）。
- 判定：`ok` 只代表無錯誤／逾時／斷線／溢出／資產不符；`capacity_status` 另要求必要操作 ≥ 20 個量測樣本、SLO（p95/p99）全數達標、
  無資源耗盡、略過 ≤ 5%、閒置 ≤ 25%、每位 actor 活躍，且 warmup ≥ 5 分、量測 ≥ 20 分；不足者為 `incomplete`，不得宣稱通過。
  `uncovered` 列出未設定或無樣本的操作（例如 `shop_sell` 未設定、無傷攻擊佔多數）。

```
go run ./cmd/testbot -load -scenario world -world-manifest bin/world-100.json -warmup 5m -duration 20m -json out/world-100.json
```

攻擊施法的成功證據為 MP 扣除與 S_ATTACK action 18 的 caster／target 同時符合自身及本次目標。MP 扣除以「有序下降」判定：每個 S_MANA_POINT
與前一個觀測值比較，向下跳變才算扣魔；伺服器對自然回魔也送 S_MANA_POINT，且全服回魔在同一 tick（`regen.go` tickCount%80，每 16 秒）成批送出，
若回魔落在送出前快照與伺服器扣魔之間（客戶端看到 before+N、before+N−M），舊的「低於送出前快照」判法會永遠不受理而假逾時。
MP 下降不能替代動作證據；第一階段逾時診斷附有界 MP 序列（送出前快照與每個 S_MANA_POINT 的值／相對毫秒）。治療共用同一規則。目標 S_EFFECT 不含 caster，不能單獨作為完成證據；此 world fixture 使用技能 10（寒冷戰慄）的單目標主攻擊封包。
