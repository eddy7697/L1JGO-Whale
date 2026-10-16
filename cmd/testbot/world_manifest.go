package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
)

// worldManifest 是 world 情境的完整設定（schema v1）。
// 由 fixture 產生器輸出，testbot 只讀不改；所有玩法數值皆可在此覆寫。
type worldManifest struct {
	SchemaVersion int `json:"schema_version"`

	// 帳號：actor index i 對應帳號 AccountPrefix + 三位數 (AccountStart+i)。
	AccountPrefix string `json:"account_prefix"`
	AccountStart  int    `json:"account_start"`
	// PasswordEnv 指定密碥所在環境變數；空字串時沿用 -password 或 L1JGO_BOT_PASSWORD。
	PasswordEnv string `json:"password_env,omitempty"`

	// ThinkTimeMS 各角色兩次操作之間的理想間隔（毫秒，均勻抽樣 [min,max]）。
	// 鍵：pve / move / npc / trade / warehouse / social。缺省值見 defaultThinkTimes。
	ThinkTimeMS map[string][2]int `json:"think_time_ms"`

	Pace   worldPace   `json:"pace"`
	Items  worldItems  `json:"items"`
	Skills worldSkills `json:"skills"`
	// SLO 可覆寫各操作的 p95/p99 目標；報告與 capacity 判定均使用此目標。
	SLO worldSLO `json:"slo,omitempty"`

	// MobTemplates 供 PvE actor 辨識可攻擊目標（以 S_PUT_OBJECT 的 gfx 比對）。
	MobTemplates []worldMob `json:"mob_templates"`
	// Npcs 為 actor 引用的固定 NPC（索引即 actor 欄位 shop_npc / sell_npc / warehouse_npc）。
	Npcs []worldNpc `json:"npcs"`
	// Actors 必須以 index 0..n-1 連續排列。
	Actors []worldActor `json:"actors"`
}

// worldPace 合法遊戲節奏下限；bot 不會比這些值更快送出同類封包。
type worldPace struct {
	MoveStepMS       int `json:"move_step_ms"`        // 同一角色兩步最小間隔（預設 200）
	AttackIntervalMS int `json:"attack_interval_ms"`  // 兩次近戰最小間隔（預設 1300，對應 atk_speed 1320）
	CastIntervalMS   int `json:"cast_interval_ms"`    // 兩次施法最小間隔（預設 1500；另受技能 reuse_delay）
	PotionIntervalMS int `json:"potion_interval_ms"`  // 兩次喝水最小間隔（預設 1000）
	PotionDelayMS    int `json:"potion_delay_ms"`     // 伺服器治癒藥水使用延遲（預設 500；etcitem 40010 delay_time，自伺服器處理時間起算）
	// 伺服器全域施法冷卻（PlayerInfo.SkillDelayUntil，自伺服器處理時間起算，攻擊與治療共用）：
	// CastReuseAttackMS 預設 1000（skill_list.yaml 技能 10 reuse_delay=0 → system/skill.go 以 1000ms 代入）；
	// CastReuseHealMS 預設 10（技能 1 初級治癒術 reuse_delay=10）。改用其他技能時依 skill_list.yaml 設定。
	CastReuseAttackMS int `json:"cast_reuse_attack_ms"`
	CastReuseHealMS   int `json:"cast_reuse_heal_ms"`
	MaxPacketsPerSec int `json:"max_packets_per_sec"` // 每連線送出上限（預設 20；伺服器 60 即斷線）
	HealBelowPercent int `json:"heal_below_percent"`  // PvE 血量低於此百分比先補血（預設 50）
}

