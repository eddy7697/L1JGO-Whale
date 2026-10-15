package main

import (
	"errors"
	"fmt"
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

	sendMu    sync.Mutex
	ppsMax    int
	ppsSecond int64
	ppsCount  int
	sentTotal atomic.Int64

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
	lastOverweightAt     time.Time           // 最近收到 msg 110／316／82（超重拒絕）的時間
	recent               []*ReceivedPacket
	// objCount 以 objectID 追蹤背包數量，用於計算資產事件 delta。
	objCount map[int32]invShadow

	currentOp atomic.Value // string
	ledger    *assetLedgerWorld
	autoParty bool

	dispatchDone chan struct{}
	dispatched   atomic.Int64
}

type invShadow struct {
	itemID int32
	count  int64
}

const worldRecentMax = 32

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
		if id, _ := parseMessageCode(rp); id == 110 || id == 316 || id == 82 {
			c.lastOverweightAt = time.Now()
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
	if rp.Opcode() == opYesNo && c.autoParty {
		ynType, _ = parseYesNo(rp)
		autoReply = ynType == partyInviteYN || ynType == partyInviteAutoYN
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
	if c.ledger == nil || delta == 0 {
		return
	}
	op := c.op()
	if op == "idle" {
		// 非操作期間的變動（例如擊殺後下一 tick 才入包的掉落）：以角色標示，不混入操作淨額
		op = "passive_" + c.actor.Role
	}
	c.ledger.record(assetEvent{
		At: time.Now(), Actor: c.actor.Index, Role: c.actor.Role, Op: op,
		ItemID: itemID, ObjectID: objID, Delta: delta, Count: count,
	})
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
	w := &pktWaiter{pred: pred, ch: make(chan *ReceivedPacket, 1)}
	c.stateMu.Lock()
	c.nextWait++
	w.id = c.nextWait
	c.waiters[w.id] = w
	c.stateMu.Unlock()
	return w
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
func (c *worldClient) waitOrStop(w *pktWaiter, timeout time.Duration, stop func() bool) (*ReceivedPacket, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case rp, ok := <-w.ch:
			if !ok {
				return nil, fmt.Errorf("%w: %v", errClientClosed, c.readErr)
			}
			return rp, nil
		case <-tick.C:
			if stop() {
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
		time.Sleep(time.Until(time.Unix(sec+1, 0)))
	}
	c.sentTotal.Add(1)
	return c.send(w)
}

// ---- 狀態讀取 ----

func (c *worldClient) setOp(op string) { c.currentOp.Store(op) }
func (c *worldClient) op() string      { return c.currentOp.Load().(string) }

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
