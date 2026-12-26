# Java 功能同步盤點（L1JTW-Eddy → L1JGO-Whale）

2026-12-13 的 Godot 雙端連線、封包、參數及遷移資料比對請看 [Godot 驗收紀錄](EDDY_GODOT.md)。

本文件是 Go 版與 Java 權威版（`E:/L1JTW-Eddy`，`l1j.server.server` 套件）的功能對照總表，供多人共工時認領與追蹤。

- 初版盤點日期：2026-10-13。方式為唯讀交叉閱讀兩邊原始碼與資料；後續實作依各列與修訂紀錄追蹤。最近一次現況校正為 2026-10-16（基準 `master ecd5594`），未實機驗證。
- 對照基準：Java 版行為即權威。Go 端刻意偏離的地方也列為差異，需要保留時請在「備註」寫明原因。
- 範圍排除（使用者決定）：**商城點數**（`custompoint/`、`.cpadd` `.cpquery` `.cpshopreload`、`S_CustomPointShopSellList`）不搬移；**自動練功機器人**（`AutoLvBot*`、`S_AutoSellList`、`S_MonsterExcludeList`、`S_SkillSelectList`）日後再處理。
- Go 檔案路徑均相對於 `internal/`（明列 `docs/`、`scripts/`、`data/yaml/` 者除外），行號為各列最近盤點當日，可能隨後續程式變更移動。

## 如何更新本表

1. 認領項目時，把「狀態」改為 `進行中` 並在「備註」填分支名稱（`codex/<任務>`）。
2. 完成並合併回 `master` 後，備註改為提交 SHA，狀態依下列規則擇一：
   - 行為可由單元／整合測試完整確認者，改為 `完成`。
   - 行為涉及客戶端顯示、封包 opcode、介面互動等需實機確認者，改為 `待驗證`，並在第八節「實機待驗證清單」補一行。
3. 實機驗證通過後，把第一至三節的狀態改為 `完成`，第八節該列的「結果」填通過日期；失敗則依「失敗時備案」修正，修正後重新驗證。
4. 確認 Go 行為刻意不同且要保留時，改為 `保留差異` 並寫原因。
5. 發現表上錯誤（例如其實已實作），直接修正並在最下方「修訂紀錄」補一行。

狀態值：`待辦`、`進行中`、`待驗證`、`完成`、`保留差異`、`低優先`。

### 對齊階段的實作原則

- **先實作，後實機驗證。** 需要客戶端確認的項目不因缺乏實機環境而停在 `待辦`；依 Java 行為實作、通過自動化測試並合併後標 `待驗證`，實機驗證集中另排。
- **有多個協定選項時，先依 Java 選一個預設，並在第八節記錄備案。** 例如 opcode 數值有疑義時，採 Java 值實作，備案寫明若客戶端拒絕時改用的替代值或原 Go 做法，實測失敗只需切換，不必重新設計。
- **影響客戶端相容性的項目標為高風險。** 封包 opcode 或格式猜錯可能導致客戶端斷線，這類項目在第八節「風險」欄標 `高`，實測時單獨執行，不與其他項目的結果混在一起。
- **行為取捨不屬於實機驗證。** 像武器衝裝率（1-10）、PK 扣業（1-21）這類「是否保留 Go 行為」的決策，需由使用者先拍板，再進入實作；不得以 `待驗證` 代替決策。

## 總覽

### 現況（2026-10-16，依本表編號逐列計數）

| 節 | 完成 | 待驗證 | 待辦 | 低優先 | 保留差異 | 說明 |
|---|---|---|---|---|---|---|
| 一、現有功能缺陷（1-1～1-27） | 11 | 16 | 0 | 0 | 0 | 各列主要範圍已實作；16 項等客戶端實測，備註中的剩餘差異與決策仍保留 |
| 二、整套系統（2-1～2-24） | 0 | 3 | 19 | 2 | 0 | 待驗證：2-1、2-5、2-7 |
| 三、部分實作（封包／指令／其他） | 0 | 0 | 27 | 6 | 1 | 列與第二節系統多有重疊（例如 C_Result type 12 即 2-11、村莊稅即 2-6），不可與第二節加總 |
| 五、內容資料 | 1 | 1 | 9 | 0 | 0 | 完成：料理配方；待驗證：生怪（1-19） |
| 六、設定鍵 | — | — | 逐鍵比對 | — | — | 不給未核實總數，見第六節 |

待驗證 19 項對應獨立清單 V-1～V-22；至 2026-10-16 尚無任何 V 項目有實機通過紀錄。V-7（登入器）與 V-22（經濟防複製）不對應 audit 編號。

### 2026-10-13 初版粗估（歷史紀錄，未重算）

初版以唯讀交叉閱讀估算：客戶端封包 `C_*` 88 個（完整 50／部分 23／缺少 4，另 6 個 Java 未接線、3 個 opcode > 255 不會觸發）；GM 指令 59 個（完整 55／部分 4）；伺服器封包 `S_*` 173 個（部分約 10／缺少約 12）；世界模型與計時器約 100 項（完整約 56／部分約 25／缺少約 19）；資料表 76 張 SQL。這些數字是當日估計值，之後各批實作並未逐一回填，僅供回顧，現況以上表與各節編號為準。

---

## 一、現有功能的缺陷（最高優先：會卡玩法或行為錯誤）