// worldItems 操作使用的物品 ID 與數量。
type worldItems struct {
	Gold       int32 `json:"gold"`        // 預設 40308
	HealPotion int32 `json:"heal_potion"` // 預設 40010；PvE 補血與自丟自撿用

	ShopBuy      int32 `json:"shop_buy"`       // NPC 購買物品（預設 40010）
	ShopBuyQty   int32 `json:"shop_buy_qty"`   // 每次購買數量（預設 1）
	ShopBuyPrice int32 `json:"shop_buy_price"` // S_SELL_LIST 顯示的列表單價（70008 為 37）；實際扣款另加稅，見 shopPaymentForListPrice
	// ShopSell 為 0 時略過賣出並在報告標「未覆蓋」；需 actor 的 sell_npc 指向有收購清單的 NPC。
	// 收購價無稅：金幣增加 = shop_sell_price × shop_sell_qty。
	ShopSell      int32 `json:"shop_sell,omitempty"`
	ShopSellQty   int32 `json:"shop_sell_qty,omitempty"`
	ShopSellPrice int32 `json:"shop_sell_price,omitempty"`

	TradeItem  int32 `json:"trade_item"`  // 預設 40010
	TradeCount int32 `json:"trade_count"` // 預設 5
	TradeGold  int32 `json:"trade_gold"`  // 預設 1000

	WhItem  int32 `json:"wh_item"`  // 預設 40010
	WhCount int32 `json:"wh_count"` // 預設 5
	WhFee   int32 `json:"wh_fee"`   // 領出手續費（預設 30）

	// 換裝：兩把可裝備武器，npc 角色交替裝備。0 表示略過換裝。
	SwapWeaponA int32 `json:"swap_weapon_a,omitempty"`
	SwapWeaponB int32 `json:"swap_weapon_b,omitempty"`

	// 傳送：傳送卷軸（預設 40100）搭配角色書籤。協定 C_USE_ITEM 164
	// [D scrollObjID][H mapID][D bookmarkID]，伺服器以 characters.bookmarks JSONB 的 id 查座標。
	// move 角色每 TeleportEvery 步用 actor.bookmark_out 傳出，下一次用 actor.bookmark_home 傳回。
	// TeleportScroll 為 0 或 actor 未設書籤時不做傳送。
	TeleportScroll int32 `json:"teleport_scroll,omitempty"`
	TeleportEvery  int   `json:"teleport_every,omitempty"` // 預設 400 步（約 2 分鐘一次）

	// LootCleanupSlack：PvE 背包格數超過「起始格數 + 此值」時，以 C_DESTROY_ITEM 真實封包
	// 銷毀起始庫存沒有的掉落物（非保留物品），記為 destroy_loot 資產事件。預設 20。
	LootCleanupSlack int `json:"loot_cleanup_slack,omitempty"`

	// 長測補給：PvE 治癒藥水低於 RestockBelow 時，向 actor.shop_npc 的商人以真實購買補到 RestockTo
	// （每次最多 RestockBatch 瓶，負重達 45% 即停）。金幣不足、商人不在視野、商店無貨都記 resource 事件。
	// 預設 20 / 60 / 20；RestockBelow 為 0 時停用。
	RestockBelow int32 `json:"restock_below"`
	RestockTo    int32 `json:"restock_to"`
	RestockBatch int32 `json:"restock_batch"`
}

// worldSkills 施法技能 ID（需 fixture 寫入 known_spells）。
// MP 不足時 PvE 記錄資源狀態並改近戰，等自然回魔，不重複失敗施法。
type worldSkills struct {
	Heal   int32 `json:"heal"`             // 預設 1 初級治癒術
	Attack int32 `json:"attack,omitempty"` // 0 表示 PvE 只用近戰；法師建議 10 力量魔箭
}

// worldSLO 第一階段 p95/p99 目標（毫秒），key 為操作名；缺省見 defaultWorldSLO。
type worldSLO map[string][2]float64

type worldMob struct {
	NpcID    int32  `json:"npc_id"`
	GfxID    uint16 `json:"gfx_id"`
	NameID   string `json:"name_id,omitempty"`
	RespawnS int    `json:"respawn_s,omitempty"`
}

