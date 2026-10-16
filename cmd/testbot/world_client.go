package main

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/l1jgo/server/internal/net/packet"
)

// world 情境額外使用的 opcode。
const (
	opWorldAttack    = packet.S_OPCODE_ATTACK           // 30
	opWorldMana      = packet.S_OPCODE_MANA_POINT       // 33
	opWorldHP        = packet.S_OPCODE_HIT_POINT        // 225
	opWorldAction    = packet.S_OPCODE_ACTION           // 158
	opWorldEffect    = packet.S_OPCODE_EFFECT           // 55
	opWorldHPMeter   = packet.S_OPCODE_HP_METER         // 237
	opWorldSay       = packet.S_OPCODE_SAY              // 81
	opWorldMapID     = packet.S_OPCODE_WORLD            // 206
	opWorldCharSync  = packet.S_OPCODE_CHARSYNACK       // 64
	opWorldItemDesc  = packet.S_OPCODE_CHANGE_ITEM_DESC // 100
	opWorldSellList  = packet.S_OPCODE_SELL_LIST        // 70
	opWorldBuyList   = packet.S_OPCODE_SHOP_SELL_LIST   // 65
	opWorldRemoveObj = packet.S_OPCODE_REMOVE_OBJECT    // 120
	opWorldExp       = packet.S_OPCODE_EXP              // 113
	opWorldStatus    = packet.S_OPCODE_STATUS           // 8 S_OwnCharStatus
)

const (
	actionCodeDie     = 8
	partyInviteYN     = 953
	partyInviteAutoYN = 954
)

// pktWaiter 是一次性的封包等待：dispatcher 收到符合 pred 的封包時送入 ch。
type pktWaiter struct {
	id   uint64
	pred func(*ReceivedPacket) bool
	ch   chan *ReceivedPacket
	done atomic.Bool
}

// worldClient 以單一 dispatcher goroutine 消耗 botClient.packets：
// 每個封包只被讀取一次，先更新狀態，再分發給所有符合條件的等待者。
// actor 與 observer 都透過 expect/wait 取包，不會互相競爭讀取。
type worldClient struct {
	*botClient
	actor *worldActor

	sendMu      sync.Mutex
	ppsMax      int
	ppsSecond   int64
	ppsCount    int
	sentTotal   atomic.Int64
	throttledNs atomic.Int64 // sendPkt 本地節流累計睡眠（奈秒）

	stateMu              sync.Mutex
	waiters              map[uint64]*pktWaiter
	nextWait             uint64
	hp, maxHP, mp, maxMP int32
	posX, posY           int32
	mapID                int16
	heading              byte
	dead                 bool
	deadNpcs             map[int32]bool
	equipped             map[int32]bool      // 已裝備物件 ID（S_EquipmentSlot）
	weight242            byte                // 伺服器負重條（0..242），來自 S_OwnCharStatus 與 S_PacketBox(10)
	attackers            map[int32]time.Time // 最近攻擊自己的 NPC → 最後一次 S_ATTACK 時間
	hpIncreaseSeq        int64               // S_HIT_POINT 數值高於前一值的次數
	potionAckAt          time.Time           // 上一次喝水的成功證據（該堆疊數量更新／移除）到達時間；失敗不記
	castAckAt            time.Time           // 上一次施法受理（MP 下降）到達時間；未受理／逾時不記
	castAckDelay         time.Duration       // 該次施法技能的伺服器冷卻（攻擊與治療共用同一冷卻）
	assetSeq             uint64              // 資產事件單調序號（stateMu 下遞增）；快照基準與增額歸屬以序號判界，不用時間戳

	// 掉落證據：正向背包變動若不是已知取得操作（購買／撿取／領出／交易／賣出），必須與
	// msg 143（本人撿獲）或 msg 813（隊伍分配且 playerName 為自己）解析出的物品／數量配對。
	pendingGains     []gainRecord // 尚未配對的正向變動
	lootCredits      []lootRecord // 尚未配對的掉落訊息
	lootMatched      []gainRecord // 已配對（保留增額自身的提交序號，供購買期間的 credit 判定）
	unmatchedGains   int64        // 到期仍無證據的正向變動（最終核對必 fail）
	unmatchedLoot    int64        // 無對應背包變動的掉落訊息
	lastOverweightAt time.Time    // 最近收到 msg 110／316／82（超重拒絕）的時間
	recent           []*ReceivedPacket
	// tradeInvites：最近收到的交易邀請（S_Message_YN 252）有界小環，只在 trade 逾時診斷時由 runner 掃描，
	// 用來回答「YN 實際發給了誰」（伺服器 findFaceToFace 沒有 targetID，疊格第三者可能被選中）。
	tradeInvites []tradeInvite
	// objCount 以 objectID 追蹤背包數量，用於計算資產事件 delta。
	objCount map[int32]invShadow

	healTrackMu    sync.Mutex
	healTrack      *healTrack   // 單一在途的旁觀者觀察
	currentOp      atomic.Value // string
	opThrottleMark atomic.Int64 // 目前操作開始時的節流累計，供 slow 事件計算本次節流時間
	ledger         *assetLedgerWorld
	// acquisitions：不需掉落證據的 (op, item) 正向變動（由 runner 依 manifest 設定）。
	acquisitions map[acqKey]bool
	autoParty    bool

	dispatchDone chan struct{}
	dispatched   atomic.Int64
}