| # | 項目 | Java 行為 | Go 現況 | 狀態 | 備註 |
|---|---|---|---|---|---|
| 1-1 | 攻城守護塔不重生 | `L1WarSpawn.SpawnTower` 於攻城結束與奪城後刪除舊塔並重生（亞丁含 4 座子塔） | 已補 `CastleSystem.SpawnTower`：攻城結束與王冠奪城時刪除戰爭區內所有守護塔（含屍體）後重生；亞丁生成 81189 與 81190-81193。順帶把亞丁主塔的可攻擊條件由「4 座子塔全毀」改為 Java 的「至少 3 座」 | 待驗證 | 2026-10-14 合併，單元測試涵蓋肯特／亞丁；客戶端顯示見第八節 V-1。奪城後重生由 `HandleCrownClick` 呼叫 `SpawnTower`（`castle_sys.go:788`），原第三節「王冠奪城」重複列已併入本項 |
| 1-2 | 攻城排程在啟動時停住 | `WarTimeController.checkWarTime`：結束時間已過且不在戰爭中 → 下次攻城 = 現在 + WarInterval | `TickWar` 新增過期分支，推到 `now + WarInterval` 並寫回 DB；結束時間以 WarTime 推算 | 完成 | Java 此分支把結束時間設成與開始相同（實際永遠開不了戰），Go 不照抄。Java 的 `WarUpdate` 在推進時同時重設稅率 10%／寶庫歸零，Go 只推進時間，是否照抄需使用者拍板 |
| 1-3 | 攻城間隔 | `WarInterval` 預設 4 天、`WarTime` 預設 2 小時 | 新增 `[gameplay] war_interval`（預設 `"96h"`）與 `war_time`（預設 `"2h"`），零值回退 Java 預設 | 完成 | Go 設定以 Duration 字串表示，`4d` 須寫成 `96h` |
| 1-4 | 攻城結束清理 | 刪王冠、守護塔並重生塔；開戰與奪城趕人用 `getGetBackLoc` 隨機回城點且排除 GM | 攻城結束刪除戰爭區王冠與塔後重生；`castles.yaml` 新增各城 `getback` 清單（抄自 `L1TownLocation` GETBACK_LOC_*，狄亞得用 Java 固定 3 點），趕人隨機取一、heading 5、`IsGM()` 者不趕 | 待驗證 | 2026-10-14 合併；回城點見第八節 V-2 |
| 1-5 | 模擬戰自動休戰 | 240 分鐘後自動結束 | 新增 `ActiveWar.EndTime` 與 `SimWarTickSystem`；`[gameplay] sim_war_time` 預設 `"240m"`，嚴格超過期限的第一個 tick 自動休戰，不影響攻城戰 | 完成 | `2000759`；可替換時鐘測試確認 240 分鐘邊界、僅結束一次及攻城隔離；客戶端通知併入 V-10 |
| 1-6 | 血盟戰同意流程 | 宣戰／投降／休戰需對方盟主 `S_Message_YN` 217/221/222 同意；檢查 Lv ≤ 15（232）、戰區內（477）、已在戰爭中（234/236） | 已接 217/221/222 同意流程與 Java 檢查順序；專用 pending 綁雙方角色／連線／血盟／盟主資格、訊息類型及原模擬戰，拒絕過期、重複與錯類型回應；攻城仍直接生效 | 待驗證 | `2000759`、`0b7cb61`、`81ef17f`；38 個戰爭測試通過，見獨立清單 V-10。保留 Go 攻城單一攻方投降只移除該攻方的既有語意；共同攻方互送模擬戰投降／休戰不得影響攻城戰 |
| 1-7 | 寵物指定攻擊目標 | `C_SelectTarget`（opcode 223）回傳目標 | 已註冊／解碼 223，寵物所有權與攻擊／警戒模式檢查後，指定怪物、玩家、他人寵物或召喚物；AI 逐次重驗地圖／ShowID／安區與目標狀態；`S_SelectTarget` 改 Java opcode 54 + D + 三個 C(0) | 待驗證 | `6dd2163`；封包、四類目標、保護／反射／死亡與比賽回歸通過；見獨立清單 V-11。保留既有簡化戰鬥數值；非怪物 NPC、食物、全域 NonPvP 與召喚物反擊寵物仍未擴張 |
| 1-8 | 屬性強化卷軸 | 41429-41432 走 `scrollOfEnchantWeaponAttr` | 已接獨立路由、合法目標／封印／上限檢查、預設 10% 成功率、異屬性重設為 1 級、訊息／消耗／名稱／保存；屬性傷害接入近戰及弓的 NPC／PvP 計算 | 待驗證 | `0a79f88`、`d98c3c9`；四卷軸實際 C_USE_ITEM、機率邊界與傷害公式回歸、PostgreSQL 保存通過；見 V-13 |
| 1-9 | 象牙塔與飾品卷軸 | 49311/49312 象牙塔卷軸、49148 飾品卷軸各有獨立流程 | 已接象牙塔白名單／安全值與飾品 grade／門檻／+6 獎勵／失敗消失；裝備即時重算、識別 MR／grade／四抗，migration 040 保存 10 個飾品加成欄位，含倉庫與登入 | 待驗證 | `0a79f88`、`9cacece`、`d98c3c9`；路由、成功／失敗、裝備、轉移與 PostgreSQL 往返通過；見 V-14。沿用一般衝裝公式；無 Java 衝裝歷史表，僅 log；Java 有而 Go 缺的物品未新增 |
| 1-10 | 武器衝裝成功率 | `(100+3C)/3`，+9 以上 `/6`；排除象牙塔裝備、試煉之劍、幻象武器 40128 | `scripts/item/enchant.lua` 改回 Java 固定值 `(100+3C)/3`、+9 以上 `/6`；`weapon_chance`／`armor_chance` 預設改為 0.10 對應 Eddy `rates.properties` 的 10 | 完成 | 2026-10-14 使用者拍板對齊；`scripting/enchant_rate_test.go` |
| 1-11 | 致盲藥水封包 | `S_CurseBlind`（op 47 + writeH） | 致盲藥水改走 `handler.SendCurseBlind`（op 47 + H type=1），與技能版共用 `BuildCurseBlind` | 待驗證 | 2026-10-14 合併；見第八節 V-4 |
| 1-12 | 伊娃的祝福（水底呼吸）圖示 | `S_SkillIconBlessOfEva`（op 126：D objectId + H time） | 新增 `S_OPCODE_BLESSOFEVA = 126` 與 `BuildSkillIconBlessOfEva`，水底呼吸藥水改送 op 126 | 待驗證 | 2026-10-14 合併；見第八節 V-5 |
| 1-13 | 等級上限道具提示 | `MSG_LEVEL_OVER`（PacketBox 12：C 0 + C level） | `checkLevelRestriction` 超過 `max_level` 時改送 `BuildPacketBoxLevelOver(max)`；低於下限仍送 318 | 待驗證 | 2026-10-14 合併；Java 註明 level 0-49 以外客戶端不顯示；見第八節 V-6 |
| 1-14 | 旅館房門傳送 | `Dungeon` 傳送前 `checkInnKey`，分房間／會議室 | 七處旅館步行／入口封包／NPC 動作共用有效鑰匙及當前租約檢查，依鑰匙選房間／會議室；租房 ShowID 隔離、離開還原，14 張室內地圖重登回門外 | 待驗證 | `e898505`、`d98c3c9`；三入口×七旅館×房型、失效鑰匙／距離／隔離／隨從／重登位置及 PostgreSQL 租約回歸通過；見 V-15。亞丁／海賊島不在 Java 七入口及這組重登資料內，未擴充其地圖規則 |
| 1-15 | 高等級經驗懲罰 | `ExpTable.getPenaltyRate`（50 級以上） | 新增 `ExpPenaltyRateLikeJava`（`system/calc_stat.go`）：50 級起依 Java `Lv50Exp`…`Lv99Exp` 預設除數表折減，`[rates] high_level_exp_divisors` 可覆寫；在 `awardNpcExpLikeJava` 與伺服器倍率、料理／藥水加成一同套用 | 完成 | 單元測試 `TestExpPenaltyRateLikeJava`、`TestHighLevelExpPenaltyLikeJava` |
| 1-16 | 組隊經驗分配 | `CalcExp` 隊伍加成與分配；善惡依仇恨分配 | 新增 `distributeNpcExpLikeJava`（`system/calc_exp.go`）：非隊員依仇恨領走；隊伍份額乘王族隊長 5.9%、每位可見隊員 4% 後依等級平方分給 killer 與可見隊員；善惡依玩家本人仇恨比例分配；寵物／召喚獸仇恨另記於 `NpcInfo.CompanionHate`（`AddCompanionHate`），寵物依自身仇恨份額取得經驗（乘 `exp_rate` 與 Go 額外的 `pet_exp_rate`），召喚獸份額依 Java 不發放；移除寵物擊殺時重複的整份經驗 | 完成 | 單元測試 `TestNpcExpSplitsByHateAndLawfulLikeJava`、`TestPartyExpDistributionLikeJava`、`TestPetAndSummonHateSharesLikeJava`。Go 的 `knownsObject` 以 `GetNearbyPlayersInShow` 近似 |
| 1-17 | 屬性衍生公式 | `CalcStat.calcAc`（DEX/等級 → AC）、`calcStatMr`（WIS → MR） | 新增 `CalcAcLikeJava`、`CalcStatMrLikeJava`、`CalcBaseMrLikeJava`（職業值 + 精神 + 等級/2）與 `ResetBaseAC`／`ResetBaseMR`（`system/calc_stat.go`，以 `PlayerInfo.BaseAC`／`BaseMR` 差值疊加）；進入世界、升級、GM `.level`、洗點、51 級配點、萬能藥、裝備與 buff 改變精神時重算，MR 改變時送 `S_SPMR` | 待驗證 | 第八節 V-8。公式由 `TestCalcAcLikeJava` 等測試鎖定；客戶端顯示與戰鬥平衡需實機確認 |
| 1-18 | 掉落倍率 | 乘全域倍率 × 地圖 `drop_rate`；`drop_item` 表單品倍率 | `GiveDrops` 機率改為 chance × `drop_rate` × 地圖 `drop_rate` × 單品 `drop_rate`，數量 min/max 乘單品 `drop_amount`；新增 `data/yaml/drop_item.yaml`（自 Java `drop_item` 轉出 76 筆，目前皆 1）與 `data.DropItemTable`，`sqlconv dropitem` 可重轉 | 完成 | 單元測試 `TestJavaGiveDropsAppliesMapAndItemRates`。保留差異：Java 查無地圖回 0，Go `map_list.yaml` 仍有缺漏地圖故查無時視為 1；`MonsterAmount` 屬生怪數量不在本項 |
| 1-19 | 生怪資料不一致 | `spawnlist`／`spawnlist_npc` | 已依現行 Java DB 重建 6,744 筆 mob＋2,349 筆 npc，原始 ID／欄位逐列比對；青蛙為 46 個啟用點／95 隻。另以 extra 保留 54 筆 Go 專屬內容及副本入口 | 待驗證 | `5d24cc7`；重匯工具、快照／入口／GM 查詢測試通過，見 V-19 與 `JAVA_SPAWN_HANDOFF.md`。更正原 93 筆為 88 筆原始／46 啟用；2-5 排程已於第五批補上，extra 屬保留差異 |
| 1-20 | 料理製作 | 24 道、Lv1–3；五本書提供選單 index 0–4，無另設書本等級限制；營火 gfx 5943（1160）；90/5/5 普通／特級／失敗 | 已接 C_USE_ITEM 製作路由、24 道完整多材料配方、營火／負重／材料檢查、三秒冷卻、機率與動畫；修正選單封包，製作不發食用 buff；柴火生前方營火 10 分鐘，背包拒收時成品落地 | 待驗證 | `52718bf`；24 道機率邊界／100 個 roll 分布、封包、扣料、冷卻、營火方向／隔離／到期與成品落地回歸通過；食用效果沿用，見 V-16 |
| 1-21 | PK 扣業 | 無此行為 | `system/pvp.go` 已移除 PK 扣 100 karma | 完成 | 2026-10-14 使用者拍板對齊；`pk_parity_test.go` |
| 1-22 | PK 懲罰（地獄） | `L1PcHellMonitor`：PK 達 10 次關進地圖 666 倒數；`C_Restart` 依 hellTime 重生 | 新增 `system/pk_hell.go`：PK 達門檻 `BeginHell(true)` 依 Java 公式設秒數（≤門檻 300 秒，之後每次 +300）、傳送 666 (32701,32777) 並送 552；`PvPSystem.Update` 每秒倒數、死亡不倒數，歸零傳回火田村回城點；重生（`death.go`）與進入世界續算並送 637；`hell_time` 欄位持久化（migration 038） | 待驗證 | 第八節 V-9。倒數／傳送／門檻由 `pk_parity_test.go` 鎖定；紅字訊息與地獄地圖落點需實機確認 |
| 1-23 | 登入與在線狀態 | `C_AuthLogin` 在 DB online=1 時回 7、不踢舊；357 只用於 DB 離線但記憶體仍在線的例外路徑；啟動重設與在線上限 | 已補啟動重設、帳號持有者、原子登記、斷線重試、上限及選角保護，詳見 `docs/LOGIN_ONLINE_STATE.md` | 完成 | `89f2e10`；已通過 build／vet／完整測試與 Claude 審查，合併回本機 `master` |
| 1-24 | 盟屋拍賣結算 | 訊息 524/527/528；無人得標延後 5 天；依盟主 ID 更新血盟 houseId；重設 onSale/tax_deadline | 四種結算、線上／離線退款與持久化所有權、預設 10 天稅期；出價／退款／結標以交易保護，成功後才改記憶體與通知 | 待驗證 | `0272900`；自動化與隔離 PostgreSQL 回歸通過，實機 V-17；交接 `JAVA_AUCTION_HANDOFF.md`。盟屋收稅仍屬 2-7 |
| 1-25 | 龍騎士覺醒 | 安塔瑞斯 +127 MaxHP/AC-12；法利昂 MR+30 四屬性+30；巴拉卡斯六屬性+5；變身 6894；每 4 秒扣 8 MP，扣後低於 0 才解除；再施放解除 | 三種數值、無到期覺醒、技能／變身限制、死亡保留與暫停扣 MP、重登清除及舊版 buff 排除；清除既有 67 計時；死亡 GM 清除不送外觀封包，GM 變身繞過限制但保留覺醒 | 待驗證 | `e38da39`、`73664b4`、`86f4a46`；實機 V-18。GM 邊界與既有震暈測試隨機失敗已修正，證據見 `JAVA_AWAKENING_HANDOFF.md`；Java 無 `.undopoly` 指令，Go 依其底層 GM 變身流程推導 |
| 1-26 | 地面物品擁有者保護 | `L1ItemOwnerTimer` | `GroundItem.OwnerTicks` 由 `TickGroundItems` 倒數並清除 `OwnerID`；撿取時他人遇保護回 623；釣魚背包滿／超重改為停止釣魚並把魚丟地上保護 10 秒（Java `successFishing`）；玩家手動丟棄不再設擁有者（Java 亦無） | 完成 | `pk_parity_test.go`。Java 只有釣魚使用此計時器 |
| 1-27 | 隱身後攻擊延遲 | `L1PcInvisDelay` 3 秒內不能攻擊／撿物／施法 | `PlayerInfo.InvisDelayTicks`（15 tick）：無所遁形術揭露自己、隱身中脫下隱身斗篷時啟動；期間近戰／遠攻／撿物忽略，施法僅允許 Java `CAST_WITH_INVIS` 清單（`system/invis_delay.go`）；撿物另補 Java 的隱身中不可撿取 | 完成 | `pk_parity_test.go`。2026-10-14 使用者拍板改為 Java 行為：隱身中近戰／遠攻／攻擊封包直接忽略且不解除隱身（`combat.go`），施法同 Java `isCastableStatus` 只允許 `CAST_WITH_INVIS` 清單、允許的技能不解除隱身（`skill.go`） |