type worldNpc struct {
	SpawnID int32  `json:"spawn_id,omitempty"` // fixture identity metadata; ObjectID remains the runtime target
	Role    string `json:"role"`               // merchant / warehouse
	NpcID   int32  `json:"npc_id"`
	GfxID   uint16 `json:"gfx_id"`
	MapID   int16  `json:"map_id"`
	X       int32  `json:"x"`
	Y       int32  `json:"y"`
	// ObjectID 可選：由 runner 以 fixture spawn_id 綁定後寫入 bound manifest 的伺服器 objectID。
	// >0 時解析／驗證只認這個 ID（且仍須可見、gfx／座標／地圖／距離相符），不退回同 gfx 其他 ID；0 走精確座標路徑。
	ObjectID int32 `json:"object_id,omitempty"`
	// CastleTaxRate 該 NPC 所在城堡區的稅率（0..50，無城堡為 0）。
	// 購買實際扣款 = 列表價×數量 + 列表價×數量×稅率/100 + 列表價×數量×15/100（整數除法，Java L1TaxCalculator）。
	CastleTaxRate int32 `json:"castle_tax_rate,omitempty"`
}

// shopPaymentForListPrice 依伺服器稅制計算一次購買的實際扣款。
func shopPaymentForListPrice(listPrice, qty, castleTaxRate int32) int64 {
	cost := int64(listPrice) * int64(qty)
	castleTax := cost * int64(castleTaxRate) / 100
	warTax := cost * 15 / 100
	return cost + castleTax + warTax
}

type worldLoc struct {
	MapID int16 `json:"map_id"`
	X     int32 `json:"x"`
	Y     int32 `json:"y"`
}

// worldActor 單一 bot 的出生點與角色。
type worldActor struct {
	Index   int    `json:"index"`
	Role    string `json:"role"` // pve / move / npc / trade / warehouse / social
	MapID   int16  `json:"map_id"`
	X       int32  `json:"x"`
	Y       int32  `json:"y"`
	Heading byte   `json:"heading"`
	Hotspot bool   `json:"hotspot"`

	// ObserverIndex：接收本 actor 廣播（移動／攻擊／施法／聊天）的另一位 actor，
	// 必須同圖且 Chebyshev 距離 <= 15（留 5 格移動餘裕）。
	ObserverIndex int `json:"observer_index"`
	// PartnerIndex：trade 必填且互指；social 必填（可為任意角色，對方自動回覆組隊邀請）。
	PartnerIndex *int `json:"partner_index,omitempty"`

	// 指向 Npcs 的索引；npc 角色需 ShopNpc，warehouse 角色需 WarehouseNpc。-1 表示無。
	ShopNpc      int `json:"shop_npc"`
	SellNpc      int `json:"sell_npc"`
	WarehouseNpc int `json:"warehouse_npc"`

	// 書籤傳送（僅 move 角色且 items.teleport_scroll != 0 時使用）：
	// BookmarkOut / BookmarkHome 為 characters.bookmarks JSONB 中的 id；
	// TeleportTo 為 out 書籤座標（驗證落點），home 書籤應為出生點。
	// fixture 範例：[{"id":1,"name":"out","x":32200,"y":32200,"map_id":4},{"id":2,"name":"home","x":32020,"y":32020,"map_id":4}]
	BookmarkOut  int32     `json:"bookmark_out,omitempty"`
	BookmarkHome int32     `json:"bookmark_home,omitempty"`
	TeleportTo   *worldLoc `json:"teleport_to,omitempty"`
}

const (
	roleWorldPvE       = "pve"
	roleWorldMove      = "move"
	roleWorldNpc       = "npc"
	roleWorldTrade     = "trade"
	roleWorldWarehouse = "warehouse"
	roleWorldSocial    = "social"
)

var worldRoles = []string{roleWorldPvE, roleWorldMove, roleWorldNpc, roleWorldTrade, roleWorldWarehouse, roleWorldSocial}

// defaultThinkTimes 預設理想間隔（毫秒）。
var defaultThinkTimes = map[string][2]int{
	roleWorldPvE:       {1200, 2500},
	roleWorldMove:      {200, 400},
	roleWorldNpc:       {3000, 8000},
	roleWorldTrade:     {5000, 15000},
	roleWorldWarehouse: {8000, 20000},
	roleWorldSocial:    {4000, 12000},
}

// worldObserverMaxDist 出生點與 observer 的最大距離（伺服器視野 20 格，留移動餘裕）。
const worldObserverMaxDist = 15