type invShadow struct {
	itemID int32
	count  int64
}

const worldRecentMax = 32

// tradeInviteRingMax：每個 client 保留的交易邀請筆數（平時只寫入，不掃描）。
const tradeInviteRingMax = 4

// tradeInvite 一筆收到的交易邀請：時間與發起者名稱。
type tradeInvite struct {
	at   time.Time
	from string
}

// tradeInvitesFrom 回傳 since 之後來自 from 的邀請時間（不含更早的歷史邀請）。
func (c *worldClient) tradeInvitesFrom(from string, since time.Time) []time.Time {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	var hits []time.Time
	for _, inv := range c.tradeInvites {
		if inv.from == from && !inv.at.Before(since) {
			hits = append(hits, inv.at)
		}
	}
	return hits
}

// isClosed 回傳 dispatcher 是否已結束（連線關閉）。
func (c *worldClient) isClosed() bool {
	select {
	case <-c.dispatchDone:
		return true
	default:
		return false
	}
}

// objectNamesAt 列出可見物件表中位於 (x,y) 的非自身物件名稱（供疊格診斷）。
func (c *worldClient) objectNamesAt(x, y int32) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var names []string
	for id, obj := range c.objects {
		if id != c.charID && obj.X == x && obj.Y == y {
			names = append(names, fmt.Sprintf("%s#%d", obj.Name, id))
		}
	}
	sort.Strings(names)
	return names
}

// whereabouts 一行描述自身狀態：座標、地圖、死亡、連線（供逾時診斷）。
func (c *worldClient) whereabouts() string {
	x, y, h := c.position()
	return fmt.Sprintf("%s (%d,%d) h%d map %d dead=%v closed=%v", c.label, x, y, h, c.currentMap(), c.isDead(), c.isClosed())
}

func newWorldClient(b *botClient, actor *worldActor, ppsMax int, ledger *assetLedgerWorld) *worldClient {
	c := &worldClient{
		botClient:    b,
		actor:        actor,
		ppsMax:       ppsMax,
		waiters:      map[uint64]*pktWaiter{},
		deadNpcs:     map[int32]bool{},
		equipped:     map[int32]bool{},
		attackers:    map[int32]time.Time{},
		objCount:     map[int32]invShadow{},
		ledger:       ledger,
		autoParty:    true,
		dispatchDone: make(chan struct{}),
	}
	c.currentOp.Store("idle")
	return c
}

// trackLoginState 在登入期 backlog 淘汰最舊封包時，依淘汰順序（即封包原始順序的 prefix）套用狀態；
// 其餘 tail 由 startDispatcher 重放 handle，所以「prefix 先、tail 後」仍是原始順序，最新封包的狀態勝出。
// 只套用狀態欄位：地圖 ID、S_OwnCharStatus／S_HIT_POINT／S_MANA_POINT 的 HP／MP／負重、S_PacketBox(10) 負重條、
// 0x42 裝備欄、本人 S_ACTION 死亡與本人 S_PUT_OBJECT 復活／座標、其他物件的死亡姿態。
// 不清物件表（S_WORLD 的清表留給 handle 的順序處理）、不計 hpIncreaseSeq、不觸發等待者或資產事件。
func (c *worldClient) trackLoginState(rp *ReceivedPacket) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	switch rp.Opcode() {
	case opWorldMapID:
		c.mapID = int16(rp.NewReader().ReadH())
	case opWorldAction:
		r := rp.NewReader()
		id, code := r.ReadD(), r.ReadC()
		if code == actionCodeDie {
			if id == c.charID {
				c.dead = true
			} else {
				c.deadNpcs[id] = true
			}
		}
	case opPutObject:
		x, y, id, _, _ := parsePutObjectHead(rp)
		if id == c.charID {
			c.posX, c.posY = x, y
			c.dead = false
		} else if putObjectStatus(rp) == actionCodeDie {
			c.deadNpcs[id] = true
		} else {
			delete(c.deadNpcs, id)
		}
	case packet.S_OPCODE_EVENT:
		r := rp.NewReader()
		if r.ReadC() == 10 && r.Remaining() >= 1 {
			c.weight242 = r.ReadC()
		}
	case opWorldStatus:
		r := rp.NewReader()
		if r.ReadD() == c.charID || c.charID == 0 {
			_ = r.ReadC()
			_ = r.ReadD()
			for i := 0; i < 6; i++ {
				_ = r.ReadC()
			}
			c.hp, c.maxHP = r.ReadD(), r.ReadD()
			c.mp, c.maxMP = r.ReadD(), r.ReadD()
			_ = r.ReadD()
			_ = r.ReadD()
			_ = r.ReadC()
			c.weight242 = r.ReadC()
		}
	case opWorldHP:
		r := rp.NewReader()
		c.hp, c.maxHP = r.ReadD(), r.ReadD()
	case opWorldMana:
		r := rp.NewReader()
		c.mp, c.maxMP = r.ReadD(), r.ReadD()
	case opWorldCharSync:
		r := rp.NewReader()
		if r.ReadC() == 0x42 {
			obj := r.ReadD()
			_ = r.ReadC()
			if r.ReadC() == 1 {
				c.equipped[obj] = true
			} else {
				delete(c.equipped, obj)
			}
		}
	}
}