## 二、整套未實作的系統

| # | 系統 | Java 位置 | Go 現況 | 狀態 | 備註 |
|---|---|---|---|---|---|
| 2-1 | 精靈屬性 | `C_NPCAction` fire/water/air/earth/init；`MSG_ELF`（PacketBox 15）；`S_DelSkill`（op 160） | 已接 NPC 選擇／重置：僅精靈且須先清除舊屬性；重置移除 129–176 中屬性技能、還原單屬性防禦（147）；新增 migration 039 的 `elf_attr`，屬性與魔法清單原子保存，登入、選角、斷線、定時與 GM 存檔皆保留 | 待驗證 | `6219364`；NPC 路由／四屬性／重置／失敗不改狀態回歸及 PostgreSQL 往返通過；客戶端訊息、技能視窗與召喚見獨立清單 V-12 |
| 2-2 | 無限大戰 UB | `L1UltimateBattle`、`L1UbSpawn`、`L1UbPattern`、`UbTimeController`、`ub_*` 表、`C_ExitGhost`、`L1PcGhostMonitor`、NPC 動作 par/info/sco | 無 | 待辦 | |
| 2-3 | 屠龍副本 | `L1DragonSlayer`：龍之鑰匙 → 龍門 → 地圖 1005/1011 三階段 → 隱藏之谷；`L1DragonPortalInstance` | `dragondoor_sys.go` 是另一套（雷歐門衛開橋）；`npc_list.yaml` 有 13 筆 `L1DragonPortal` 無處理 | 待辦 | |
| 2-4 | Boss 循環生成 | `L1BossCycle`、`L1BossSpawn`、`BossCycle.xml`、`spawnlist_boss` | 無 | 待辦 | |
| 2-5 | 限時生成 | `spawnlist_time`、`L1SpawnTime`；`near_spawn`；min/max 重生隨機；`spawn_type`、`delay_interval` | 五筆時間規則匯入、四筆掛接，遊戲時間跨午夜、開服等待／到期移除、屍體後 `[min,max)` 隨機與 0/0 重生、417 筆 near 玩家 30 格與三秒重試、ShowID 隔離 | 待驗證 | `6218922`、Claude `72dc9cf`／`e3fbdb4`，整合 `5331d96`；build/vet/全測試通過。孤兒 62092 警告；V-20 實機驗證。tick、邊界選點與既有群組週期差異見 `JAVA_SPAWN_HANDOFF.md` |
| 2-6 | 村莊系統 | `HomeTownTimeController`、`L1TownLocation`、`town` 表；NPC 動作 set/clear/ask/get/townscore；村莊稅；`TOWN_TELEPORT`（PacketBox 176）；`C_SendLocation` 0x30 | 只有 GM `.hometown daily/monthly`（`gmcommand_admin.go:463`）；`world/gametime.go` 無 onDayChanged listener；`shop.go:81-100` 無村莊稅 | 待辦 | |
| 2-7 | 盟屋稅 | 開服與每 10 分鐘嚴格過期收回送拍（10 萬、5 天）；pay/payfee 每次 2000、剩餘至少半期免繳；expel；rem 原碼無動作 | 已接稅期系統、管家頁面／驅逐／關窗；繳稅保存完整背包、個別交易方 WAL 確認及期限；收回與拍賣／血盟清除同筆交易；沿用預設 10 天設定 | 待驗證 | `3e9db65`，Claude `9ab6986`／`a9f57c3`；另補交易收款／賣物後繳稅的中斷恢復與部分存檔回歸，需 migration 041。V-21；保留 Java 收回後 basement=true，詳見 `JAVA_AUCTION_HANDOFF.md` |
| 2-8 | 裝備觸發魔法 | `L1EquipSpell`、`equip_spell_def`、`weapon_spell`、`armor_spell`、`spell_scroll`、`character_item_spell` | 無 | 待辦 | |
| 2-9 | 限時道具 | `ItemExpireTimeController`（`delete_day`/`unit_type`）、`L1EquipmentTimer`（`max_use_time`）、封印 `can_seal` | `InvItem` 無 deleteTime/remainingTime；封印只有顯示旗標（`handler/item.go:632`） | 待辦 | |
| 2-10 | 業／友好度 | `L1Karma`：NPC karma、擊殺增減、依業等級主動攻擊、NPC 兌換 | 只有欄位與 `S_Karma`（`pk.go:154`） | 待辦 | |
| 2-11 | 寵物保管所 | NPC 動作 depositnpc/withdrawnpc；`C_Result` type 12 領取寵物 | 商人 withdrawnpc 送 opcode 176 清單（type 0x0c、每隻 115 金幣）。領取整批檢查魅力與金幣後才生成；depositnpc 先交回寵物物品再收回。商人的 type 12 不再進入強化商店 | 已完成 | 清單視窗需實機確認 |
| 2-12 | 經驗回復與贖罪 | NPC 動作 exp（YN 738）、pk 扣 PK 次數 | `npcaction.go:214` 只送頁面 | 待辦 | |
| 2-13 | 賽狗與變身賽跑 | `L1BugBearRace`、`L1PolyRace`、`S_Race`、`race_ticket`、YN 1256 | 無 | 低優先 | |
| 2-14 | 傭兵 | `C_HireSoldier`、NPC 動作 employ/arrange | `mercenary.go:11` stub | 低優先 | Java 本身也近乎空殼 |
| 2-15 | 公告 | `Announcements`（登入）、`AnnouncementsCycle`（循環） | 循環公告讀 `data/announceCycle.txt`，開服 100 秒後依 `AnnouncementsCycleTime` 輪播一則，可先送修改日期。Eddy 的登入 `showAnnouncements` 沒有呼叫點，`S_CommonNews` 在登入流程被註解，因此登入不送公告 | 部分 | 與目前 Eddy 相同，登入公告未送 |
| 2-16 | NPC 依現實時間喊話 | `NpcChatTimeController`；`L1NpcChatTimer` 解除隱身時機 | `data/npcchat.go:15` `ChatTimingGameTime` 標「保留」；`ChatTimingHide` 無呼叫 | 待辦 | |
| 2-17 | 反作弊 | `AcceleratorChecker`（移動/攻擊/施法速度，用 `SprTable`）、`BadNamesList`、`L1ItemCheck`、`L1PcDeleteTimer`（死亡 10 分鐘斷線） | `movement.go:81-85` 只記錄時間；`createchar.go:40-44` 只檢查空字串；`item_ground.go:60-80` 只夾數量 | 待辦 | |
| 2-18 | 戰鬥特化 | `FightIsActive`：依 lawful/10000 給 AC/MR 或 Dmg/SP；`S_Fight`（PacketBox 0x72） | 無 | 待辦 | |
| 2-19 | 控制戒指通知 | `S_Ability`（op 36）傳送／變形／召喚控制 | 裝備 20288／20281／20284 送 opcode 36 type 1／2／5。卸下傳送與召喚戒指會再檢查另一枚；卸下變形戒指一律送關閉。登入已裝備時一併送出。祝福戒指不送 | 已完成 | 選點介面需實機確認 |
| 2-20 | 頻道開關 | `C_LoginToServerOK`（opcode 26）全體／密語／交易／血盟／組隊開關 | 未註冊；無對應旗標 | 待辦 | |
| 2-21 | GM 傳送到玩家 | `C_CallPlayer`（opcode 185） | 已接 opcode 185。GM 傳至目標旁 Chebyshev 1～2 格，保留自己朝向與目標副本；名稱不分大小寫。`.goto` 仍落在目標正中心 | 已完成 | 地圖邊緣以拒絕越界再重試，Java 先把隨機框裁進地圖 |
| 2-22 | 精靈森林守護者 | `L1GuardianInstance` 主動攻擊非精靈；精靈空手採集 40505/40506/40507/40519/40503 | `combat.go:1090` 只能被打，無 AI | 待辦 | |
| 2-23 | 護送任務 | `L1FollowerInstance`（調查員、安迪亞、卡米特、蜥蜴人、羅伊、女間諜） | `world/follower.go`、`companion_ai.go:442` 有框架，`AddFollower` 無呼叫 | 待辦 | |
| 2-24 | 其他小系統 | 精靈之石生成 `ElementalStoneGenerator`；娃娃產道具 `ItemMakeByDoll` 與 regist/sleep/sustain/blind 抗性；底比斯追擊 `L1Chaser`；NPC 自然回復 hpr；便箋 `LetterTable`；家具持久化 `spawnlist_furniture`；血盟推薦持久化；神力／媽祖／戰鬥藥水 47000-47006；`magicdmgmodifier`；龍之血痕圖示；三段加速圖示 0x3c；登入 buff 子碼 21；`S_SignboardPack`；`S_NoSee`；`S_RuneSlot` 登入時發送；道具／技能音效 `S_Sound`；記錄表 log_chat/log_enchant/log_delete_item | 無 | 待辦 | 可拆成多個小任務 |

