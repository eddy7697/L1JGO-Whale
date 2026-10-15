# Java 對照：龍騎士覺醒（audit 1-25）交接

分支 `codex/java-audit-awakening`（基準 `f95af7d`）。Java 權威 `E:/L1JTW-Eddy`。
總 audit（`docs/JAVA_PARITY_AUDIT.md`）、實機清單與 CHANGELOG 由整合者統一更新，本文件只記錄本任務。

## 一、Java 證據（L1JTW-Eddy `src/l1j/server/server/`）

| 項目 | Java 位置 | 行為 |
|---|---|---|
| 啟動／解除 | `model/L1Awake.java start()/stop()` | 再施放同一覺醒 → `stop`；已有其他覺醒 → 直接 return；否則套用數值、`setAwakeSkillId`、`doPoly`、`startMpReductionByAwake` |
| 安塔瑞斯 185 | 同上 | `addMaxHp(127)`、`addAc(-12)`；送 `S_HPUpdate`、組隊 `updateMiniHP`、`S_OwnCharStatus2`（stop 時送 `S_OwnCharAttrDef`） |
| 法利昂 190 | 同上 | `addMr(30)`、風水火地 `+30`；送 `S_SPMR`、`S_OwnCharAttrDef` |
| 巴拉卡斯 195 | 同上 | STR/CON/DEX/CHA/INT/WIS `+5`；送 `S_OwnCharStatus2` |
| 變身 | `L1Awake.doPoly()/undoPoly()` | 固定 `6894`；先 `killSkillEffectTimer(SHAPE_CHANGE)`；不經 `L1PolyMorph.doPoly`（無 cause／釣魚池檢查、無變身計時與圖示）；武器依 `isEquipableWeapon` 卸下；解除回 `classId`，死亡時不送封包 |
| 無到期 | `model/skill/L1SkillUse.java:1179` | 三覺醒不走 `setSkillEffect`，沒有 buffDuration（DB `skills` 列 buffDuration=0） |
| MP 消耗 | `model/MpReductionByAwake.java`、`L1PcInstance.startMpReductionByAwake()` | 每 4000ms 扣 8；`newMp < 0` → MP=0 並 `L1Awake.stop`；`isDead()` 時只跳過該週期 |
| 技能限制 | `L1SkillUse.java:463-469` | 覺醒中只能施放目前的覺醒；巴拉卡斯另放行 184/189/194；其餘回 `S_ServerMessage 1385` |
| 效果播放 | `L1SkillUse.java:1419-1426 sendGrfx` | `runSkill` 後才送效果：啟動（awakeSkillId==skillId）播放 castgfx；再施放解除不播放；`S_DoActionGFX` 兩者皆送 |
| 資源消耗 | `L1SkillUse.handleCommands` TYPE_NORMAL | `runSkill → useConsume → sendGrfx`：啟動與解除都消耗 MP/HP/書板 |
| 不可相消 | `L1BuffUtil.isNotCancelable` | 含三覺醒 |
| 變身限制 1384 | `C_ItemUSe.usePolyScroll/usePolyScale/usePolyPotion`、`C_NPCAction.poly/polyByKeplisha/516`、`L1ArmorSet.PolymorphEffect.giveEffect/cancelEffect`、`C_ItemUSe:4590` 變身魔杖 | 覺醒中回 1384 並不變身／不解除（卷軸不消耗） |
| 死亡 | `L1PcInstance.Death` | 不呼叫 `L1Awake.stop`；awakeSkillId、數值、6894 皆保留，復活後 MP 消耗繼續 |
| 登出 | 無任何 `stopMpReductionByAwake` 呼叫；覺醒不持久化 | 重登後 awakeSkillId=0、數值由 DB 重算，等同清除 |

Java 可證實的瑕疵，未照搬：
- `L1Awake.stop` 安塔瑞斯分支改送 `S_OwnCharAttrDef` 而非 `S_OwnCharStatus2`（Go 兩者皆送）。
- 登出未取消 `MpReductionByAwake` 計時器（Go 以玩家物件生命週期自然結束）。
- `sendGrfx` 註解「再詠唱なら解除でエフェクトなし」與程式相符，但註解位置易誤讀；Go 依程式行為實作。

## 二、Go 變更