// defaultWorldSLO 第一階段 loopback 目標：移動／攻擊／施法受理 50/100，道具 100/200，
// 經濟最後確認 200/500，登入／轉圖 1000/2000（毫秒，p95/p99）。
var defaultWorldSLO = worldSLO{
	"move": {50, 100}, "attack": {50, 100}, "cast_attack": {50, 100}, "cast_heal": {50, 100},
	"potion": {100, 200}, "equip": {100, 200}, "drop": {100, 200}, "pickup": {100, 200},
	"shop_buy": {200, 500}, "shop_sell": {200, 500}, "trade": {200, 500}, "trade_confirm": {200, 500},
	"warehouse_deposit": {200, 500}, "warehouse_withdraw": {200, 500}, "warehouse_cycle": {200, 500},
	"chat": {50, 100}, "party_invite": {200, 500}, "party_leave": {200, 500},
	"login": {1000, 2000}, "teleport": {1000, 2000}, "death_restart": {1000, 2000},
}

// loadWorldManifest 讀取並驗證 manifest；填入預設值。
func loadWorldManifest(path string) (*worldManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("讀取 manifest 失敗: %w", err)
	}
	var m worldManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("解析 manifest 失敗: %w", err)
	}
	if err := m.applyDefaults(); err != nil {
		return nil, err
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

func (m *worldManifest) applyDefaults() error {
	if m.SchemaVersion != 1 {
		return fmt.Errorf("schema_version 必須為 1，收到 %d", m.SchemaVersion)
	}
	if m.AccountPrefix == "" {
		m.AccountPrefix = "world"
	}
	if m.ThinkTimeMS == nil {
		m.ThinkTimeMS = map[string][2]int{}
	}
	for role, def := range defaultThinkTimes {
		if _, ok := m.ThinkTimeMS[role]; !ok {
			m.ThinkTimeMS[role] = def
		}
	}
	p := &m.Pace
	setDefaultInt(&p.MoveStepMS, 200)
	setDefaultInt(&p.AttackIntervalMS, 1300)
	setDefaultInt(&p.CastIntervalMS, 1500)
	setDefaultInt(&p.PotionIntervalMS, 1000)
	setDefaultInt(&p.PotionDelayMS, 500)
	setDefaultInt(&p.CastReuseAttackMS, 1000)
	setDefaultInt(&p.CastReuseHealMS, 10)
	setDefaultInt(&p.MaxPacketsPerSec, 20)
	setDefaultInt(&p.HealBelowPercent, 50)
	it := &m.Items
	setDefaultInt32(&it.Gold, 40308)
	setDefaultInt32(&it.HealPotion, 40010)
	setDefaultInt32(&it.ShopBuy, 40010)
	setDefaultInt32(&it.ShopBuyQty, 1)
	setDefaultInt32(&it.ShopBuyPrice, 37)
	setDefaultInt32(&it.TradeItem, 40010)
	setDefaultInt32(&it.TradeCount, 5)
	setDefaultInt32(&it.TradeGold, 1000)
	setDefaultInt32(&it.WhItem, 40010)
	setDefaultInt32(&it.WhCount, 5)
	setDefaultInt32(&it.WhFee, 30)
	if it.ShopSell != 0 {
		setDefaultInt32(&it.ShopSellQty, 1)
	}
	setDefaultInt(&it.TeleportEvery, 400)
	setDefaultInt(&it.LootCleanupSlack, 20)
	setDefaultInt32(&it.RestockBelow, 20)
	setDefaultInt32(&it.RestockTo, 60)
	setDefaultInt32(&it.RestockBatch, 20)
	if m.SLO == nil {
		m.SLO = worldSLO{}
	}
	for k, v := range defaultWorldSLO {
		if _, ok := m.SLO[k]; !ok {
			m.SLO[k] = v
		}
	}
	setDefaultInt32(&m.Skills.Heal, 1)
	for i := range m.Actors {
		a := &m.Actors[i]
		// shop_npc 對 npc 與 pve（補給）角色都有意義；0 是合法索引，所以只替其他角色把省略值轉為 -1。
		// pve 不需補給商人時請明確寫 -1。
		if a.ShopNpc == 0 && a.Role != roleWorldNpc && a.Role != roleWorldPvE {
			a.ShopNpc = -1
		}
		if a.SellNpc == 0 && (a.Role != roleWorldNpc || it.ShopSell == 0) {
			a.SellNpc = -1
		}
		if a.WarehouseNpc == 0 && a.Role != roleWorldWarehouse {
			a.WarehouseNpc = -1
		}
	}
	return nil
}

func (m *worldManifest) validate() error {
	var errs []string
	add := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }

	for role, rng := range m.ThinkTimeMS {
		if !containsString(worldRoles, role) {
			add("think_time_ms 未知角色 %q", role)
		}
		if rng[0] <= 0 || rng[1] < rng[0] {
			add("think_time_ms[%s] 需 0 < min <= max，收到 %v", role, rng)
		}
	}
	if m.Pace.MaxPacketsPerSec <= 0 || m.Pace.MaxPacketsPerSec > 50 {
		add("pace.max_packets_per_sec 需在 1..50（伺服器 60 即斷線）")
	}
	if m.Pace.MoveStepMS < 100 {
		add("pace.move_step_ms 不可低於 100")
	}
	if m.Pace.AttackIntervalMS < 800 {
		add("pace.attack_interval_ms 不可低於 800")
	}
	if m.Pace.HealBelowPercent < 1 || m.Pace.HealBelowPercent > 95 {
		add("pace.heal_below_percent 需在 1..95")
	}
	it := m.Items
	if it.TradeCount <= 0 || it.TradeGold <= 0 || it.WhCount <= 0 || it.WhFee < 0 || it.ShopBuyQty <= 0 || it.ShopBuyPrice < 0 {
		add("items 數量／金額必須為正")
	}
	if (it.SwapWeaponA == 0) != (it.SwapWeaponB == 0) {
		add("items.swap_weapon_a / swap_weapon_b 須同時設定或同時為 0")
	}
	for i, a := range m.Actors {
		if (a.BookmarkOut == 0) != (a.BookmarkHome == 0) || (a.BookmarkOut != 0 && a.TeleportTo == nil) {
			add("actors[%d] bookmark_out / bookmark_home / teleport_to 須同時設定或同時省略", i)
		}
		if a.BookmarkOut != 0 && it.TeleportScroll == 0 {
			add("actors[%d] 設定書籤但 items.teleport_scroll 為 0", i)
		}
	}
	if it.ShopSell != 0 && (it.ShopSellQty <= 0 || it.ShopSellPrice <= 0) {
		add("items.shop_sell 設定時需 shop_sell_qty / shop_sell_price > 0")
	}
	if it.RestockBelow > 0 && (it.RestockTo <= it.RestockBelow || it.RestockBatch <= 0 || it.ShopBuy != it.HealPotion) {
		add("items.restock_to 須大於 restock_below、restock_batch > 0，且 shop_buy 須為治癒藥水")
	}
	if len(m.Actors) == 0 {
		add("actors 不可為空")
	}
	for i, n := range m.Npcs {
		if n.Role != "merchant" && n.Role != "warehouse" {
			add("npcs[%d].role 須為 merchant 或 warehouse", i)
		}
		if n.GfxID == 0 || n.NpcID == 0 {
			add("npcs[%d] 需 npc_id 與 gfx_id", i)
		}
		if n.CastleTaxRate < 0 || n.CastleTaxRate > 50 {
			add("npcs[%d].castle_tax_rate 需在 0..50", i)
		}
	}
	for i, mob := range m.MobTemplates {
		if mob.GfxID == 0 || mob.NpcID == 0 {
			add("mob_templates[%d] 需 npc_id 與 gfx_id", i)
		}
	}

	byIndex := map[int]*worldActor{}
	roleCount := map[string]int{}
	for i := range m.Actors {
		a := &m.Actors[i]
		if a.Index != i {
			add("actors[%d].index 必須為 %d（需連續），收到 %d", i, i, a.Index)
		}
		if _, dup := byIndex[a.Index]; dup {
			add("actors index %d 重複", a.Index)
		}
		byIndex[a.Index] = a
		if !containsString(worldRoles, a.Role) {
			add("actors[%d].role 未知 %q", i, a.Role)
		}
		roleCount[a.Role]++
		if a.Heading > 7 {
			add("actors[%d].heading 需 0..7", i)
		}
	}
	for i := range m.Actors {
		a := &m.Actors[i]
		obs, ok := byIndex[a.ObserverIndex]
		switch {
		case !ok:
			add("actors[%d].observer_index %d 不存在", i, a.ObserverIndex)
		case obs.Index == a.Index:
			add("actors[%d].observer_index 不可指向自己", i)
		case obs.MapID != a.MapID || chebyshev(obs.X, obs.Y, a.X, a.Y) > worldObserverMaxDist:
			add("actors[%d] 與 observer %d 須同圖且距離 <= %d", i, obs.Index, worldObserverMaxDist)
		}
		switch a.Role {
		case roleWorldTrade, roleWorldSocial:
			if a.PartnerIndex == nil {
				add("actors[%d] 角色 %s 需 partner_index", i, a.Role)
				continue
			}
			p, ok := byIndex[*a.PartnerIndex]
			if !ok || p.Index == a.Index {
				add("actors[%d].partner_index 無效", i)
				continue
			}
			if p.MapID != a.MapID || chebyshev(p.X, p.Y, a.X, a.Y) > 2 {
				add("actors[%d] 與 partner %d 須同圖且距離 <= 2", i, p.Index)
			}
			if a.Role == roleWorldTrade {
				if p.Role != roleWorldTrade || p.PartnerIndex == nil || *p.PartnerIndex != a.Index {
					add("actors[%d] trade 的 partner %d 必須也是 trade 並互指", i, p.Index)
				}
			}
		case roleWorldNpc:
			if a.ShopNpc < 0 || a.ShopNpc >= len(m.Npcs) || m.Npcs[a.ShopNpc].Role != "merchant" {
				add("actors[%d] npc 角色需有效 shop_npc（merchant）", i)
			} else if n := m.Npcs[a.ShopNpc]; n.MapID != a.MapID || chebyshev(n.X, n.Y, a.X, a.Y) > worldObserverMaxDist {
				add("actors[%d] 與 shop_npc 須同圖且距離 <= %d", i, worldObserverMaxDist)
			}
			if m.Items.ShopSell != 0 {
				if a.SellNpc < 0 || a.SellNpc >= len(m.Npcs) || m.Npcs[a.SellNpc].Role != "merchant" {
					add("actors[%d] items.shop_sell 設定時需有效 sell_npc", i)
				}
			}
		case roleWorldWarehouse:
			if a.WarehouseNpc < 0 || a.WarehouseNpc >= len(m.Npcs) || m.Npcs[a.WarehouseNpc].Role != "warehouse" {
				add("actors[%d] warehouse 角色需有效 warehouse_npc", i)
			} else if n := m.Npcs[a.WarehouseNpc]; n.MapID != a.MapID || chebyshev(n.X, n.Y, a.X, a.Y) > worldObserverMaxDist {
				add("actors[%d] 與 warehouse_npc 須同圖且距離 <= %d", i, worldObserverMaxDist)
			}
		case roleWorldPvE:
			if len(m.MobTemplates) == 0 {
				add("actors[%d] pve 角色需 mob_templates", i)
			}
			if a.ShopNpc >= 0 {
				if a.ShopNpc >= len(m.Npcs) || m.Npcs[a.ShopNpc].Role != "merchant" {
					add("actors[%d] pve 的 shop_npc（補給商人）需指向 merchant", i)
				} else if n := m.Npcs[a.ShopNpc]; n.MapID != a.MapID || chebyshev(n.X, n.Y, a.X, a.Y) > worldObserverMaxDist {
					add("actors[%d] 與補給商人須同圖且距離 <= %d", i, worldObserverMaxDist)
				}
			}
		}
	}
	if roleCount[roleWorldTrade]%2 != 0 {
		add("trade 角色數必須為偶數（兩兩互指）")
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		if len(errs) > 20 {
			errs = append(errs[:20], fmt.Sprintf("...共 %d 個錯誤", len(errs)))
		}
		return errors.New("manifest 驗證失敗:\n  " + joinLines(errs))
	}
	return nil
}