## 三、部分實作的封包與指令

### 客戶端封包

| Java 封包 | Go 位置 | 缺少 | 狀態 |
|---|---|---|---|
| `C_AddBookmark` | `handler/bookmark.go` | 不可標記地圖回 214，GM 也不例外。攻城區域與小屋只擋非 GM。空白或色碼、非 Big5、超過 32 位元組回系統訊息。已滿目前容量回「記憶空間已滿。」，重複名稱回 327。容量預設 50，登入送 PacketBox 245；可用 4 萬金幣每次加 5，直到 125。讀不到容量時不能擴充，新增書籤仍以 50 為上限。死亡、擺攤或交易中不能擴充。仍缺書籤改名 | 待辦 |
| `C_Attr` | `handler/attr.go` | 738（經驗回復）、1256（寵物競速）；223 聯盟為 stub。217/221/222 盟戰同意已接，見 1-6 | 待辦 |
| `C_Chat` | `handler/chat.go` | 無。13 只在幹部之間送出，封包用血盟 type 4 與 `{{名字}}`；17 僅君主與聯盟君主可發，全盟收到 `{名字}` 接原文。14 聊天組隊維持原實作。Eddy 這份 `C_Chat` 沒有 type 15，聯盟頻道仍用 15 | 已完成 | |
| `C_Door` | `handler/door.go`、`system/door_key.go` | 無。鑰匙門 6006/6007 消耗 40163/40313，五秒後由遊戲迴圈關閉；水晶洞窟 5001–5010 不接受點擊，NPC 46143–46152 死亡時開啟；管家門只讓本盟住宅開關 | 已完成 |
| `C_GiveItem` | `handler/pet_tame.go` | 同地圖 Chebyshev 3 格內可交給玩家；對方死亡或傳送中不轉移。放不下、超重或超過 20 億回 942，對方收到 143。使用中項圈 1187、娃娃 1181。一般 NPC 依 Eddy 靜默忽略。寵物食物依營養度除以 10 累加到 100，只扣吃掉的數量；已飽或營養 0 不消耗。勝利果實 41310 可在 30 級前進化，其他進化道具仍要 30 級。自己的寵物在距離內若超過 8 格、顯示重量超過 1500，或同一物品第一堆超過 20 億，先回 942 且不消耗；正好 1500 可收。太遠仍先回 142。一般剩餘物仍留在玩家身上 | 待辦 |
| `C_Mail` | `handler/mail.go`、`system/mail.go` | 無。0x01 開血盟信箱，0x11 讀信。0x21 沒有血盟回 1262；有血盟先扣寄信費（不夠仍寄），寫入封包指定血盟每個未滿 50 封的成員，在線者重送清單並播放 1091。離線成員依角色名寫入 | 已完成 |
| `C_SendLocation` | `handler/windows.go`、`handler/dragondoor.go`、`system/clan_sys.go` | 0x0b 已轉送座標。0x2e 只有階級 4 與 10 可改盟徽顯示。0x30 在同一張地圖的亞丁、古魯丁、奇岩矩形內隨機傳送，並送 PacketBox 176。0x06 在本地 8 點到 12 點前對門 0–3 回 1643，不消耗鑰匙。仍缺 0x22/0x27 書籤 | 待辦 |
| `C_RestartMenu` | `handler/clan.go` | 無。CTRL+E 依 Eddy 公式回復（強化 6 以下沿用約 20 倍 MaxHP 的原式），播放兩段特效，回復量不為 0 才清空飽食並保留計時；ALT+0 只播放頭頂特效 | 已完成 |
| `C_Result` | `handler/shop.go`、`pet_keeper.go` | 無。商人 type 12 領出項圈裡的寵物；長度不符、數量不是 1、魅力不足（489）或金幣不足（189）都不生成。其他 NPC 的 type 12 仍是強化商店 | 已完成 |
| `C_Title` | `system/clan_sys.go` | 無。空名稱或空稱號回 196；GM 可改任何在線角色；非盟主王族改同血盟成員回 201 | 已完成 |
| `C_EmblemUpload` | `system/clan_sys.go` | 無。階級 4 與 10 可上傳盟徽，其他階級直接返回 | 已完成 |
| `C_PledgeContent` | `system/clan_sys.go` | 無。公告與備註寫入成功後回 168／169；君主（10）與聯盟君主（4）可寫公告，其他階級直接返回 | 已完成 |
| `C_AddBuddy` | `handler/buddy.go:27` | 重複好友訊息 1052 | 低優先 |
| `C_WarePassword` | `handler/warehouse.go:177` | 密碼變更／取消的系統訊息。血盟倉庫階級已由 `system/warehouse.go:60` 同時擋一般成員（7）與聯盟一般（2），不再是缺口 | 低優先 |
| `C_NPCAction` | `handler/npcaction.go:29` | 見第二節各系統；另有萊拉 `contract1*`、各城稅率頁 `pandora6` 等約 28 個動作掉到 `unhandled NPC action`（`npcaction.go:392`） | 待辦 |