// startDispatcher 在登入完成後啟動；之後不得再呼叫 botClient.waitFor。
// 登入期間留在 backlog 的封包先行處理，確保 NPC PutObject 與背包清單進入狀態。
func (c *worldClient) startDispatcher() {
	c.stateMu.Lock()
	c.posX, c.posY, c.heading = c.x, c.y, c.botClient.heading
	for _, st := range c.inventorySnapshot() {
		c.objCount[st.ObjectID] = invShadow{itemID: st.ItemID, count: int64(st.Count)}
	}
	c.stateMu.Unlock()
	for _, rp := range c.backlog {
		c.handle(rp, false)
	}
	c.backlog = nil
	go func() {
		defer close(c.dispatchDone)
		for {
			select {
			case rp, ok := <-c.packets:
				if !ok {
					c.failAllWaiters()
					return
				}
				c.handle(rp, true)
			case <-c.done:
				for {
					select {
					case rp := <-c.packets:
						c.handle(rp, true)
					default:
						c.failAllWaiters()
						return
					}
				}
			}
		}
	}()
}

func (c *worldClient) inventorySnapshot() []invStack {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]invStack, 0, len(c.inv))
	for _, st := range c.inv {
		out = append(out, *st)
	}
	return out
}

// handle 更新狀態並分發。recordAssets=false 用於登入殘留封包（計入起始快照、不產生事件）。
func (c *worldClient) handle(rp *ReceivedPacket, recordAssets bool) {
	c.dispatched.Add(1)
	c.track(rp) // botClient 的背包／物件／座標追蹤
	c.stateMu.Lock()
	switch rp.Opcode() {
	case opWorldHP:
		r := rp.NewReader()
		hp, maxHP := r.ReadD(), r.ReadD()
		if hp > c.hp {
			c.hpIncreaseSeq++ // 權威 HP 上升事件（治療／回復），不受之後的傷害封包覆蓋
		}
		c.hp, c.maxHP = hp, maxHP
	case opWorldMana:
		r := rp.NewReader()
		c.mp, c.maxMP = r.ReadD(), r.ReadD()
	case opWorldAction:
		r := rp.NewReader()
		id, code := r.ReadD(), r.ReadC()
		if code == actionCodeDie {
			if id == c.charID {
				c.dead = true
			} else {
				c.deadNpcs[id] = true
			}
		}
	case opWorldRemoveObj:
		delete(c.deadNpcs, rp.NewReader().ReadD())
	case opPutObject:
		x, y, id, _, _ := parsePutObjectHead(rp)
		if id == c.charID {
			c.posX, c.posY = x, y
			c.dead = false
		} else if putObjectStatus(rp) == actionCodeDie {
			// SendNpcDeadPack：屍體姿態（status 8），緊接在 S_ACTION(8) 之後，不是復活
			c.deadNpcs[id] = true
		} else {
			delete(c.deadNpcs, id)
		}
	case opWorldMapID:
		// 伺服器在重生／傳送（含同圖）送 S_WORLD 後 Known.Reset()，不會逐一移除舊實體；
		// 客戶端也必須丟掉舊區域的怪物／商人快照與相關暫態，等新的 PutObject 重建，
		// 否則會鎖定早已在遠處或另一圖的舊影像而被伺服器靜默忽略。
		c.mapID = int16(rp.NewReader().ReadH())
		c.mu.Lock()
		for id := range c.objects {
			if id != c.charID {
				delete(c.objects, id)
			}
		}
		c.mu.Unlock()
		clear(c.deadNpcs)
		clear(c.attackers)
	case opMoveObject:
		// 怪物／玩家移動後更新可見物件座標，否則 nearestMob 會拿到舊位置而對空揮。
		id, x, y, heading := parseMoveObject(rp)
		c.mu.Lock()
		if obj, ok := c.objects[id]; ok {
			obj.X, obj.Y = x+headingDeltaX[heading&7], y+headingDeltaY[heading&7]
			c.objects[id] = obj
		}
		c.mu.Unlock()
	case opWorldStatus:
		// S_OwnCharStatus：[D id][C lv][D exp][C str][C int][C wis][C dex][C con][C cha][D hp][D maxhp][D mp][D maxmp]
		// 登入與重生時的完整生命值只在此封包；滿 MP 不會另送 S_MANA_POINT。
		r := rp.NewReader()
		if r.ReadD() == c.charID || c.charID == 0 {
			_ = r.ReadC()
			_ = r.ReadD()
			for i := 0; i < 6; i++ {
				_ = r.ReadC()
			}
			c.hp, c.maxHP = r.ReadD(), r.ReadD()
			c.mp, c.maxMP = r.ReadD(), r.ReadD()
			_ = r.ReadD() // AC
			_ = r.ReadD() // game time
			_ = r.ReadC() // food
			c.weight242 = r.ReadC()
		}
	case packet.S_OPCODE_EVENT:
		// S_PacketBox 子碼 10 = 負重條更新 [C 10][C weight242]
		r := rp.NewReader()
		if r.ReadC() == 10 && r.Remaining() >= 1 {
			c.weight242 = r.ReadC()
		}
	case opMessageCode:
		id, args := parseMessageCode(rp)
		switch {
		case id == 110 || id == 316 || id == 82:
			c.lastOverweightAt = time.Now()
		case id == 143 && len(args) >= 2:
			// 本人撿獲：[npcName][itemView]
			item, qty := c.parseLootName(args[1])
			c.addLootCredit(item, qty, time.Now(), id, strings.Join(args, "|"))
		case id == 813 && len(args) >= 3 && args[2] == c.charName:
			// 隊伍分配：[npcName][itemView][playerName]，只有分給自己的才算
			item, qty := c.parseLootName(args[1])
			c.addLootCredit(item, qty, time.Now(), id, strings.Join(args, "|"))
		}
	case opWorldAttack:
		// 記錄正在攻擊自己的 NPC（S_ATTACK [C action][D attacker][D target]）
		r := rp.NewReader()
		_ = r.ReadC()
		attacker, target := r.ReadD(), r.ReadD()
		if target == c.charID && attacker != c.charID {
			c.attackers[attacker] = time.Now()
		}
	case opWorldCharSync:
		// S_EquipmentSlot 0x42：[D obj][C slot][C equipped] — 追蹤已裝備物件
		r := rp.NewReader()
		if r.ReadC() == 0x42 {
			obj := r.ReadD()
			_ = r.ReadC()
			if r.ReadC() == 1 {
				c.equipped[obj] = true
			} else {
				delete(c.equipped, obj)
			}
		}
	case opAddItem, opItemCount, opRemoveItem, opInvList:
		c.applyInventoryDelta(rp, recordAssets)
	}
	if len(c.recent) >= worldRecentMax {
		c.recent = c.recent[1:]
	}
	c.recent = append(c.recent, rp)
	var matched []*pktWaiter
	for id, w := range c.waiters {
		if w.pred(rp) {
			matched = append(matched, w)
			delete(c.waiters, id)
		}
	}
	autoReply := false
	var ynType uint16
	if rp.Opcode() == opYesNo {
		var from string
		ynType, from = parseYesNo(rp)
		if ynType == 252 {
			// 有界小環：只記錄，不在此處掃描或改動其他 client
			if len(c.tradeInvites) >= tradeInviteRingMax {
				c.tradeInvites = c.tradeInvites[1:]
			}
			c.tradeInvites = append(c.tradeInvites, tradeInvite{at: time.Now(), from: from})
		}
		if c.autoParty {
			autoReply = ynType == partyInviteYN || ynType == partyInviteAutoYN
		}
	}
	c.stateMu.Unlock()

	for _, w := range matched {
		if w.done.CompareAndSwap(false, true) {
			w.ch <- rp
		}
	}
	if autoReply {
		// 對方發出組隊邀請：partner 自動同意（Java C_Attr 953/954）。
		w := packet.NewWriterWithOpcode(packet.C_OPCODE_ATTR)
		w.WriteH(ynType)
		w.WriteC(1)
		_ = c.sendPkt(w)
	}
}