| 檔案 | 內容 |
|---|---|
| `internal/world/state.go` | 常數 `AwakeSkillAntharas/Fafurion/Valakas`、`AwakePolyID=6894`、`AwakeMPDrainTicks=20`、`AwakeMPDrainAmount=8`；`IsAwakeSkill()`、`PlayerInfo.AwakeSkillID()`（對應 `getAwakeSkillId`）；新欄位 `AwakeMPTicks` |
| `internal/system/skill_awake.go`（新） | `handleAwakeCast/startAwake/stopAwake/onAwakeRemoved/sendAwakeStatPackets/tickAwakeMP/awakeBlocksSkillLikeJava`；`startAwake` 先無條件清除既有 67 計時與圖示（Java `killSkillEffectTimer(SHAPE_CHANGE)`），已是 6894 外觀時不重複變身 |
| `internal/system/skill_self.go` | 185/190/195 為 `target=none`，實際走 `executeSelfSkill`；在最前面送 `S_DoActionGFX` 後交 `handleAwakeCast` |
| `internal/system/skill_buff.go` | 移除舊 yiwei 覺醒分支（含 190→169 Physical Power 連動，Java L1JTW 無此行為）；`removeBuffAndRevert` 對覺醒呼叫 `onAwakeRemoved`；`tickPlayerBuffsAt` 每 tick 呼叫 `tickAwakeMP` |
| `internal/system/skill.go` | `processSkill` 在冷卻檢查後、資源消耗前加入 1385 檢查；`ClearAllBuffsOnDeath` 跳過覺醒（Java 死亡保留）；`GMClearAllStatuses` 對覺醒呼叫 `onAwakeRemoved` |
| `internal/system/polymorph.go` | `DoPoly`：覺醒中變身非 6894 → 1384；`UndoPoly`：覺醒中且外觀為 6894 → 1384（對齊 `PolymorphEffect.cancelEffect`）；`UsePolyScroll`／`UseDirectPolyScroll`：覺醒中 → 1384 不消耗 |
| `internal/handler/enterworld.go` | 還原迴圈抽成 `restoreBuffRows`；`skipLegacyAwakeBuffRow` 跳過升級前殘留的 185/190/195 timed-buff 列（載入後 `DeleteByCharID` 清除） |
| `scripts/combat/buffs.lua` | 185 `max_hp=127, ac=-12`；190 `mr=30` 四屬性 `+30`；195 六屬性 `+5`；移除 exclusions（互斥由 1385 處理） |

設計：覺醒以 `ActiveBuff{TicksLeft:0}`（永久）承載，重用屬性還原、GM 清除、`BuffRowsFromPlayer` 不輸出（remainSec=0）與存檔剝除 buff 差值的既有機制；`AwakeSkillID()` 以 buff 存在判斷。

## 三、測試

- `internal/system/skill_awake_test.go`：三覺醒數值與還原、6894 變身與再施放解除（含不播放效果、解除仍消耗）、已是 6894 且帶 67 計時時啟動覺醒會清 67 且不送 1384、1385（其他覺醒／一般技能，資源不扣）、巴拉卡斯 184/189/194 放行、MP 每 20 tick 扣 8 與耗盡解除、死亡保留並暫停扣 MP、相消術不解除、GM 清除還原、1384（DoPoly／UndoPoly／卷軸不消耗）、覺醒清除既有變形術、不寫入 buff 存檔列、YAML 6894 cause/武器/可施法條件。
- `internal/handler/enterworld_awake_legacy_test.go`：舊 185/190/195 列不還原、不被誤判為覺醒，一般列照常還原。
- 執行：`go build ./...`、`go vet ./...`、`go test ./internal/system/ ./internal/handler/ ./internal/world/ ./internal/scripting/ ./internal/data/`（結果見提交回報）。
- Claude 回報上述 build、vet 與受影響套件測試通過；另將 `TestSkillClanShockStunNpcCasterExistingBuffSendsJavaPacketsOnly` 在未套用覺醒的 `f95af7d` 與本分支各執行 8 次，兩者各失敗 3 次。失敗斷言為收到 `S_SkillSound(4434)`，受既有隨機成功率影響；本批未修改該震暈測試或實作，後續需獨立修正其測試穩定性。

## 四、待實機驗證

1. 施放 185/190/195：人物外觀變 6894、狀態列數值（HP 上限／AC／MR／抗性／六維）變化、技能效果音效只在啟動時播放。
2. 覺醒中開技能視窗施放其他技能 → 1385；巴拉卡斯可放 184/189/194。
3. 覺醒中使用變形卷軸／NPC 變身／套裝變身 → 1384；卷軸不消耗。
4. 每 4 秒 MP -8，耗盡自動解除並回原外觀；再施放同一覺醒解除。
5. 死亡 → 復活：覺醒仍在、外觀 6894、MP 繼續扣；登出重登：覺醒消失、無殘留屬性（含升級前有舊 185/190/195 buff 列的角色）。
6. 持矛／弓／鎖鏈劍施放覺醒 → 武器被卸下（6894 weapon_equip=751）。
7. GM `.clearbuff` 可解除覺醒並還原外觀。