### 伺服器封包

| Java 封包 | Go 現況 | 狀態 |
|---|---|---|
| `S_Disconnect` | 只有 GM 踢人（`gmcommand_admin.go:247`）；封鎖帳號、加速器、刪角計時器未送 | 待辦 |
| `S_ChatPacket` | 14 聊天組隊與 17 王族公告已送。13 依 Eddy 寫成血盟 type 4。聯盟廣播仍是 type 15，因為這份 `C_Chat` 沒有 type 15 | 已完成 | |
| `S_Message_YN` | 缺 738/1256；217/221/222 已接（1-6，V-10） | 待辦 |
| `S_PacketBox` 子碼 | 缺 21、168、176；12（LEVEL_OVER）、15（ELF）已接（V-6、V-12）；52（料理選單）已修正 Java 位元組格式（V-16）；80（WAR_IS_GOING_ALL）改逐城送 | 待辦 |
| `S_OwnCharStatus2`（155）、`S_NpcChangeShape`（230） | Go 以完整版替代，影響小 | 保留差異 |
| `S_Exp`（Go 113，每次擊殺送） | Java 無此封包（opcode 無效並已註解） | 待辦 | 需確認 3.81 客戶端是否接受 113 |

### GM 指令

| 指令 | Go 位置 | 缺少 | 狀態 |
|---|---|---|---|
| `.recall` | `gmcommand.go` | 無。`all` 不分大小寫召回全員並略過 GM；單人名稱也不分大小寫。落到 GM 面向 2 格，該格不可走則不傳送，仍送 Eddy 召喚訊息 | 已完成 |
| `.item` | `gmcommand.go:289-364` | 第 4 參數鑑定、第 5/6 參數武器屬性與等級、飾品依 grade 加成；`ItemCreateOptions`（`system/item_create.go:16`）無對應欄位；Go 另限制不可堆疊最多 10 個 | 待辦 |
| `.cleaning` | `gmcommand_admin.go:414-461` | 便箋 49016-49025 信件資料、家具 41383-41400 FurnitureSpawn 刪除 | 待辦 |
| `.weather` | `gmcommand.go:1327` | 允許 16 與其他數值 | 低優先 |
| `.who` / `.loc` | `gmcommand.go:873` / `:1150` | `S_WhoAmount`；原始 tile 值 | 低優先 |

### 其他部分實作

| 項目 | Go 現況 | 缺少 | 狀態 |
|---|---|---|---|
| 寵物／召喚物戰鬥剩餘對齊 | 1-7 已接手動指定怪物、玩家、寵物與召喚物；保留既有簡化傷害 | 非怪物 NPC 的手動目標、完整命中／傷害公式、召喚物反擊寵物 AI；食物與全域 NonPvP 仍分別見第五／六節 | 待辦 |
| 釣魚 | `fishing_sys.go:28-126` | 掉落 7 種（Java 23 種、分母 215）；每次 2×RATE_XP 經驗；訊息 1517；閃爍鱗片 47104 停止。滿包／超重停止並落地保護 10 秒已於 1-26 實作（`fishing_sys.go:152`） | 待辦 |
| 地面物品清除 | 每件物品各自 TTL | 全服 10 秒預告與完成廣播（166）；排除精靈之石 | 低優先 |
| Getback | `scripts/world/respawn.lua:4-129` | 死亡重生僅 6 張地圖、回家約 40 張；Java `getback` 398 筆含區域矩形、職業專屬村莊、3 點隨機；`getback_restart` 215 筆中僅七處旅館 14 張室內地圖已內建於 `handler/inn_portal.go:30`（1-14），通用表仍未搬 | 待辦 |
| 魔法娃娃 | `data/doll.go:82`、`system/doll.go` | `make_itemid`、regist_stone/sleep/sustain/blind | 待辦 |
| 任務 NPC | `npc_action_list.yaml` 固定 HTML | `L1QuestInstance` 依任務步驟切換 HTML | 待辦 |
| 稅金 | `shop.go:81-176` | 村莊稅 `_taxRatesTown` | 待辦 |
| 召喚設定 | `skill_summon.go` 硬編碼 `summonRingTable` | `summon_monster` 資料表 | 低優先 |
| 血盟推薦 | `clanmatching.go:36` 記憶體 | 持久化 repo（022 已建表） | 待辦 |