// applyInventoryDelta 比對封包前後的背包數量，寫入資產事件。
func (c *worldClient) applyInventoryDelta(rp *ReceivedPacket, record bool) {
	switch rp.Opcode() {
	case opInvList:
		// 登入時的完整清單：重建 shadow，不記事件
		c.objCount = map[int32]invShadow{}
		for _, st := range c.inventorySnapshot() {
			c.objCount[st.ObjectID] = invShadow{itemID: st.ItemID, count: int64(st.Count)}
		}
		return
	case opRemoveItem:
		objID := rp.NewReader().ReadD()
		if prev, ok := c.objCount[objID]; ok {
			delete(c.objCount, objID)
			if record {
				c.emitAsset(prev.itemID, objID, -prev.count, 0)
			}
		}
		return
	}
	// opAddItem / opItemCount：track 已更新 c.inv，讀最新值
	objID := rp.NewReader().ReadD()
	st := c.stackByObjID(objID)
	if st == nil {
		return
	}
	prev := c.objCount[objID]
	cur := invShadow{itemID: st.ItemID, count: int64(st.Count)}
	c.objCount[objID] = cur
	if record && cur.count != prev.count {
		c.emitAsset(cur.itemID, objID, cur.count-prev.count, cur.count)
	}
}

func (c *worldClient) emitAsset(itemID, objID int32, delta, count int64) {
	if delta == 0 {
		return
	}
	c.assetSeq++ // 與 shadow 更新同在 stateMu 下：此序號之前的變動都已含在 balanceSnapshot 的餘額裡
	if c.ledger == nil {
		return
	}
	op := c.op()
	if op == "idle" {
		// 非操作期間的變動（例如擊殺後下一 tick 才入包的掉落）：以角色標示，不混入操作淨額
		op = "passive_" + c.actor.Role
	}
	now := time.Now()
	c.ledger.record(assetEvent{
		At: now, Actor: c.actor.Index, Role: c.actor.Role, Op: op,
		ItemID: itemID, ObjectID: objID, Delta: delta, Count: count,
	})
	if delta > 0 && c.needsLootEvidence(op, itemID) {
		c.addPendingGain(gainRecord{ItemID: itemID, Delta: delta, At: now, Op: op, Seq: c.assetSeq})
	}
}

// committedCount 回傳「已登記資產事件後」的背包數量（shadow）。
// 操作完成判定必須用它而不是 countOf：track 先更新背包、事件稍後才登記，
// 用 countOf 輪詢會在事件登記前就切回 idle，造成歸因錯誤。
func (c *worldClient) committedCount(itemID int32) int64 {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	var total int64
	for _, sh := range c.objCount {
		if sh.itemID == itemID {
			total += sh.count
		}
	}
	return total
}