## 五、剩餘差異

- Java 變身魔杖（`C_ItemUSe:4590`）可對他人施放，覺醒目標為他人時給施術者 79。Go `usePolyMorphWand`（`item_use.go` 約 2060）原本就只允許對自己，目標為他人時直接回 79、不進 `DoPoly`；對自己施放時覺醒中由 `DoPoly` 回 1384，與 Java 一致。對他人變身未支援屬既有魔杖差異，非本任務範圍。
- Go `ClearAllBuffsOnDeath` 其餘 buff 的死亡清除策略（與 Java CANCELLATION 不同）不在本任務範圍，僅對覺醒加入例外。

## 六、第二批：GM 邊界（分支 `codex/java-awake-gm-boundary`，基準 `c95b4fd`）

Java 證據：
- `L1Awake.undoPoly`（`model/L1Awake.java:114-121`）與 `L1PolyMorph.undoPoly`（`model/L1PolyMorph.java:344-352`）皆只在 `!isDead()` 時送 `S_ChangeShape`，死亡時只改 `tempCharGfx`。
- Java 沒有 `.undopoly` 指令（`command/executor/` 僅 `L1Poly`、`L1AdvPoly*`）。GM `.poly`（`L1Poly` → `L1PolyMorph.doPoly(MORPH_BY_GM)`）直接呼叫 `doPoly`；`L1PolyMorph.doPoly/undoPoly` 本身沒有 `getAwakeSkillId` 檢查，1384 全在呼叫端（卷軸、NPC、套裝）。因此 GM 路徑不受覺醒守衛限制，且只改外觀、不呼叫 `L1Awake.stop`。

Go 變更：
| 檔案 | 內容 |
|---|---|
| `internal/system/polymorph.go` | 解除流程抽成 `undoPoly(player, broadcastShape)`；`UndoPoly` 維持 1384 守衛；新增 `GMUndoPoly`（無守衛、不停覺醒）與 `UndoAwakePoly`（死亡時不送 `S_ChangeShape`）；`DoPoly` 的覺醒守衛對 `PolyCauseGM` 放行；`applyPoly` 內部覆蓋既有變身改走原始 `undoPoly` |
| `internal/system/skill_awake.go` | `onAwakeRemoved` 改呼叫 `UndoAwakePoly` |
| `internal/handler/context.go` | `PolymorphManager` 介面加 `GMUndoPoly`、`UndoAwakePoly` |
| `internal/handler/gmcommand.go` | `.undopoly` 與 `.polygfx` 覆蓋既有變身改走 `GMUndoPoly` |
| `internal/system/skill_clan_shock_stun_test.go` | `TestSkillClanShockStunNpcCasterExistingBuffSendsJavaPacketsOnly` 固定 `rand.Seed(3)`：NPC 震暈成功率上限 90，未固定種子約一成走失敗分支不送 4434；種子 1、2、7 在目前亂數消耗順序下會命中失敗分支，3～6 命中成功分支。若日後實作改變亂數呼叫次數需重選種子 |

GM `.undopoly` 語義（依 Java）：只還原外觀，覺醒狀態與每 4 秒扣 MP 照舊；之後 `L1Awake.stop`（再施放／MP 耗盡／GM 清除）因外觀已非 6894 不再改外觀，仍還原屬性。

測試：`internal/system/skill_awake_gm_test.go`（GM 解除繞過守衛且覺醒續扣 MP、一般 `UndoPoly` 仍 1384、GM 來源 `DoPoly` 放行而魔法來源仍 1384、死亡／存活 GM 清除是否送 `S_ChangeShape`）、`internal/handler/gmcommand_undopoly_test.go`（實際 `HandleGMCommand` 路由 `.undopoly` 自己／他人與 `.polygfx` 皆走 `GMUndoPoly`、未變身不呼叫）。

實機補充：V-18 第 7 項延伸——對死亡的覺醒玩家下 `.clearbuff`，屍體不應閃動外觀，復活後外觀為本體；對覺醒玩家下 `.undopoly`，外觀回本體但 MP 仍每 4 秒扣 8，再施放同一覺醒可解除。