## 四、已確認完整的範圍（不必重做）

客戶端封包 50 個（移動、攻擊、施法、交易、倉庫、佈告欄、書籤、好友、拒絕、隊伍、血盟基本操作、盟徽、城堡寶庫與稅率、拍賣、旅館、修理、魔法商店、個人商店、釣魚收竿、求婚、決鬥、洗點、快捷鍵）；GM 指令 55 個；NPC AI 與仇恨、怪物技能、怪物群組、變身與進階變身、套裝、武器特效、溶解、陷阱 6 種、毒 4 種、娃娃、寵物（含裝備與進化）、鬼屋、寵物競賽、拍賣骨架、路燈日夜、關機倒數、IP 封鎖、郵件、佈告欄、旅館、立方與地面效果、HP/MP 自然回復、負重。

## 五、內容資料需轉檔（引擎已有）

| 資料 | Go 檔案 | Go 數量 | Java 數量 | 狀態 |
|---|---|---|---|---|
| 製作配方 | `data/yaml/item_making_list.yaml` | 6（標「測試資料」） | `ItemMaking.xml` 366 + `SingleItemMaking.xml` 168 | 待辦 |
| 寶箱 | `data/yaml/item_box.yaml` | 約 3（測試資料） | `TreasureBox.xml` 117 | 待辦 |
| 物品升級 | `data/yaml/item_upgrade.yaml` | 2（測試資料） | — | 待辦 |
| 任務 | `data/yaml/quests.yaml` | 10（啟用 quest_id 1、2、3、4、10、11、20、79、80、81） | `C_NPCAction` 內多條 | 待辦 |
| 料理配方 | `handler/cooking.go` | 24 | 24（Lv1–3） | 完成（製作介面實測見 1-20／V-16） |
| 回城點 | `scripts/world/respawn.lua` | 約 46 張地圖 | `getback` 398、`getback_restart` 215 | 待辦 |
| 生怪 | `data/yaml/spawn_list.yaml`＋`spawn_extra_list.yaml` | Java 9,093 筆逐欄對齊，另保留 Go 專屬 54 筆 | `spawnlist`／`spawnlist_npc` | 待驗證（1-19／V-19） |
| 物品欄位 | `data/item.go` | 缺 `delete_day`、`unit_type`、`cant_delete`、`can_seal`、`max_use_time`、`magicdmgmodifier`、`save_at_once`；`grade` 已於 1-9 新增（`data/item.go:198`） | — | 待辦 |
| NPC 欄位 | `data/npc.go` | 缺 `hpr`、`hprinterval` | — | 待辦 |
| 寵物欄位 | `migrations/016_pets.sql` | 缺 `food` | — | 待辦 |
| 無對應資料表 | — | `spawnlist_boss`、`ub_*`、`race_ticket`、`letter`、`getback_restart`（旅館 14 筆除外）。`drop_item` 已轉 `drop_item.yaml`（1-18）、`spawnlist_time` 已轉 `spawn_time_list.yaml`（2-5） | — | 待辦 |

## 六、設定鍵缺口

Java `altsettings` / `rates` / `charsettings` / `fights` 與 Go `config/server.toml` 的鍵數不可直接相減當缺口：多個 Java 鍵在 Go 整併為單一陣列或 Duration（如 `Lv50Exp`…`Lv99Exp` → `high_level_exp_divisors`），部分 Java 鍵 Go 本來就分開（金幣與掉落倍率）。剩餘設定需逐鍵比對後才列數字，本表不給未核實總數。

以下保留為待逐鍵核對清單；名稱不同、寫死值與完整缺少須分別確認，不代表每個功能都不存在。已確認接線的項目移至下段：

`NonPvP`、`AutoLoot`、`NoviceProtectionIsActive`／`NoviceMaxLevel`／`ProtectionLevelRange`、`MaxClanMember`、`MaxPT`／`MaxChatPT`、`LootingRange`、`GDropItemTime`／`ItemDeletionTime`／`NpcDeletionTime`、`ElixirMaxUses`／`ElixirStatCap`、`RateKarma`、`RateShopPurchasingPrice`／`RateShopSellingPrice`、各職業 `MaxHP`／`MaxMP`、`MaxHpMpValue`、`MaxDollCount`、`MaxPersonalInventoryItem`／`MaxPersonalWarehouseItem`／`MaxClanWarehouseItem`、`ClanAlliance`、`ReturnToNature`、`RevivalPotion`、`TalkingScrollQuest`、`GlobalChatLevel`／`WhisperChatLevel`、`WhoCommand`、`SpawnHomePoint*`、`ElementalStoneAmount`、`MagicStoneAttr`／`MagicStoneLevel`、`CreateChance*`、`FightIsActive`、`SimWarPenalty`、`InitBossSpawn`、`ShowDamageGfx`、`EnableHpMp32bit`。

已接線的 Java 鍵（`internal/config/config.go`）：`WarTime`／`WarInterval` → `[gameplay] war_time`／`war_interval`（1-3）；`Lv50Exp`…`Lv99Exp` → `[rates] high_level_exp_divisors`（1-15）；`AttrEnchantChance` → `[enchant] attr_chance`（1-8）；`HouseTaxInterval` → `[gameplay] house_tax_interval_days`（1-24、2-7，預設 10，稅額 2000 與檢查週期 10 分鐘依 Java 固定值）；模擬戰時限 → `[gameplay] sim_war_time`（1-5）。

金幣與道具掉落已分開設定為 `[rates] gold_rate`／`drop_rate`，由 `system/item_use.go` 的 `GiveDrops` 使用，不能再把「倍率未分離」列為缺口；Java 計算細節的後續差異仍須按實際公式核對。生怪的 `MonsterAmount`、Halloween／JpPrivileged／TalkingScrollQuest／GMshop 事件開關與完整群組全滅重生週期，仍見 `JAVA_SPAWN_HANDOFF.md` 的剩餘範圍。

## 七、尚未逐項比對

- `C_ItemUSe`（Java 5,425 行）未逐分支全面比對；本批已逐項補核屬性／象牙塔／飾品卷軸、料理書／製作與柴火分支，見 1-8、1-9、1-20。
- `C_NPCAction` 依 NPC ID 的任務分支，只確認 NPC 存在於 Go 程式或 YAML。
- `C_Trade` 系列、`C_UseSkill`、`C_LoginToServer`、`C_SkillBuy/OK`、`C_EnterPortal` 未全面核對內部邏輯；本批補核七處旅館入口及對應重登位置（1-14），不代表其他分支已完成對齊。
- `S_Exp` 113 與 `S_SelectTarget` 54（本輪改採 Java 值，舊 Go 為 236）的 opcode 數值是否符合 3.81 客戶端，需實機驗證；寵物封包備案見 V-11。

## 八、實機待驗證清單

完整步驟、預期結果、風險、失敗時備案與結果欄已獨立移至 [JAVA_PARITY_LIVE_CHECKLIST.md](JAVA_PARITY_LIVE_CHECKLIST.md)。保留原 V-1～V-9 編號，新增本輪項目，第一至三節的既有引用仍適用。