type gainRecord struct {
	ItemID int32
	Delta  int64
	At     time.Time
	Op     string
	Seq    uint64 // 增額提交時的 assetSeq；配對延遲不改變歸屬
}

type lootRecord struct {
	ItemID int32
	Qty    int64
	At     time.Time
	MsgID  uint16 // 143 本人撿獲／813 隊伍分配
	Raw    string // 原始訊息參數（npcName、itemView、playerName），供報告追溯
}

// balanceSnapshot 在同一把 stateMu 下取出「已登記帳本」的餘額與基準序號：
// 序號 <= 基準的變動都已含在餘額裡，之後的變動序號必 > 基準。用於購買精確核對，避免 countOf 已更新但
// shadow 尚未發佈的競態；不用時間戳判界，因為同一 tick 內（Windows 時鐘粒度）快照與掉落可能取得相同 time.Now()，
// 以 !Before 判界會把已含於基準的掉落重算一次（load301 補給逾時），以 After 判界則漏掉快照後同時戳的真掉落。
func (c *worldClient) balanceSnapshot(items ...int32) (counts map[int32]int64, seq uint64) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	counts = make(map[int32]int64, len(items))
	for _, sh := range c.objCount {
		for _, id := range items {
			if sh.itemID == id {
				counts[id] += sh.count
			}
		}
	}
	return counts, c.assetSeq
}

// lootMatchWindow：掉落訊息與背包變動配對的時間容忍（同一 tick 送出，允許排隊延遲）。
const lootMatchWindow = 3 * time.Second

var lootQtyRe = regexp.MustCompile(` \((\d+)\)$`)

// parseLootName 由 msg 143／813 的物品顯示名解析物品 ID 與數量（"金幣 (45)" → 40308, 45；"肉" → 40056, 1）。
func (c *worldClient) parseLootName(view string) (itemID int32, qty int64) {
	qty = 1
	if m := lootQtyRe.FindStringSubmatch(view); m != nil {
		fmt.Sscanf(m[1], "%d", &qty)
	}
	return c.names.lookup(baseItemName(view)), qty
}

// needsLootEvidence 回傳該 (op, item) 的正向變動是否必須有掉落訊息證據。
// 已知取得操作：購買／補給取得商品、撿取藥水、倉庫領出、賣出得金幣、交易（對稱）。
func (c *worldClient) needsLootEvidence(op string, itemID int32) bool {
	if c.acquisitions == nil {
		return true
	}
	return !c.acquisitions[acqKey{op, itemID}]
}

type acqKey struct {
	Op     string
	ItemID int32
}

// addLootCredit 記錄一筆掉落訊息並嘗試配對（呼叫端持有 stateMu）。
func (c *worldClient) addLootCredit(itemID int32, qty int64, at time.Time, msgID uint16, raw string) {
	if itemID == 0 || qty <= 0 {
		return
	}
	c.lootCredits = append(c.lootCredits, lootRecord{ItemID: itemID, Qty: qty, At: at, MsgID: msgID, Raw: raw})
	c.matchLoot()
}

// addPendingGain 記錄需證據的正向變動並嘗試配對（呼叫端持有 stateMu）。
func (c *worldClient) addPendingGain(g gainRecord) {
	c.pendingGains = append(c.pendingGains, g)
	c.matchLoot()
}

// matchLoot 以 (item, qty) 相等且時間差 <= lootMatchWindow 配對；過期者計入 unmatched。
func (c *worldClient) matchLoot() {
	now := time.Now()
	for gi := 0; gi < len(c.pendingGains); {
		g := c.pendingGains[gi]
		matched := false
		for li, l := range c.lootCredits {
			if l.ItemID == g.ItemID && l.Qty == g.Delta && absDuration(l.At.Sub(g.At)) <= lootMatchWindow {
				c.lootCredits = append(c.lootCredits[:li], c.lootCredits[li+1:]...)
				c.lootMatched = append(c.lootMatched, g)
				if c.ledger != nil {
					c.ledger.recordLootMatch(g.Op, g.ItemID, g.Delta)
					c.ledger.recordLootEvidence(lootEvidence{Actor: c.actor.Index, Op: g.Op, ItemID: g.ItemID, Qty: g.Delta,
						GainAt: g.At.Format(time.RFC3339Nano), MsgAt: l.At.Format(time.RFC3339Nano), MsgID: l.MsgID, Raw: l.Raw})
				}
				matched = true
				break
			}
		}
		if matched {
			c.pendingGains = append(c.pendingGains[:gi], c.pendingGains[gi+1:]...)
			continue
		}
		if now.Sub(g.At) > lootMatchWindow {
			c.unmatchedGains++
			c.pendingGains = append(c.pendingGains[:gi], c.pendingGains[gi+1:]...)
			if c.ledger != nil {
				c.ledger.recordUnexplainedGain(c.actor.Index, g)
			}
			continue
		}
		gi++
	}
	for li := 0; li < len(c.lootCredits); {
		if now.Sub(c.lootCredits[li].At) > lootMatchWindow {
			c.unmatchedLoot++
			c.lootCredits = append(c.lootCredits[:li], c.lootCredits[li+1:]...)
			continue
		}
		li++
	}
}

