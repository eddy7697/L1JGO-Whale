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