需要客戶端確認的項目保持「待驗證」；實測通過後，同時更新本表狀態及獨立清單的結果。

## 建議順序

### 現況（2026-10-16）

第一節 27 項的主要範圍與第二節 2-1、2-5、2-7 已實作；實機驗證及備註差異仍需追蹤。本批先校正文件與改善經濟快照效能，玩法接續順序如下：

1. 2-6 村莊系統，連同第三／五節的 Getback 通用表（Java `getback` 398、`getback_restart` 215 筆；旅館 14 張地圖已內建，不重做）與村莊稅一併對齊。
2. 2-9 限時道具與第五節物品欄位（`delete_day`、`unit_type`、`can_seal`、`max_use_time` 等），為 2-8 裝備觸發魔法先備資料結構。
3. 2-10 業／友好度與 2-12 經驗回復／贖罪；各自核對 NPC 動作，經驗回復另接 `C_Attr` 738 同意流程。
4. 小型封包／GM 功能：2-19、2-20、2-21、`.recall all`、`C_Chat` 頻道、`C_Title`、`C_EmblemUpload`、`C_PledgeContent`、`C_RestartMenu`。新增或調整 opcode 仍依高風險流程單獨實測，不能因改動較小而省略驗證。
5. 第五節資料轉檔：製作配方（366＋168）、寶箱（117）。
6. 2-2 UB、2-3 屠龍、2-4 Boss 循環最後。

既有待決策：1-2 攻城推進時是否照 Java 重設稅率 10% 與寶庫歸零。`S_Exp` 113 屬協定相容性待確認，設定鍵按逐項比對結果處理；2-17 速度檢查須連同 Login38 互動回歸，這些均不以實機通過代替尚缺的實作。商城點數不搬移、自動練功機器人日後處理的範圍決定維持不變。

### 2026-10-13 初版順序（歷史紀錄）

1. 第一節缺陷（攻城、盟戰、寵物目標、卷軸、封包格式、旅館鑰匙、經驗公式、掉落倍率）。已全部實作。
2. 第五節資料轉檔（製作、寶箱、回城點、生怪核對）。生怪已對齊（1-19），其餘未開始。
3. 第二節精靈屬性、盟屋稅；接續村莊、限時道具、業，再做 UB、屠龍、Boss 循環。精靈屬性與盟屋稅已實作待實機，其餘未開始。

## 經濟安全補充審查（2026-10-16）

與既有 Claude Code session 分工審查；基準 `a5c27a1`，從已 fetch 的最新本機 master 建立兩個專屬工作樹。Codex 程式 `b7fa205`，Claude 倉庫／城堡寶庫 `55b2e40`，交叉審查補修 `9a02114`。這是既有經濟流程的安全修正，不代表 2-17 速度／名稱等其他反作弊項目完成。

| 路徑 | 已確認問題 | 修正與自動化證據 | 實機狀態 |
|------|-----------|----------------|----------|
| PK 死亡掉落 | `RemoveItem(objID, 0)` 不會扣除正數堆疊，背包與地面同時存在 | 改扣實際數量並保存完整實例；回歸驗證掉落、拾取及再次掉落總量守恆 | V-22 待驗證 |
| 丟棄／釣魚／料理落地 | 接收者先保存、來源背包或耗材未保存，重啟可保留產物與來源 | 公開地面物前提交來源完整背包；已知 DB 失敗不產生地面物，COMMIT 不明停止程序 | V-22 待驗證 |
| 交易／私人商店 | WAL 增減量無法完整表示上次存檔後的購物、耗材等變化；拆賣快照沿用來源物件 ID | 雙方交易後完整背包同一 transaction；新堆疊獨立 ID；保留舊 WAL 恢復與 checkpoint；實際 system 流程 PostgreSQL 往返 | V-22 待驗證 |
| 個人／血盟／妖精／角色倉庫 | 倉庫與背包不同步；血盟舊快取可將 DB 數量扣成負數並超領 | 倉庫列與完整背包原子提交；SQL 數量守衛、重載快取、重複列累計與堆疊上限；六組 PostgreSQL 案例 | V-22 待驗證 |
| 城堡寶庫及商店稅收 | 存領只更新寶庫且忽略錯誤，背包可回滾；稅收與買家扣款不同步 | 存領與完整背包原子提交；購物背包先保存扣款＋商品再分配稅金；稅收落盤失敗重試；四組 PostgreSQL 案例 | V-22 待驗證 |
| 商店／製作／堆疊上限 | 封包數量乘法溢位、同一材料列重複使用、接收額超過 int32 | 先檢查乘積、總額、含交易暫扣的堆疊量；製作以副本消耗驗證重疊材料；拒絕時不扣物品 | V-22 待驗證 |
| 斷線／切角 | 背包存檔失敗只記 log，玩家可重新載入舊背包再花用 | 退出保存失敗屬不可恢復狀態，穿透封包 recovery，停止程序防止舊資料重入 | V-22 待驗證 |

郵件目前只有文字、沒有附件轉移。血盟／角色倉庫按名稱辨識的 Java 相同行為仍保留；倉庫負重檢查差異不在本輪防複製修正範圍。地面物仍不跨重啟保存，因此異常中斷可能遺失尚未保存的地面物／拾取，這次優先封堵來源與接收端同時保留的複製路徑。無新 migration，仍需前輪 041；單一遊戲迴圈是提交與套用的前提。未部署、未推送、未改現有遊戲資料庫。詳細驗證與限制見 `JAVA_AUCTION_HANDOFF.md` 的本輪補充及獨立實機清單 V-22。

## 經濟安全修正的負載驗證（2026-10-16）

與同一 Claude Code session 擴充 `cmd/testbot -load`，經真實 TCP 封包測多人移動、雙人交易、個人倉庫及混合負載。新增 disposable PostgreSQL fixture、loopback 執行腳本與結果彙整；用實際設定解析器檢查隔離，正常登出後核對金幣／物品／倉庫手續費、物件 ID、歸屬與 pending WAL。

比較安全補充修正前 `a5c27a1` 與修正後 `ace7096`，不是 Java/Go 比較。12／48／96 人混合測試與分項對照確認正常運作資產守恆，但持續無思考時間的交易／存領負載明顯退化：32 格背包、96 人兩輪交易 p95 約 0.52–0.57 秒 → 5.02–5.31 秒，經濟吞吐量約降為一成；純移動 12 人則仍約 2.3 ms。2 格背包的候選版成本明顯縮小，完整快照逐列同步寫入是後續優先調查方向。詳細參數、重複輪次、較長測試、原始證據與限制見 [負載報告](TESTBOT_LOAD_RESULTS_2026-10-16.md)，操作見 [執行說明](TESTBOT_LOAD.md)。

**批次寫入已完成（2026-10-16）：** `cc6211b` 將 `persist/item_repo.go` 的 DELETE 與完整 28 欄位 INSERT 改用同一交易的 `pgx.Batch`，保留完整快照、兩方原子性、WAL checkpoint 與不明提交停止保護。十輪正式對照全部通過；96 人兩輪交易 p95 由 4.36～4.91 秒降至約 0.99 秒，倉庫由 3.31～3.58 秒降至 0.74～0.75 秒；255 格、第一／中間／最後一筆失敗回滾及恢復回歸亦通過。詳細結果及原始證據見 [批次寫入報告](ECONOMY_BATCH_RESULTS_2026-10-16.md)。此為獨立效能改善，不增加 Java 對齊完成數。前一輪負載驗證只新增測試工具，本批才調整保存方式。Docker Desktop 的 DB 路徑與閉環負載限制了外推；尚未量測真人操作頻率、完整世界或 Java 效能，不能宣稱已達正式容量。