// flushLootMatching 結束時把仍未配對的正向變動結算為 unmatched（不再等待）。
func (c *worldClient) flushLootMatching() (unmatchedGains, unmatchedLoot int64) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	c.matchLoot()
	for _, g := range c.pendingGains {
		c.unmatchedGains++
		if c.ledger != nil {
			c.ledger.recordUnexplainedGain(c.actor.Index, g)
		}
	}
	c.pendingGains = nil
	c.unmatchedLoot += int64(len(c.lootCredits))
	c.lootCredits = nil
	return c.unmatchedGains, c.unmatchedLoot
}

// explainedGainsSince 回傳提交序號在 sinceSeq 之後、且已配對掉落證據的某物品增額總和（供購買精確核對）。
// 以增額自身的提交序號歸屬：證據（msg 143／813）晚到不會把快照前的增額搬到快照後。
func (c *worldClient) explainedGainsSince(itemID int32, sinceSeq uint64) int64 {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	var total int64
	for _, g := range c.lootMatched {
		if g.ItemID == itemID && g.Seq > sinceSeq {
			total += g.Delta
		}
	}
	return total
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// potionAck 回傳上一次喝水成功證據的到達時間（零值＝尚無）。
func (c *worldClient) potionAck() time.Time {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.potionAckAt
}

func (c *worldClient) markPotionAck() {
	c.stateMu.Lock()
	c.potionAckAt = time.Now()
	c.stateMu.Unlock()
}

// castAck 回傳上一次施法受理（MP 下降）的到達時間與該技能的伺服器冷卻（零值＝尚無）。
func (c *worldClient) castAck() (time.Time, time.Duration) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.castAckAt, c.castAckDelay
}

// markCastAck 在受理證據（MP 下降）到達時記錄；伺服器自處理時間起算全域冷卻，攻擊與治療共用。
func (c *worldClient) markCastAck(delay time.Duration) {
	c.stateMu.Lock()
	c.castAckAt, c.castAckDelay = time.Now(), delay
	c.stateMu.Unlock()
}

// castAckDiag 有界的上一筆受理摘要（供施法受理逾時診斷）。
func (c *worldClient) castAckDiag() string {
	at, delay := c.castAck()
	if at.IsZero() {
		return "上一筆受理：無"
	}
	return fmt.Sprintf("上一筆受理 %dms 前（冷卻 %dms）", time.Since(at)/time.Millisecond, delay/time.Millisecond)
}

// hpIncreases 回傳累計的 HP 上升事件序號。
func (c *worldClient) hpIncreases() int64 {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.hpIncreaseSeq
}

// attackerCount 回傳最近 window 內攻擊過自己的 NPC 數（供死亡事件與集火分析）。
func (c *worldClient) attackerCount(window time.Duration) int {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	cutoff := time.Now().Add(-window)
	n := 0
	for id, at := range c.attackers {
		if at.Before(cutoff) {
			delete(c.attackers, id)
			continue
		}
		n++
	}
	return n
}

// objectPos 回傳可見物件座標（存在且未死亡時 ok=true）。
// objectInfo 回傳可見物件的觀測座標與 gfx（不看死亡狀態；供 NPC 目標驗證）。
func (c *worldClient) objectInfo(id int32) (x, y int32, gfx uint16, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	obj, found := c.objects[id]
	if !found {
		return 0, 0, 0, false
	}
	return obj.X, obj.Y, obj.Gfx, true
}

// objectAtExact 在可見物件中找 gfx 相同且座標精確等於 (x,y) 的非自身物件；找不到回 0。
func (c *worldClient) objectAtExact(gfx uint16, x, y int32) int32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, obj := range c.objects {
		if id != c.charID && obj.Gfx == gfx && obj.X == x && obj.Y == y {
			return id
		}
	}
	return 0
}

func (c *worldClient) objectPos(id int32) (x, y int32, ok bool) {
	if c.npcDead(id) {
		return 0, 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	obj, found := c.objects[id]
	if !found {
		return 0, 0, false
	}
	return obj.X, obj.Y, true
}

// weightPercent 回傳伺服器負重條百分比（242 = 100%）。
func (c *worldClient) weightPercent() int {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return int(c.weight242) * 100 / 242
}

// overweightSince 回傳自 since 之後是否收到超重拒絕訊息。
func (c *worldClient) overweightSince(since time.Time) bool {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.lastOverweightAt.After(since)
}

// isEquipped 回傳物件是否已裝備（依 S_EquipmentSlot 追蹤）。
func (c *worldClient) isEquipped(objID int32) bool {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.equipped[objID]
}

// findUnequippedStack 找指定物品中尚未裝備的一件。
func (c *worldClient) findUnequippedStack(itemID int32) *invStack {
	for _, st := range c.inventorySnapshot() {
		if st.ItemID == itemID && !c.isEquipped(st.ObjectID) {
			copy := st
			return &copy
		}
	}
	return nil
}

// anyEquipped 回傳指定物品是否有任一件已裝備。
func (c *worldClient) anyEquipped(itemID int32) bool {
	for _, st := range c.inventorySnapshot() {
		if st.ItemID == itemID && c.isEquipped(st.ObjectID) {
			return true
		}
	}
	return false
}

func (c *worldClient) failAllWaiters() {
	c.stateMu.Lock()
	ws := c.waiters
	c.waiters = map[uint64]*pktWaiter{}
	c.stateMu.Unlock()
	for _, w := range ws {
		if w.done.CompareAndSwap(false, true) {
			close(w.ch)
		}
	}
}

// expect 註冊一次性等待；必須在送出請求前呼叫，避免回應先到而漏接。
func (c *worldClient) expect(pred func(*ReceivedPacket) bool) *pktWaiter {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.expectLocked(pred)
}

// expectLocked 登記等待者；呼叫端必須已持有 stateMu（dispatcher 在同一把鎖下套用狀態並比對等待者，
// 所以在此臨界區讀到的狀態與等待者開始生效的時點一致）。
func (c *worldClient) expectLocked(pred func(*ReceivedPacket) bool) *pktWaiter {
	w := &pktWaiter{pred: pred, ch: make(chan *ReceivedPacket, 1)}
	c.nextWait++
	w.id = c.nextWait
	c.waiters[w.id] = w
	return w
}

// expectManaDrop 在同一個 stateMu 臨界區讀取目前 MP 並登記有序下降追蹤器：
// 若回魔已由 dispatcher 套用到 c.mp 但等待者尚未登記，追蹤器仍會從套用後的值起算，之後的扣魔不會漏判。
func (c *worldClient) expectManaDrop() (*manaDropTracker, *pktWaiter) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	t := newManaDropTracker(c.mp)
	return t, c.expectLocked(t.pred)
}