// thinkRange 回傳角色的理想間隔範圍。
func (m *worldManifest) thinkRange(role string) [2]int {
	if r, ok := m.ThinkTimeMS[role]; ok {
		return r
	}
	return defaultThinkTimes[role]
}

// roleCounts 回傳各角色人數（供報告）。
func (m *worldManifest) roleCounts() map[string]int {
	out := map[string]int{}
	for _, a := range m.Actors {
		out[a.Role]++
	}
	return out
}

// mobGfx 回傳 PvE 可攻擊的 gfx 集合。
func (m *worldManifest) mobGfx() map[uint16]bool {
	out := map[uint16]bool{}
	for _, mob := range m.MobTemplates {
		out[mob.GfxID] = true
	}
	return out
}

func chebyshev(x1, y1, x2, y2 int32) int32 {
	dx, dy := x1-x2, y1-y2
	if dx < 0 {
		dx = -dx
	}
	if dy < 0 {
		dy = -dy
	}
	if dy > dx {
		return dy
	}
	return dx
}

func setDefaultInt(v *int, def int) {
	if *v == 0 {
		*v = def
	}
}

func setDefaultInt32(v *int32, def int32) {
	if *v == 0 {
		*v = def
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func joinLines(lines []string) string {
	out := ""
	for i, l := range lines {
		if i > 0 {
			out += "\n  "
		}
		out += l
	}
	return out
}

// exampleWorldManifest 回傳最小可用範例（供 -world-manifest-example 輸出與測試）。
func exampleWorldManifest() *worldManifest {
	ptr := func(v int) *int { return &v }
	m := &worldManifest{
		SchemaVersion: 1,
		AccountPrefix: "world",
		MobTemplates:  []worldMob{{NpcID: 45009, GfxID: 56, NameID: "$59", RespawnS: 10}},
		Npcs: []worldNpc{
			{Role: "merchant", NpcID: 70008, GfxID: 118, MapID: 4, X: 32030, Y: 32040},
			{Role: "warehouse", NpcID: 60001, GfxID: 10669, MapID: 4, X: 32030, Y: 32042},
		},
		Actors: []worldActor{
			{Index: 0, Role: roleWorldPvE, MapID: 4, X: 32020, Y: 32020, Heading: 2, Hotspot: true, ObserverIndex: 1, ShopNpc: -1, SellNpc: -1, WarehouseNpc: -1},
			{Index: 1, Role: roleWorldMove, MapID: 4, X: 32022, Y: 32020, Heading: 6, Hotspot: true, ObserverIndex: 0, ShopNpc: -1, SellNpc: -1, WarehouseNpc: -1},
			{Index: 2, Role: roleWorldTrade, MapID: 4, X: 32020, Y: 32030, Heading: 2, ObserverIndex: 3, PartnerIndex: ptr(3), ShopNpc: -1, SellNpc: -1, WarehouseNpc: -1},
			{Index: 3, Role: roleWorldTrade, MapID: 4, X: 32021, Y: 32030, Heading: 6, ObserverIndex: 2, PartnerIndex: ptr(2), ShopNpc: -1, SellNpc: -1, WarehouseNpc: -1},
			{Index: 4, Role: roleWorldNpc, MapID: 4, X: 32030, Y: 32038, Heading: 4, ObserverIndex: 5, ShopNpc: 0, SellNpc: -1, WarehouseNpc: -1},
			{Index: 5, Role: roleWorldWarehouse, MapID: 4, X: 32031, Y: 32038, Heading: 4, ObserverIndex: 4, ShopNpc: -1, SellNpc: -1, WarehouseNpc: 1},
			// social 的 partner 可為任意角色，但須相鄰 <= 2 格並由對方自動回覆組隊邀請。
			{Index: 6, Role: roleWorldSocial, MapID: 4, X: 32040, Y: 32020, Heading: 2, ObserverIndex: 7, PartnerIndex: ptr(7), ShopNpc: -1, SellNpc: -1, WarehouseNpc: -1},
			{Index: 7, Role: roleWorldPvE, MapID: 4, X: 32041, Y: 32020, Heading: 6, ObserverIndex: 6, ShopNpc: -1, SellNpc: -1, WarehouseNpc: -1},
		},
	}
	_ = m.applyDefaults()
	return m
}
