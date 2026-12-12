# Eddy 靜態遊戲資料對照

比較 Eddy 的 `db/l1jtw_InnoDB.sql` 與本專案 `data/yaml`。僅解析表列模板，沒有執行 SQL 或連線資料庫。**未套用 Eddy 後續 migrations**，例如變身白名單、名稱與 NPC 位置的調整。實際部署資料、程式覆寫及客戶端顯示仍須另外驗證。

## 依識別鍵統計

同一鍵有多列時保留重複次數，忽略資料列排列順序。商店仍比較順序欄位。共同鍵分為比對欄位全同、只有名稱或註記不同、其他差異三類。其他差異包含筆數、數值、文字代碼與行為旗標。兩側鍵數不能直接推算玩家可使用的功能數。

| Eddy 表 | 鍵 | Eddy | Go | 僅 Eddy | 僅 Go | 全同 | 僅名稱或註記 | 其他差異 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| skills | skill_id | 253 | 741 | 0 | 488 | 239 | 4 | 10 |
| npc | npc_id | 3428 | 3459 | 0 | 31 | 705 | 0 | 2723 |
| mobskill | mob_id/act_no | 1006 | 4241 | 189 | 3424 | 0 | 0 | 817 |
| shop | npc_id/item_id | 2645 | 2645 | 1 | 1 | 2641 | 0 | 3 |
| droplist | mob_id/item_id | 10115 | 10145 | 0 | 30 | 10115 | 0 | 0 |
| drop_item | item_id | 76 | 76 | 0 | 0 | 76 | 0 | 0 |
| polymorphs | poly_id | 297 | 353 | 0 | 56 | 297 | 0 | 0 |
| weapon | item_id | 351 | 354 | 0 | 3 | 331 | 0 | 20 |
| weapon_skill | weapon_id | 25 | 25 | 0 | 0 | 25 | 0 | 0 |
| armor | item_id | 643 | 1744 | 45 | 1146 | 252 | 47 | 299 |
| armor_set | id | 63 | 63 | 0 | 0 | 61 | 2 | 0 |
| etcitem | item_id | 1998 | 2063 | 0 | 65 | 1926 | 10 | 62 |
| mapids | map_id | 637 | 735 | 1 | 99 | 373 | 28 | 235 |
| dungeon | src_map_id/src_x/src_y | 1648 | 1648 | 0 | 0 | 1648 | 0 | 0 |
| spawnlist | id | 6744 | 6744 | 0 | 0 | 6737 | 0 | 7 |
| spawnlist_npc | id | 2349 | 2349 | 0 | 0 | 2349 | 0 | 0 |
| spawnlist_door | id | 684 | 684 | 0 | 0 | 684 | 0 | 0 |
| door_gfxs | gfxid | 136 | 136 | 0 | 0 | 136 | 0 | 0 |

## 其他差異明細

欄數不含識別鍵。列出最多三個差異欄及其鍵數，欄位之間可重疊。範例依鍵排序，箭頭由 Eddy 指向 Go。

| 表 | 比對欄數 | 常見差異欄 | 範例 |
| --- | --- | --- | --- |
| skills | 30 | buff_duration × 4、cast_gfx × 2、target_to × 2 | 31 cast_gfx 2174 → 10701、僅 Go 4000 |
| npc | 33 | light_size × 1420、weak_attr × 1119、atk_magic_speed × 541 | 45008 weak_attr 2 → 0、僅 Go 45204 |
| mobskill | 21 | trigger_random × 817、trigger_range × 817、act_id × 679 | 45039/0 mp_consume 7 → 0、僅 Eddy 45099/0、僅 Go 2376/0 |
| shop | 4 | order × 3 | 81012/120011 order 41 → 40、僅 Eddy 81012/21108、僅 Go 81016/21108 |
| droplist | 4 | — | 僅 Go 111532/40074 |
| drop_item | 3 | — | — |
| polymorphs | 6 | — | 僅 Go 52 |
| weapon | 37 | can_be_damaged × 20 | 12 can_be_damaged 1 → 0、僅 Go 850 |
| weapon_skill | 11 | — | — |
| armor | 39 | safe_enchant × 204、add_hp × 73、ac × 64 | 20009 ac -2 → -3、僅 Eddy 20086、僅 Go 20271 |
| armor_set | 24 | — | — |
| etcitem | 23 | delay_effect × 42、itemdesc_id × 16、use_type × 2 | 40006 use_type normal → spell_1、僅 Go 39007 |
| mapids | 18 | teleportable × 197、penalty × 39、painwand × 28 | 5 teleportable 0 → 1、僅 Eddy 5166、僅 Go 260 |
| dungeon | 5 | — | — |
| spawnlist | 19 | min_respawn_delay × 7、max_respawn_delay × 7、respawn_screen × 7 | 1300001 min_respawn_delay 0 → 20 |
| spawnlist_npc | 10 | — | — |
| spawnlist_door | 7 | — | — |
| door_gfxs | 4 | — | — |

## 範圍及換算

- 生怪只取兩張來源表中數量大於零的列，分別對應 `mob` 和 `npc`。Go 另有 54 列 `spawn_extra_list.yaml`，不計入兩表。
- 欄名比對忽略大小寫及底線，其他對照見腳本的 TABLES。交易旗標按 Eddy ItemTable 換算，trade 為 0 時可交易。不死系只比對是否為不死系，沒有驗證細分類。防具 grade 缺省按 Go 載入規則取 -1，其餘缺省數值與旗標取 0。地圖只比對模板，未比對地形檔。
- 下表列出未納入比對的 Eddy 欄位。Go 特有欄位也不計分。

| 表 | 未比對的 Eddy 欄位 |
| --- | --- |
| npc | note、alt_atk_speed、paralysis_atk、agrososc、agrocoi、agrogfxid1、agrogfxid2、picupitem、digestitem、bravespeed、hprinterval、hpr、mprinterval、mpr、teleport、randomlevel、randomhp、randommp、randomac、randomexp、randomlawful、damage_reduction、doppel、IsTU、IsErase、bowActId、transform_id、transform_gfxid、amount_fixed、change_head、hascastle、spawnlist_door、count_map |
| polymorphs | id |
| weapon | unidentified_name_id、identified_name_id、haste_item、double_dmg_chance、magicdmgmodifier、cant_delete、max_use_time |
| weapon_skill | gfx_id、gfx_id_target |
| armor | unidentified_name_id、identified_name_id、damage_reduction、cant_delete、max_use_time、defense_water、defense_wind、defense_fire、defense_earth、regist_stun、regist_stone、regist_sleep、regist_freeze、regist_sustain、regist_blind |
| etcitem | unidentified_name_id、identified_name_id、cant_delete、can_seal、save_at_once |
| spawnlist | location |
| spawnlist_npc | location |
| spawnlist_door | location |

以 Python 3.10 以上及 PyYAML 在專案根目錄執行 `python tools/audit_eddy_content.py` 可重建本檔。可用 `--sql` 指定另一份相同格式的靜態模板匯出檔。