// cancel 移除尚未命中的等待。
func (c *worldClient) cancel(w *pktWaiter) {
	c.stateMu.Lock()
	delete(c.waiters, w.id)
	c.stateMu.Unlock()
	w.done.Store(true)
}

// wait 等待封包；逾時回傳 errTimeout，連線關閉回傳 errClientClosed。
func (c *worldClient) wait(w *pktWaiter, timeout time.Duration) (*ReceivedPacket, error) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case rp, ok := <-w.ch:
		if !ok {
			return nil, fmt.Errorf("%w: %v", errClientClosed, c.readErr)
		}
		return rp, nil
	case <-timer.C:
		c.cancel(w)
		return nil, errTimeout
	case <-c.dispatchDone:
		return nil, fmt.Errorf("%w: %v", errClientClosed, c.readErr)
	}
}

// waitOrStop 等待封包，期間每 50ms 檢查 stop；stop 成立時回傳 errStopped（等待會被取消）。
// 絕對截止時間優先：tick 與 deadline 同時就緒時 select 可能先選 tick，若此時已過截止，
// 不得再以最新的 stop()（例如剛觀測到死亡）把真實逾時改判為 errStopped；stop() 回傳後也再次核對截止。
func (c *worldClient) waitOrStop(w *pktWaiter, timeout time.Duration, stop func() bool) (*ReceivedPacket, error) {
	return c.waitUntil(w, time.Now().Add(timeout), stop)
}

// waitUntil 與 waitOrStop 相同，但以呼叫端在送出前建立的絕對截止 deadlineAt 等待：
// 同一操作的多段等待共用同一截止、不延長；截止已過直接回 errTimeout。
func (c *worldClient) waitUntil(w *pktWaiter, deadlineAt time.Time, stop func() bool) (*ReceivedPacket, error) {
	remain := time.Until(deadlineAt)
	if remain <= 0 {
		c.cancel(w)
		return nil, errTimeout
	}
	deadline := time.NewTimer(remain)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		// 迴圈入口與成功收到後都核對截止：計時器與已填入的成功封包同時就緒時，select 可能先選到成功，過期仍是逾時
		if !time.Now().Before(deadlineAt) {
			c.cancel(w)
			return nil, errTimeout
		}
		select {
		case rp, ok := <-w.ch:
			if !ok {
				return nil, fmt.Errorf("%w: %v", errClientClosed, c.readErr)
			}
			if !time.Now().Before(deadlineAt) {
				return nil, errTimeout
			}
			return rp, nil
		case <-tick.C:
			if !time.Now().Before(deadlineAt) {
				c.cancel(w)
				return nil, errTimeout
			}
			stopped := stop()
			if !time.Now().Before(deadlineAt) {
				// stop() 本身耗時或恰在截止邊界：過期就是逾時，不因期間觀測到的狀態改判
				c.cancel(w)
				return nil, errTimeout
			}
			if stopped {
				c.cancel(w)
				return nil, errStopped
			}
		case <-deadline.C:
			c.cancel(w)
			return nil, errTimeout
		case <-c.dispatchDone:
			return nil, fmt.Errorf("%w: %v", errClientClosed, c.readErr)
		}
	}
}

// errStopped：等待因外部條件（例如目標已死亡）提前結束。
var errStopped = errors.New("等待提前結束")

// putObjectStatus 讀 S_PUT_OBJECT 的 status 位元（gfx 之後第一個 C；NPC 屍體為 8）。
func putObjectStatus(rp *ReceivedPacket) byte {
	r := rp.NewReader()
	_ = r.ReadH()
	_ = r.ReadH()
	_ = r.ReadD()
	_ = r.ReadH()
	return r.ReadC()
}

// fired 非阻塞檢查等待是否已命中（用於「拒絕回彈」類負面證據）。
func (c *worldClient) fired(w *pktWaiter) *ReceivedPacket {
	select {
	case rp := <-w.ch:
		return rp
	default:
		c.cancel(w)
		return nil
	}
}