V-22 與其他圖形客戶端項目維持待驗證；本輪正常運作的 protocol 壓測不取代客戶端操作、故障注入及重啟恢復驗證。

## 修訂紀錄

| 日期 | 內容 |
|---|---|
| 2026-10-13 | 初版盤點（唯讀稽核，基準 Java `E:/L1JTW-Eddy`、Go `master` d35ff80） |
| 2026-10-14 | 與 Claude Code 重讀登入實際呼叫鏈，修正 1-23 的正常重複登入描述，補登入／在線狀態實作與回歸。 |
| 2026-10-14 | 新增 `待驗證` 狀態、對齊階段實作原則與第八節「實機待驗證清單」；需實機確認的項目改為先實作合併、再集中驗證。 |
| 2026-10-14 | 封包格式 1-11～1-13：致盲藥水改送 `S_CurseBlind`（op 47）、水底呼吸圖示改送 `S_SkillIconBlessOfEva`（op 126）、等級上限改送 `MSG_LEVEL_OVER`（PacketBox 12）；皆 `待驗證`（第八節 V-4～V-6）。 |
| 2026-10-14 | 攻城叢集 1-1～1-4：守護塔刪除後重生（含亞丁子塔、主塔 3 座子塔門檻）、攻城結束刪王冠、趕人改隨機回城點並排除 GM、過期攻城時間往後推、`war_time`／`war_interval` 設定鍵。1-2、1-3 完成；1-1、1-4 待驗證（第八節 V-1～V-3）。 |
| 2026-10-14 | 第八節新增 V-7：更換 Login38 登入器後，啟用輔助情境的點擊移動與原生連續攻擊實機驗證。 |
| 2026-10-14 | PK 叢集 1-22、1-26、1-27：PK 地獄（門檻入獄、每秒倒數、重生／重登續算、火田村釋放、`hell_time` 持久化）、地面物品擁有者保護（釣魚 10 秒）、隱身解除 3 秒行動延遲。1-26、1-27 完成；1-22 待驗證（第八節 V-9）。1-27 另記 Java 隱身中忽略攻擊 vs Go 自動解除為待拍板差異。 |
| 2026-10-14 | 1-27 補齊：依使用者拍板移除 Go「攻擊／施法時自動解除隱身」，改為 Java 隱身中忽略攻擊、非 `CAST_WITH_INVIS` 技能靜默拒絕。 |
| 2026-10-14 | 1-21、1-10 依使用者拍板對齊 Java：PK 不再扣 karma；武器衝裝改回 Java 固定值公式，衝裝係數預設改為 Eddy 設定的 10。 |
| 2026-10-14 | 經驗／公式叢集 1-15～1-18：高等級經驗懲罰、Java 組隊／仇恨／寵物經驗分配、AC／MR 衍生公式、地圖與單品掉落倍率（新增 `drop_item.yaml`、`[rates] high_level_exp_divisors`）。1-15、1-16、1-18 完成；1-17 待驗證（第八節 V-8）。 |
| 2026-10-15 | 與 Claude 協作完成本輪 1-5、1-6、1-7、2-1：模擬戰計時／盟戰同意、寵物指定四類目標、精靈屬性選擇與重置及持久化。1-5 完成，其餘待客戶端驗證；實機清單獨立為 `JAVA_PARITY_LIVE_CHECKLIST.md`（保留 V-1～V-9，新增 V-10～V-12）。寵物完整戰鬥公式等剩餘差異另列待辦，不以實機通過視為已實作。 |
| 2026-10-15 | 第二批與 Claude 協作完成 1-8、1-9、1-14、1-20 的伺服器實作：卷軸獨立路由與屬性傷害／飾品保存、七處旅館鑰匙及租房隔離、24 道料理與營火。新增 migration 040 與隔離 PostgreSQL 往返，實機項目 V-13～V-16 獨立列出，四項標待驗證；更正原「料理 Lv1–4」為 Java 實際 Lv1–3。 |
| 2026-10-15 | 第三批與既有 Claude Code session 協作 1-24、1-25：盟屋拍賣四分支、金幣／所有權交易保存與出價失敗回滾；龍騎士三覺醒數值、6894、扣魔、再施放及死亡／重登生命週期。新增隔離 PostgreSQL 拍賣回歸與實機 V-17／V-18，兩項標待驗證；覺醒 GM 邊界剩餘差異另列交接待辦，2-7 收稅未實作。 |
| 2026-10-15 | 第四批與同一 Claude Code session 協作：1-19 依現行 Java DB 完成兩表資料對齊與可重現匯入，獨立保留 54 筆 Go 專屬點位以免副本入口消失，新增 V-19；修正 1-25 死亡 GM 清除外觀封包與 GM 變身守衛，穩定既有震暈測試。1-19／1-25 保持待實機驗證；2-5 排程與第六節事件開關仍未完成。 |
| 2026-10-15 | 第五批與同一 Claude Code session 完成 2-5 伺服器排程：限時、隨機重生、near_spawn 及嚴格回退，保留 Java 0/0 與不刪除跨窗語義。五筆時間資料中 62092 為孤兒，四筆實際生效。新增 V-20，2-5 改待驗證；第六節事件開關與完整群組全滅週期仍未新增。 |
| 2026-10-15 | 第六批與同一 Claude Code session 實作 2-7：管家繳稅、驅逐與 Java 空 rem 分支；稅期檢查、欠稅收回及兩類原子交易。保留 Java 半期免繳、原期限加天、收回後 basement=true。新增 V-21 與隔離 PostgreSQL 回歸，2-7 標待驗證；未部署或改動現有遊戲資料庫。 |
| 2026-10-15 | 經濟恢復修正：發現既有金幣快照與 WAL 重播之間的跨系統存檔缺口。繳稅／拍賣改存完整背包，WAL 分別確認兩側且保留物品狀態；自動存檔／斷線／切角使用相同確認機制。新增 041、12 組 PostgreSQL 中斷／回滾恢復案例與提交結果不明時的停止保護。客戶端 V-17／V-21 仍待驗證，未部署。 |
| 2026-10-16 | 與同一 Claude Code session 擴充經濟安全審查：修正 PK 堆疊直接複製、地面轉移中斷窗口、倉庫超領與存檔缺口、城堡寶庫存領、交易雙方快照、數量溢位及退出保存失敗；新增 V-22。程式 `b7fa205`、`55b2e40`、`9a02114`；build／vet／完整 Go 測試與隔離 PostgreSQL 通過，未部署。 |
| 2026-10-16 | 與同一 Claude Code session 擴充 testbot 多人移動／交易／個人倉庫及混合負載，新增隔離 fixture、執行及資產核對工具；記錄修正前後效能退化與完整快照批次寫入待辦。新增負載報告及可重現參數；V-22 等圖形客戶端驗證維持待驗證，未部署。 |
| 2026-10-16 | 文件校正（與 Codex 唯讀交叉核對，未改程式）：總覽改為依編號逐列計數的現況表，初版粗估改列歷史；第三節刪除與 1-1 重複的「王冠奪城」列，釣魚負重落地、血盟倉庫階級 7／2、`getback_restart` 旅館 14 筆改記為已實作；第五節 `grade` 欄位、`drop_item`／`spawnlist_time` 改記已轉，quests.yaml 更正為 10 筆；第六節不再給鍵數相減的缺口數，列出已接線的五組設定鍵；建議順序區分現況與初版；經濟批次 SQL 標進行中。所有 V 項目維持待驗證。 |
| 2026-10-16 | 完成完整背包批次寫入及十輪前後壓測（`cc6211b`），新增 255 格與批次首／中／尾失敗回滾、空背包及重複恢復測試；build／vet／完整 Go 測試與隔離 PostgreSQL 通過。校正設定缺口與後續順序，實機狀態及既有範圍決定維持原狀。詳見批次寫入報告，未部署。 |