// sendPkt 序列化送出並套用每秒封包上限（合法遊戲速度，不爆送）。
func (c *worldClient) sendPkt(w *packet.Writer) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	for {
		now := time.Now()
		sec := now.Unix()
		if sec != c.ppsSecond {
			c.ppsSecond, c.ppsCount = sec, 0
		}
		if c.ppsMax <= 0 || c.ppsCount < c.ppsMax {
			c.ppsCount++
			break
		}
		wait := time.Until(time.Unix(sec+1, 0))
		time.Sleep(wait)
		c.throttledNs.Add(int64(wait)) // 本地每秒封包上限造成的等待（不是伺服器延遲）
	}
	c.sentTotal.Add(1)
	return c.send(w)
}

// throttledSince 回傳自 mark 以來 sendPkt 因本地 pps 上限睡眠的總時間。
func (c *worldClient) throttledSince(mark int64) time.Duration {
	return time.Duration(c.throttledNs.Load() - mark)
}
func (c *worldClient) throttleMark() int64 { return c.throttledNs.Load() }

// ---- 狀態讀取 ----

func (c *worldClient) setOp(op string) {
	c.currentOp.Store(op)
	if op != "idle" {
		c.opThrottleMark.Store(c.throttleMark())
	}
}
func (c *worldClient) op() string { return c.currentOp.Load().(string) }

// currentMap 回傳 S_WORLD 同步的目前地圖。
func (c *worldClient) currentMap() int16 {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.mapID
}

func (c *worldClient) position() (int32, int32, byte) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.posX, c.posY, c.heading
}

func (c *worldClient) setPosition(x, y int32, heading byte) {
	c.stateMu.Lock()
	c.posX, c.posY, c.heading = x, y, heading
	c.stateMu.Unlock()
}

func (c *worldClient) vitals() (hp, maxHP, mp, maxMP int32) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.hp, c.maxHP, c.mp, c.maxMP
}

func (c *worldClient) isDead() bool {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.dead
}

func (c *worldClient) npcDead(id int32) bool {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.deadNpcs[id]
}

// nearestMob 在可見物件中找 gfx 屬於 mobGfx 且未死亡、最近者。
func (c *worldClient) nearestMob(mobGfx map[uint16]bool, avoid map[int32]time.Time) (id int32, x, y int32, ok bool) {
	id, x, y, ok, _ = c.nearestReachableMob(mobGfx, avoid, nil)
	return
}

// nearestReachableMob 同 nearestMob，但只接受 reachable(x,y) 為真的目標（nil 表示不過濾）；
// unreachable 回傳因此被略過的活怪數（供「無可達目標」的 idle 歸因，不避開、不計 stale）。
func (c *worldClient) nearestReachableMob(mobGfx map[uint16]bool, avoid map[int32]time.Time, reachable func(x, y int32) bool) (id int32, x, y int32, ok bool, unreachable int) {
	px, py, _ := c.position()
	now := time.Now()
	c.stateMu.Lock()
	dead := make(map[int32]bool, len(c.deadNpcs))
	for k := range c.deadNpcs {
		dead[k] = true
	}
	c.stateMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	best := int64(1 << 62)
	for oid, obj := range c.objects {
		if !mobGfx[obj.Gfx] || dead[oid] || oid == c.charID {
			continue
		}
		if until, skip := avoid[oid]; skip && now.Before(until) {
			continue // 最近被伺服器以 LOS／距離拒絕的目標，短暫避開
		}
		if reachable != nil && !reachable(obj.X, obj.Y) {
			unreachable++
			continue
		}
		d := int64(chebyshev(obj.X, obj.Y, px, py))
		if d < best {
			best, id, x, y, ok = d, oid, obj.X, obj.Y, true
		}
	}
	return
}

// objectAt 找可見物件（供 NPC objectID 解析）。
func (c *worldClient) nearestNpcByGfx(gfx uint16) int32 {
	return c.nearestObjectByGfx(gfx)
}

// recentMessages 擷取最近系統訊息供錯誤補充。
func (c *worldClient) recentMessages() string {
	c.stateMu.Lock()
	recent := append([]*ReceivedPacket(nil), c.recent...)
	c.stateMu.Unlock()
	var msgs []string
	for _, rp := range recent {
		switch rp.Opcode() {
		case opMessageCode:
			id, args := parseMessageCode(rp)
			msgs = append(msgs, fmt.Sprintf("msg#%d %v", id, args))
		case opGlobalChat:
			r := rp.NewReader()
			_ = r.ReadC()
			msgs = append(msgs, r.ReadS())
		}
	}
	if len(msgs) == 0 {
		return ""
	}
	if len(msgs) > 3 {
		msgs = msgs[len(msgs)-3:]
	}
	return fmt.Sprintf(" [%s]", joinStrings(msgs, " | "))
}

func joinStrings(parts []string, sep string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += p
	}
	return out
}

// errNoTarget 表示 PvE 視野內沒有可攻擊目標（不是錯誤，記為 idle）。
var errNoTarget = errors.New("視野內沒有可攻擊目標")

// errSkipped 表示本槽位因前置條件不足而略過（例如物品不足），記為錯誤事件。
var errSkipped = errors.New("操作前置條件不足")
