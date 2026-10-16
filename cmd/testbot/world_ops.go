package main

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/l1jgo/server/internal/net/packet"
)

// 本檔定義 world 情境的每一種操作：送出真實封包，並以伺服器回應作為成功證據。
// 所有等待都先 expect 再送出，避免回應先到而漏接。

// ---- 封包建構 ----

func (c *worldClient) sendMoveStep(heading byte) error {
	x, y, _ := c.position()
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_MOVE)
	w.WriteH(uint16(x))
	w.WriteH(uint16(y))
	w.WriteC(heading ^ 0x49)
	return c.sendPkt(w)
}

func (c *worldClient) sendAttack(targetID, x, y int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_ATTACK)
	w.WriteD(targetID)
	w.WriteH(uint16(x))
	w.WriteH(uint16(y))
	return c.sendPkt(w)
}

// sendUseSpell 一般目標技能：[C row][C column][D targetID][H x][H y]。
func (c *worldClient) sendUseSpell(skillID, targetID, x, y int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_USE_SPELL)
	w.WriteC(byte((skillID - 1) / 8))
	w.WriteC(byte((skillID - 1) % 8))
	w.WriteD(targetID)
	w.WriteH(uint16(x))
	w.WriteH(uint16(y))
	return c.sendPkt(w)
}

func (c *worldClient) sendUseItem(objID int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_USE_ITEM)
	w.WriteD(objID)
	return c.sendPkt(w)
}

// sendUseTeleportScroll：[D objID][H mapID][D bookmarkID]。
func (c *worldClient) sendUseTeleportScroll(objID int32, mapID int16, bookmarkID int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_USE_ITEM)
	w.WriteD(objID)
	w.WriteH(uint16(mapID))
	w.WriteD(bookmarkID)
	return c.sendPkt(w)
}

func (c *worldClient) sendDrop(objID, count int32) error {
	x, y, _ := c.position()
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_DROP)
	w.WriteH(uint16(x))
	w.WriteH(uint16(y))
	w.WriteD(objID)
	w.WriteD(count)
	return c.sendPkt(w)
}

func (c *worldClient) sendPickup(objID, count int32) error {
	x, y, _ := c.position()
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_GET)
	w.WriteH(uint16(x))
	w.WriteH(uint16(y))
	w.WriteD(objID)
	w.WriteD(count)
	return c.sendPkt(w)
}

func (c *worldClient) sendChat(text string) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_CHAT)
	w.WriteC(0)
	w.WriteS(text)
	return c.sendPkt(w)
}

func (c *worldClient) sendPartyInvite(targetID int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_WHO_PARTY)
	w.WriteC(0)
	w.WriteD(targetID)
	return c.sendPkt(w)
}

func (c *worldClient) sendLeaveParty() error {
	return c.sendPkt(packet.NewWriterWithOpcode(packet.C_OPCODE_LEAVE_PARTY))
}

func (c *worldClient) sendRestart() error {
	return c.sendPkt(packet.NewWriterWithOpcode(packet.C_OPCODE_RESTART))
}

func (c *worldClient) sendDialog(objID int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_DIALOG)
	w.WriteD(objID)
	return c.sendPkt(w)
}

func (c *worldClient) sendAction(objID int32, action string) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_HACTION)
	w.WriteD(objID)
	w.WriteS(action)
	return c.sendPkt(w)
}

// sendBuySell C_Result：[D npc][C type][H n]{[D id][D qty]}。type 0 買、1 賣、2 存、3 領。
func (c *worldClient) sendBuySell(npcObjID int32, resultType byte, id, qty int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_BUY_SELL)
	w.WriteD(npcObjID)
	w.WriteC(resultType)
	w.WriteH(1)
	w.WriteD(id)
	w.WriteD(qty)
	return c.sendPkt(w)
}

func (c *worldClient) sendTradeAnswerW(yes bool) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_ATTR)
	w.WriteH(252)
	if yes {
		w.WriteC(1)
	} else {
		w.WriteC(0)
	}
	return c.sendPkt(w)
}

func (c *worldClient) sendTradeAddW(objectID, count int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_ADD_XCHG)
	w.WriteD(objectID)
	w.WriteD(count)
	return c.sendPkt(w)
}

// ---- 封包述詞 ----

func predOpcode(op byte) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool { return rp.Opcode() == op }
}

func predMoveOf(charID int32) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opMoveObject {
			return false
		}
		id, _, _, _ := parseMoveObject(rp)
		return id == charID
	}
}

func predSelfPutObject(charID int32) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opPutObject {
			return false
		}
		_, _, id, _, _ := parsePutObjectHead(rp)
		return id == charID
	}
}

// predAttackBy：S_ATTACK [C action][D attacker][D target]。
func predAttackBy(attackerID, targetID int32, action byte) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opWorldAttack {
			return false
		}
		r := rp.NewReader()
		a := r.ReadC()
		att := r.ReadD()
		tgt := r.ReadD()
		return a == action && att == attackerID && (targetID == 0 || tgt == targetID)
	}
}

func predActionOf(objID int32) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		return rp.Opcode() == opWorldAction && rp.NewReader().ReadD() == objID
	}
}

func predEffectOn(objID int32) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		return rp.Opcode() == opWorldEffect && rp.NewReader().ReadD() == objID
	}
}

func predItemChange(objID int32) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		switch rp.Opcode() {
		case opItemCount, opRemoveItem:
			return rp.NewReader().ReadD() == objID
		}
		return false
	}
}

func predMessage(ids ...uint16) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opMessageCode {
			return false
		}
		id, _ := parseMessageCode(rp)
		for _, want := range ids {
			if id == want {
				return true
			}
		}
		return false
	}
}

func predEquipSlot(objID int32, equipped bool) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opWorldCharSync {
			return false
		}
		r := rp.NewReader()
		if r.ReadC() != 0x42 || r.ReadD() != objID {
			return false
		}
		_ = r.ReadC()
		return (r.ReadC() == 1) == equipped
	}
}

func predSayFrom(senderID int32, marker string) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opWorldSay {
			return false
		}
		r := rp.NewReader()
		_ = r.ReadC()
		if r.ReadD() != senderID {
			return false
		}
		return strings.Contains(r.ReadS(), marker)
	}
}

// predTradeAdd：S_TRADEADDITEM [C panel][H gfx][S viewName][C bless]，以 panel＋物品基本名稱辨識。
func predTradeAdd(panel byte, name string) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opTradeAdd {
			return false
		}
		r := rp.NewReader()
		if r.ReadC() != panel {
			return false
		}
		_ = r.ReadH()
		return baseItemName(r.ReadS()) == name
	}
}

func predRemoveObject(objID int32) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		return rp.Opcode() == opWorldRemoveObj && rp.NewReader().ReadD() == objID
	}
}

// predGroundItemNamedAt：S_PUT_OBJECT 地面物（非自身、名稱符合、位於指定座標）。
func predGroundItemNamedAt(selfID int32, name string, x, y int32) func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opPutObject {
			return false
		}
		gx, gy, id, _, n := parsePutObjectHead(rp)
		return id != selfID && gx == x && gy == y && baseItemName(n) == name
	}
}

// ownDropTracker 是「先收到自身指定 stack 的扣除證據，再接受緊接其後第一個腳下同名地面物」的單一等待狀態機。
// 伺服器 ItemGroundSystem.DropItem 在同一個 handler 內依序對本連線送 S_CHANGE_ITEM_USE（或 S_REMOVE_INVENTORY）→
// S_STATUS → 地面 S_PUT_OBJECT，而 handler 在 input tick 內逐一執行、Session.Send 為 FIFO，所以本連線上
// 「自己的扣除 → 自己的地面物」之間不會夾進別人的地面物；別人先丟的那瓶只會出現在自己的扣除之前。
// 在收到扣除證據前的任何地面物都不匹配（即便同格同名），所以兩人同格同時丟不會撿到對方的。
type ownDropTracker struct {
	stackObjID  int32 // 自己丟出的背包 stack
	expectCount int32 // 扣除後應有的數量（stack 原數量 − 丟出量）
	selfID      int32
	name        string
	x, y        int32
	armed       atomic.Bool // 已收到自身扣除證據
}

func (d *ownDropTracker) pred(rp *ReceivedPacket) bool {
	switch rp.Opcode() {
	case opItemCount:
		r := rp.NewReader()
		if r.ReadD() != d.stackObjID {
			return false // 別的 stack 的變動（撿取、使用、掉落入帳）不是本次丟棄的證據
		}
		_ = r.ReadS()
		if r.ReadD() == d.expectCount {
			d.armed.Store(true)
		}
	case opRemoveItem:
		// 只有本次丟出後預期數量為 0 時，整疊移除才是本次丟棄的證據；
		// 丟 1 瓶卻整疊消失（expectCount>0）不是正常路徑，不得當成扣 1 證據去匹配地面物。
		if d.expectCount == 0 && rp.NewReader().ReadD() == d.stackObjID {
			d.armed.Store(true)
		}
	case opPutObject:
		if !d.armed.Load() {
			return false
		}
		gx, gy, id, _, n := parsePutObjectHead(rp)
		return id != d.selfID && gx == d.x && gy == d.y && baseItemName(n) == d.name
	}
	return false
}

// ---- 操作 ----

// opMove 一步移動：observer 收到 S_MOVE_OBJECT 才算成功；自身回彈 PutObject 視為被拒。
// errMoveRejected：伺服器以自身 S_PUT_OBJECT 回彈拒絕移動；座標已由回彈封包（權威）同步。
var errMoveRejected = fmt.Errorf("%w: 移動回彈", errRejected)

// errObserverLost：等待移動廣播期間，旁觀者以實際狀態證據失去見證能力（自身死亡、換圖、離開 15 格、斷線）。
// 不是成功（座標不推進、標為不可信）也不是逾時；另計 observer_lost，與死亡中斷同受 1% 門檻。
var errObserverLost = errors.New("旁觀者失去見證能力")

func (run *worldRun) opMove(c, obs *worldClient, heading byte) error {
	px, py, _ := c.position()
	confirm := obs.expect(predMoveOf(c.charID))
	reject := c.expect(predSelfPutObject(c.charID))
	if err := c.sendMoveStep(heading); err != nil {
		obs.cancel(confirm)
		c.cancel(reject)
		return err
	}
	sentAt := time.Now()
	deadlineAt := sentAt.Add(run.cfg.OpTimeout)
	defer obs.cancel(confirm)
	defer c.cancel(reject)
	deadline := time.NewTimer(run.cfg.OpTimeout)
	defer deadline.Stop()
	// 每 50ms 核對實際狀態：自身死亡 → interrupted；旁觀者死亡／換圖／離開範圍 → observer_lost。
	// 旁觀者仍合格而廣播沒來，才是真逾時。絕對截止優先：tick 與 deadline 同時就緒時，過期就是逾時，
	// 不以截止後才觀測到的狀態改判（與 waitOrStop 相同的期限守門）。
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	timeoutErr := func() error {
		return fmt.Errorf("observer %s 未收到移動廣播: %w [%s]", obs.label, errTimeout, obs.whereabouts())
	}
	for {
		select {
		case _, ok := <-confirm.ch:
			if !ok {
				return fmt.Errorf("%w: observer 連線已關閉", errClientClosed)
			}
			if rp := c.fired(reject); rp != nil {
				x, y, _, _, _ := parsePutObjectHead(rp)
				c.setPosition(x, y, heading)
				return errMoveRejected
			}
			c.setPosition(px+headingDeltaX[heading&7], py+headingDeltaY[heading&7], heading)
			return nil
		case rp, ok := <-reject.ch:
			// 明確回彈：立即判定拒絕並以權威座標同步，不等 5 秒
			if !ok {
				return errClientClosed
			}
			x, y, _, _, _ := parsePutObjectHead(rp)
			c.setPosition(x, y, heading)
			return errMoveRejected
		case <-tick.C:
			if !time.Now().Before(deadlineAt) {
				return timeoutErr()
			}
			var stateErr error
			if c.isDead() {
				stateErr = fmt.Errorf("%w: 移動期間死亡（送出後 %dms）", errInterrupted, time.Since(sentAt)/time.Millisecond)
			} else if !run.observerInRange(c, obs) {
				stateErr = fmt.Errorf("%w: observer %s 於送出後 %dms 不再合格（%s）", errObserverLost, obs.label, time.Since(sentAt)/time.Millisecond, obs.whereabouts())
			}
			if !time.Now().Before(deadlineAt) {
				return timeoutErr()
			}
			if stateErr != nil {
				return stateErr
			}
		case <-c.dispatchDone:
			return errClientClosed
		case <-obs.dispatchDone:
			return fmt.Errorf("%w: observer 連線已關閉", errClientClosed)
		case <-deadline.C:
			return timeoutErr()
		}
	}
}

// targetTrace 在一次攻擊／施法等待期間，有界記錄所有提及目標 objectID 的封包（動作／移動／出現／移除／攻擊），
// 供「MP 已扣但無動作」類逾時的事後判讀；述詞永不命中，只記錄。
type targetTrace struct {
	id     int32
	sentAt time.Time
	full   atomic.Bool // 已達上限：之後不再解析／格式化，控制負載
	mu     sync.Mutex
	lines  []string
}

const targetTraceMax = 8

func (t *targetTrace) pred(rp *ReceivedPacket) bool {
	if t.full.Load() {
		return false
	}
	var line string
	switch rp.Opcode() {
	case opWorldAction:
		r := rp.NewReader()
		if id, code := r.ReadD(), r.ReadC(); id == t.id {
			line = fmt.Sprintf("action %d", code)
		}
	case opMoveObject:
		if id, x, y, h := parseMoveObject(rp); id == t.id {
			line = fmt.Sprintf("move →(%d,%d)", x+headingDeltaX[h&7], y+headingDeltaY[h&7])
		}
	case opPutObject:
		if x, y, id, _, _ := parsePutObjectHead(rp); id == t.id {
			line = fmt.Sprintf("put (%d,%d) status %d", x, y, putObjectStatus(rp))
		}
	case opWorldRemoveObj:
		if rp.NewReader().ReadD() == t.id {
			line = "remove_object"
		}
	case opWorldAttack:
		r := rp.NewReader()
		a, att, tgt := r.ReadC(), r.ReadD(), r.ReadD()
		if att == t.id || tgt == t.id {
			line = fmt.Sprintf("attack action %d %d→%d", a, att, tgt)
		}
	}
	if line != "" {
		t.mu.Lock()
		t.lines = append(t.lines, fmt.Sprintf("%+dms %s", time.Since(t.sentAt)/time.Millisecond, line))
		if len(t.lines) >= targetTraceMax {
			t.full.Store(true)
		}
		t.mu.Unlock()
	}
	return false
}

func (t *targetTrace) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.lines) == 0 {
		return "等待期間沒有任何提及目標的封包"
	}
	return joinStrings(t.lines, ", ")
}

// targetDiag 描述目標在目前視野的狀態（存在／死亡／座標／距離）與 caster 狀態，供逾時診斷。
func (c *worldClient) targetDiag(id int32) string {
	px, py, _ := c.position()
	ox, oy, _, present := c.objectInfo(id)
	if !present {
		return fmt.Sprintf("目標 %d 不在視野 dead=%v；caster %s", id, c.npcDead(id), c.whereabouts())
	}
	return fmt.Sprintf("目標 %d 在 (%d,%d) 距離 %d dead=%v；caster %s", id, ox, oy, chebyshev(px, py, ox, oy), c.npcDead(id), c.whereabouts())
}

// targetLostReason 以實際封包證據判定目標是否已不可攻擊：S_ACTION 8／屍體姿態（dead），
// 或「送出時在視野、之後消失」（S_REMOVE_OBJECT／換圖）。presentAtSend=false 時不以單純不在表中當移除證據。
// 空字串表示目標仍在且存活。
func (c *worldClient) targetLostReason(id int32, presentAtSend bool) string {
	if c.npcDead(id) {
		return "已死亡"
	}
	if _, _, _, present := c.objectInfo(id); presentAtSend && !present {
		return "已從視野移除（S_REMOVE_OBJECT／換圖）"
	}
	return ""
}

// opAttack 近戰一次：自身收到 S_ATTACK(action 1, attacker=自己, target=怪) 為受理證據。
// 回傳傷害值（0 表示 MISS 或空揮）。
func (run *worldRun) opAttack(c *worldClient, targetID, tx, ty int32) (int32, error) {
	// 軌跡與送出時快照都在送出前就定，最快的移除／死亡封包也不會漏
	trace := &targetTrace{id: targetID, sentAt: time.Now()}
	tw := c.expect(trace.pred)
	defer c.cancel(tw)
	sendDiag := c.targetDiag(targetID)
	_, _, _, presentAtSend := c.objectInfo(targetID)
	w := c.expect(predAttackBy(c.charID, targetID, 1))
	if err := c.sendAttack(targetID, tx, ty); err != nil {
		c.cancel(w)
		return 0, err
	}
	sentAt := time.Now()
	rp, err := c.waitOrStop(w, run.cfg.OpTimeout, func() bool {
		return c.isDead() || c.targetLostReason(targetID, presentAtSend) != "" || c.overweightSince(sentAt)
	})
	if err != nil {
		if errors.Is(err, errStopped) && c.isDead() {
			return 0, fmt.Errorf("%w: 攻擊期間死亡", errInterrupted)
		}
		if errors.Is(err, errStopped) && c.overweightSince(sentAt) {
			return 0, fmt.Errorf("%w: 攻擊被 msg 110 拒絕（負重 %d%%）", errOverweight, c.weightPercent())
		}
		if errors.Is(err, errStopped) {
			return 0, fmt.Errorf("%w: 目標 %d %s（送出後 %dms）", errTargetLost, targetID, c.targetLostReason(targetID, presentAtSend), time.Since(sentAt)/time.Millisecond)
		}
		return 0, fmt.Errorf("等待攻擊受理: %w [送出時 %s；截止時 %s；封包: %s]%s", err, sendDiag, c.targetDiag(targetID), trace.String(), c.recentMessages())
	}
	r := rp.NewReader()
	_ = r.ReadC()
	_ = r.ReadD()
	_ = r.ReadD()
	return int32(r.ReadH()), nil
}

// manaDropTracker 以「有序 MP 下降」為施法受理證據：伺服器對扣魔與自然回魔都送 S_MANA_POINT
// （regen.go sendMPUpdatePacket、skill.go sendMpUpdate），且全服回魔在同一個 tick（tickCount%80）成批送出。
// 若回魔落在「送出前快照之後、伺服器扣魔之前」，客戶端會依序看到 before+N、before+N−M；兩者都不低於快照，
// 舊的「低於送出前快照」判法永遠不受理而假逾時。改為：每個 S_MANA_POINT 與「前一個觀測值」比較，
// 向下跳變才算扣魔（回魔只會向上），仍不接受任何單獨的動作封包替代。序列有界記錄供第一階段逾時診斷。
type manaDropTracker struct {
	mu     sync.Mutex
	before int32
	last   int32
	sentAt time.Time
	seq    []manaSample
	full   bool
}

type manaSample struct {
	mp int32
	at time.Duration
}

const manaTraceCap = 8

func newManaDropTracker(before int32) *manaDropTracker {
	return &manaDropTracker{before: before, last: before, sentAt: time.Now()}
}

// pred 由 dispatcher 逐封包呼叫；命中（向下跳變）後等待者即被移除，之後的 MP 封包不再進入。
func (t *manaDropTracker) pred(rp *ReceivedPacket) bool {
	if rp.Opcode() != opWorldMana {
		return false
	}
	mp := rp.NewReader().ReadD()
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.seq) < manaTraceCap {
		t.seq = append(t.seq, manaSample{mp: mp, at: time.Since(t.sentAt)})
	} else {
		t.full = true
	}
	drop := mp < t.last
	t.last = mp
	return drop
}

// String 列出送出前快照與等待期間收到的 MP 序列（相對送出的毫秒），供逾時診斷。
func (t *manaDropTracker) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "MP 序列 送出前 %d", t.before)
	if len(t.seq) == 0 {
		b.WriteString(" → 無 S_MANA_POINT")
		return b.String()
	}
	for _, s := range t.seq {
		fmt.Fprintf(&b, " → %d(+%dms)", s.mp, s.at/time.Millisecond)
	}
	if t.full {
		b.WriteString(" …")
	}
	return b.String()
}

// opCastAttack 攻擊技能：MP 比施法前減少 ＋ S_ATTACK(18) 的 caster、target 同時符合自身與目標。
// 目標 S_EFFECT 不含 caster，不能證明這次施法完成（可能是其他玩家的特效）。
// MP 不足（msg 278）回傳 errLowMana 供 runner 切回近戰。
func (run *worldRun) opCastAttack(c *worldClient, skillID, targetID, tx, ty int32) error {
	_, _, mpBefore, _ := c.vitals()
	if mpBefore <= 0 {
		return errLowMana
	}
	// 攻擊技能同樣會對旁觀者廣播同 caster 的施法 S_ACTION：送出前終止上一次尚未完成的治療旁觀者觀察
	run.supersedeHealTrack(c)
	// 軌跡與送出時快照都在送出前就定，最快的移除／死亡封包也不會漏
	trace := &targetTrace{id: targetID, sentAt: time.Now()}
	tw := c.expect(trace.pred)
	defer c.cancel(tw)
	sendDiag := c.targetDiag(targetID)
	_, _, _, presentAtSend := c.objectInfo(targetID)
	// 目前 MP 與等待者登記在同一臨界區：快照到登記之間若已套用回魔，追蹤器從回魔後的值起算
	manaTrack, mana := c.expectManaDrop()
	fail := c.expect(predMessage(msgNotEnoughMPWorld, msgCastFailWorld, msgOverweightCast))
	action := c.expect(predAttackBy(c.charID, targetID, 18))
	// 絕對截止在送出前建立：送出、受理等待與動作等待共用，不因階段切換延長
	deadlineAt := time.Now().Add(run.cfg.OpTimeout)
	if err := c.sendUseSpell(skillID, targetID, tx, ty); err != nil {
		c.cancel(mana)
		c.cancel(fail)
		c.cancel(action)
		return err
	}
	sentAt := time.Now()
	if err := run.waitCastOutcome(c, mana, fail, manaTrack, deadlineAt, sentAt, func() string {
		return fmt.Sprintf(" [送出時 %s；截止時 %s；封包: %s]", sendDiag, c.targetDiag(targetID), trace.String())
	}); err != nil {
		c.cancel(action)
		return err
	}
	// 受理（MP 下降）即記 ack 與該技能冷卻：伺服器已自處理時間起算全域冷卻，不等第二階段成功
	c.markCastAck(run.castReuse(skillID))
	// MP 已扣後仍全程監看明確拒絕（例如 msg 280：伺服器 LOS／距離判定失敗），不可把拒絕當成功。
	// 伺服器在扣 MP 後對「目標 nil／死亡／不同圖或 ShowID／隱身／超出 Ranged+2」靜默返回（skill_damage.go executeAttackSkill）：
	// 其中目標死亡（S_ACTION 8／屍體姿態）與目標移除（S_REMOVE_OBJECT／換圖）有封包證據，據此提前判 target_lost；
	// 自身死亡判 interrupted；其餘沒有證據的情況保留為真逾時，並附送出／截止時的目標與 caster 狀態與封包軌跡。
	_, err := run.waitActionOrReject(c, action, fail, sentAt, deadlineAt, func() error {
		if c.isDead() {
			return fmt.Errorf("%w: 施法期間死亡", errInterrupted)
		}
		if why := c.targetLostReason(targetID, presentAtSend); why != "" {
			return fmt.Errorf("%w: 目標 %d %s（送出後 %dms）", errTargetLost, targetID, why, time.Since(sentAt)/time.Millisecond)
		}
		return nil
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errRejected):
		return fmt.Errorf("%w: 對目標 %d", err, targetID)
	case errors.Is(err, errTargetLost), errors.Is(err, errInterrupted):
		return err
	default:
		return fmt.Errorf("MP 已扣但未收到對目標 %d 的攻擊動作: %w [送出時 %s；截止時 %s；封包: %s]%s", targetID, err, sendDiag, c.targetDiag(targetID), trace.String(), c.recentMessages())
	}
}

// errRejected：伺服器在受理後以系統訊息明確拒絕（msg 280 施法失敗＝LOS／距離等），不是逾時也不是成功。
var errRejected = errors.New("伺服器明確拒絕")

// waitActionOrReject 同時監看動作證據、明確拒絕訊息與 stop 條件（每 50ms 呼叫，回非 nil 即以該錯誤提前結束）；
// 回傳拒絕時附上訊息號與耗時。
func (run *worldRun) waitActionOrReject(c *worldClient, action, fail *pktWaiter, sentAt, deadlineAt time.Time, stop func() error) (*ReceivedPacket, error) {
	defer c.cancel(action)
	defer c.cancel(fail)
	// 絕對截止＝呼叫端送出前建立的 deadlineAt（MP 扣除後不重新起算）；tick 與 deadline 同時就緒時過期即逾時，不以截止後的狀態改判
	deadline := time.NewTimer(time.Until(deadlineAt))
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	expired := func() bool { return !time.Now().Before(deadlineAt) }
	for {
		// 迴圈入口與收到動作／拒絕後都核對截止：過期後到手的證據不得回成功，拒絕也不得在截止後才分類
		if expired() {
			return nil, errTimeout
		}
		select {
		case rp, ok := <-action.ch:
			if !ok {
				return nil, errClientClosed
			}
			if expired() {
				return nil, errTimeout
			}
			return rp, nil
		case rp, ok := <-fail.ch:
			if !ok {
				return nil, errClientClosed
			}
			if expired() {
				return nil, errTimeout
			}
			id, _ := parseMessageCode(rp)
			if id == msgOverweightCast {
				return nil, fmt.Errorf("%w: msg 316（負重 %d%%）", errOverweight, c.weightPercent())
			}
			return nil, fmt.Errorf("%w: msg %d 於送出後 %.0fms", errRejected, id, float64(time.Since(sentAt))/float64(time.Millisecond))
		case <-tick.C:
			if !time.Now().Before(deadlineAt) {
				return nil, errTimeout
			}
			err := stop()
			if !time.Now().Before(deadlineAt) {
				return nil, errTimeout
			}
			if err != nil {
				return nil, err
			}
		case <-deadline.C:
			return nil, errTimeout
		case <-c.dispatchDone:
			return nil, errClientClosed
		}
	}
}

// errTargetLost：受理後目標已被他人擊殺或已從視野移除，無攻擊動作可收；不計成功也不計失敗，另計 target_lost。
var errTargetLost = errors.New("目標已失效")

// opCastHeal 對自己施放治癒。
// 有 observer 在視野：MP 減少 ＋ 自身 S_EFFECT ＋ observer 收到施法動作 S_ACTION。
// 無 observer（回城補血等）：對自己的治療是權威可見的完成，須同時有 MP 扣除、自身 S_EFFECT，
// 以及 HP 上升或原本已滿 HP 三項證據才計成功（self_confirmed_heal），缺一即失敗；不以送出成功當通過。
func (run *worldRun) opCastHeal(c, obs *worldClient, skillID int32) error {
	x, y, _ := c.position()
	hpBefore, maxHPBefore, mpBefore, _ := c.vitals()
	if mpBefore <= 0 {
		return errLowMana
	}
	hpSeqBefore := c.hpIncreases()
	// 同一 actor 只允許一個在途的旁觀者觀察：任何新施法（不論 observer 是否在 15 格內，廣播範圍是 20 格）
	// 送出前都先終止上一次尚未完成者（記 superseded），避免舊 waiter 被這次的 S_ACTION 命中而假 confirmed。
	run.supersedeHealTrack(c)
	observerNear := run.observerInRange(c, obs)
	manaTrack, mana := c.expectManaDrop()
	fail := c.expect(predMessage(msgNotEnoughMPWorld, msgCastFailWorld, msgOverweightCast))
	self := c.expect(predEffectOn(c.charID))
	var seen *pktWaiter
	if observerNear {
		seen = obs.expect(predActionOf(c.charID))
	}
	cancelAll := func() {
		c.cancel(mana)
		c.cancel(fail)
		c.cancel(self)
		if seen != nil {
			obs.cancel(seen)
		}
	}
	// 絕對截止在送出前建立：送出與三項證據等待共用；鎖內讀到的狀態在截止後才成立一律是逾時
	deadlineAt := time.Now().Add(run.cfg.OpTimeout)
	if err := c.sendUseSpell(skillID, c.charID, x, y); err != nil {
		cancelAll()
		return err
	}
	sentAt := time.Now()
	// 單一 deadline 並行等待三項自身權威證據：MP 扣除、自身 S_EFFECT、HP 上升事件（或施法前已滿血）。
	// 三項齊全即成功，不因 observer 中途離開／重生而假逾時；observer 廣播只作覆蓋統計與漏廣播診斷。
	// 明確拒絕（msg 280／316）或死亡仍分別判為 rejected／interrupted；缺任一自身證據即逾時失敗。
	hpFullBefore := maxHPBefore > 0 && hpBefore >= maxHPBefore
	err := run.waitHealEvidence(c, mana, fail, self, sentAt, deadlineAt, hpSeqBefore, hpFullBefore, manaTrack, func() {
		c.markCastAck(run.castReuse(skillID)) // 受理即記，不等三證據齊全
	})
	if err != nil {
		if seen != nil {
			obs.cancel(seen)
		}
		return err
	}
	if seen != nil {
		// 旁觀者證據只是覆蓋診斷，不在操作關鍵路徑：三項自身證據齊全即返回；
		// 旁觀者等待交給有界的背景追蹤（仍以原操作時間窗為限），報告前統一收尾。
		run.trackHealBroadcast(c, obs, seen, sentAt, deadlineAt)
	} else {
		run.selfConfirmedHeals.Add(1)
	}
	return nil
}

// healTrack 單一在途的旁觀者觀察（每個 actor 最多一個）。
type healTrack struct {
	supersede chan struct{}
	done      chan struct{}
}

// supersedeHealTrack 終止該 actor 上一次尚未完成的旁觀者觀察並等它收尾（waiter 已 cancel 後才回）。
func (run *worldRun) supersedeHealTrack(c *worldClient) {
	c.healTrackMu.Lock()
	t := c.healTrack
	c.healTrack = nil
	c.healTrackMu.Unlock()
	if t == nil {
		return
	}
	select {
	case <-t.done:
		return
	default:
	}
	close(t.supersede)
	<-t.done
}

// trackHealBroadcast 在原操作的時間窗內等待 observer 的施法動作廣播：收到計 confirmed；
// 逾期計 missing 並記錄 observer 當時是否已死亡／換圖／離開視野；被下一次施法取代則記 superseded（不假稱任一方）。
// 事件的 At／Phase 一律用原 sentAt，另附診斷完成時間。
func (run *worldRun) trackHealBroadcast(c, obs *worldClient, seen *pktWaiter, sentAt, deadline time.Time) {
	t := &healTrack{supersede: make(chan struct{}), done: make(chan struct{})}
	c.healTrackMu.Lock()
	c.healTrack = t
	c.healTrackMu.Unlock()
	run.diagWG.Add(1)
	go func() {
		defer run.diagWG.Done()
		defer close(t.done)
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		outcome := "missing"
		select {
		case _, ok := <-seen.ch:
			if ok {
				run.healObserverConfirmed.Add(1)
				run.clearHealTrack(c, t)
				return
			}
		case <-t.supersede:
			outcome = "superseded"
		case <-timer.C:
		case <-obs.dispatchDone:
		}
		obs.cancel(seen)
		run.clearHealTrack(c, t)
		finishedAt := time.Now()
		ox, oy, _ := obs.position()
		cx, cy, _ := c.position()
		obs.stateMu.Lock()
		om := obs.mapID
		obs.stateMu.Unlock()
		c.stateMu.Lock()
		cm := c.mapID
		c.stateMu.Unlock()
		state := fmt.Sprintf("observer %s dead=%v map=%d→%d 距離=%d；診斷完成於 %s", obs.label, obs.isDead(), cm, om, chebyshev(cx, cy, ox, oy), finishedAt.Format(time.RFC3339Nano))
		if outcome == "superseded" {
			run.healBroadcastSuperseded.Add(1)
			run.noteAt(c, "cast_heal", "broadcast_superseded", sentAt, "旁觀者觀察尚未完成即被下一次施法取代（不計 confirmed／missing）；"+state)
			return
		}
		run.healBroadcastMissing.Add(1)
		run.noteAt(c, "cast_heal", "broadcast_missing", sentAt, "自身三項證據齊全，但 observer 在操作時間窗內未收到施法動作；"+state)
	}()
}

func (run *worldRun) clearHealTrack(c *worldClient, t *healTrack) {
	c.healTrackMu.Lock()
	if c.healTrack == t {
		c.healTrack = nil
	}
	c.healTrackMu.Unlock()
}

// waitHealEvidence 在單一 deadline 內同時監看 MP 扣除、自身特效、HP 上升事件、明確拒絕與死亡。
func (run *worldRun) waitHealEvidence(c *worldClient, mana, fail, self *pktWaiter, sentAt, deadlineAt time.Time, hpSeqBefore int64, hpFullBefore bool, manaTrack *manaDropTracker, onAccepted func()) error {
	defer c.cancel(mana)
	defer c.cancel(fail)
	defer c.cancel(self)
	// 絕對截止＝呼叫端送出前建立；vitals／isDead 持 stateMu 讀取返回後再核對截止，跨過截止才成立的證據或死亡都是逾時
	deadline := time.NewTimer(time.Until(deadlineAt))
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	manaOK, effectOK := false, false
	hpOK := hpFullBefore
	expired := func() bool { return !time.Now().Before(deadlineAt) }
	timeoutErr := func() error {
		hp, maxHP, _, _ := c.vitals()
		return fmt.Errorf("治療自身證據不足（MP 扣除=%v 特效=%v HP 上升=%v，HP %d/%d；%s）: %w%s", manaOK, effectOK, hpOK, hp, maxHP, manaTrack, errTimeout, c.recentMessages())
	}
	check := func() bool {
		if !hpOK {
			hp, maxHP, _, _ := c.vitals()
			hpOK = c.hpIncreases() > hpSeqBefore || (maxHP > 0 && hp >= maxHP)
		}
		return manaOK && effectOK && hpOK
	}
	rejectErr := func(rp *ReceivedPacket) error {
		id, _ := parseMessageCode(rp)
		switch id {
		case msgNotEnoughMPWorld:
			return errLowMana
		case msgOverweightCast:
			return fmt.Errorf("%w: 施法被 msg 316 拒絕（負重 %d%%）", errOverweight, c.weightPercent())
		}
		return fmt.Errorf("%w: msg %d 於送出後 %.0fms", errRejected, id, float64(time.Since(sentAt))/float64(time.Millisecond))
	}
	for {
		// 迴圈入口核對截止：送出本身跨過截止、或計時器與已填入的證據同時就緒，過期一律逾時（拒絕也不在截止後才分類）
		if expired() {
			return timeoutErr()
		}
		// 已到達的明確拒絕優先於成功判定：三證據與拒絕同時排隊時不得先回 success
		select {
		case rp, ok := <-fail.ch:
			if !ok {
				return errClientClosed
			}
			return rejectErr(rp)
		default:
		}
		if ok := check(); expired() {
			return timeoutErr()
		} else if ok {
			return nil
		}
		select {
		case _, ok := <-mana.ch:
			if !ok {
				return errClientClosed
			}
			if expired() {
				return timeoutErr()
			}
			manaOK = true
			if onAccepted != nil {
				onAccepted()
			}
		case _, ok := <-self.ch:
			if !ok {
				return errClientClosed
			}
			if expired() {
				return timeoutErr()
			}
			effectOK = true
		case rp, ok := <-fail.ch:
			if !ok {
				return errClientClosed
			}
			if expired() {
				return timeoutErr()
			}
			return rejectErr(rp)
		case <-tick.C:
			if expired() {
				return timeoutErr()
			}
			dead := c.isDead()
			if expired() {
				return timeoutErr()
			}
			if dead {
				return fmt.Errorf("%w: 施法期間死亡", errInterrupted)
			}
		case <-c.dispatchDone:
			return errClientClosed
		case <-deadline.C:
			return timeoutErr()
		}
	}
}

// observerInRange：observer 存活、同圖且在 15 格內（視野 20 格留餘裕）。
func (run *worldRun) observerInRange(c, obs *worldClient) bool {
	// 合格旁觀者的單一定義：存在、不是自己、連線中（dispatcher 未結束）、存活、同圖、<= 15 格。
	// 所有選 observer 的路徑（固定 observer、替代者、social chat）都走這裡，不再各自補檢查。
	if obs == nil || obs == c || obs.isClosed() || obs.isDead() {
		return false
	}
	cx, cy, _ := c.position()
	ox, oy, _ := obs.position()
	c.stateMu.Lock()
	cm := c.mapID
	c.stateMu.Unlock()
	obs.stateMu.Lock()
	om := obs.mapID
	obs.stateMu.Unlock()
	return cm == om && chebyshev(cx, cy, ox, oy) <= worldObserverMaxDist
}

var errLowMana = errors.New("MP 不足")

const (
	msgNotEnoughMPWorld uint16 = 278
	msgCastFailWorld    uint16 = 280
	msgOverweightCast   uint16 = 316
)

// waitCastOutcome 等 MP 扣除（有序下降）或立即拒絕；成功回傳時 fail 等待者保留給呼叫端繼續監看。
// 逾時附上等待期間的有界 MP 序列：能直接分辨「完全沒有 S_MANA_POINT」與「只有回魔沒有扣魔」。
// waitCastOutcome 等待施法受理（MP 下降）或受理前的明確拒絕。絕對截止由呼叫端在送出前建立。
// 每 50ms 核對自身死亡：伺服器對死亡角色的 C_USE_SPELL 在扣 MP 前靜默返回，截止前觀測到即 interrupted；
// 截止後才觀測到仍是逾時（isDead 持鎖返回後再核對截止）。目標消失在扣 MP 前不影響受理，不改分類，只出現在診斷。
// 逾時診斷附有界 MP 序列與呼叫端提供的 target／caster／封包軌跡摘要。
// 受理成功時保留 fail waiter 給第二階段（MP 已扣後伺服器仍可能以 msg 280 拒絕），只有失敗路徑才取消。
func (run *worldRun) waitCastOutcome(c *worldClient, mana, fail *pktWaiter, manaTrack *manaDropTracker, deadlineAt, sentAt time.Time, diag func() string) error {
	err := run.waitCastAccepted(c, mana, fail, manaTrack, deadlineAt, sentAt, diag)
	if err != nil {
		c.cancel(fail)
	}
	return err
}

func (run *worldRun) waitCastAccepted(c *worldClient, mana, fail *pktWaiter, manaTrack *manaDropTracker, deadlineAt, sentAt time.Time, diag func() string) error {
	defer c.cancel(mana)
	deadline := time.NewTimer(time.Until(deadlineAt))
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	expired := func() bool { return !time.Now().Before(deadlineAt) }
	timeoutErr := func() error {
		return fmt.Errorf("等待施法受理: %w [%s；%s]%s%s", errTimeout, manaTrack, c.castAckDiag(), diag(), c.recentMessages())
	}
	for {
		// 迴圈入口與收到受理／拒絕後都核對截止：送出跨過截止或計時器與 buffered 封包同時就緒時，過期仍是逾時
		if expired() {
			return timeoutErr()
		}
		select {
		case _, ok := <-mana.ch:
			if !ok {
				return errClientClosed
			}
			if expired() {
				return timeoutErr()
			}
			return nil
		case rp, ok := <-fail.ch:
			if !ok {
				return errClientClosed
			}
			if expired() {
				return timeoutErr()
			}
			id, _ := parseMessageCode(rp)
			switch id {
			case msgNotEnoughMPWorld:
				return errLowMana
			case msgOverweightCast:
				return fmt.Errorf("%w: 施法被 msg 316 拒絕（負重 %d%%）", errOverweight, c.weightPercent())
			}
			return fmt.Errorf("%w: msg %d（施法受理前）", errRejected, id)
		case <-tick.C:
			if expired() {
				return timeoutErr()
			}
			dead := c.isDead()
			if expired() {
				return timeoutErr()
			}
			if dead {
				return fmt.Errorf("%w: 施法受理前死亡（送出後 %dms）", errInterrupted, time.Since(sentAt)/time.Millisecond)
			}
		case <-c.dispatchDone:
			return errClientClosed
		case <-deadline.C:
			return timeoutErr()
		}
	}
}

// opPotion 喝一瓶治癒藥水：該堆疊數量更新或移除。
func (run *worldRun) opPotion(c *worldClient) error {
	st := c.findStack(run.m.Items.HealPotion)
	if st == nil || st.Count <= 0 {
		return fmt.Errorf("%w: 沒有治癒藥水 %d", errSkipped, run.m.Items.HealPotion)
	}
	w := c.expect(predItemChange(st.ObjectID))
	deadlineAt := time.Now().Add(run.cfg.OpTimeout) // 送出前建立的絕對截止
	if err := c.sendUseItem(st.ObjectID); err != nil {
		c.cancel(w)
		return err
	}
	// 等待中每 50ms 核對自身死亡（伺服器對死亡角色的 C_USE_ITEM 靜默返回）：截止前命中才是 interrupted，
	// 截止後才觀測到的死亡不得把真逾時翻案
	if _, err := c.waitUntil(w, deadlineAt, c.isDead); err != nil {
		if errors.Is(err, errStopped) {
			return fmt.Errorf("%w: 喝水期間死亡", errInterrupted)
		}
		hp, maxHP, _, _ := c.vitals()
		return fmt.Errorf("等待藥水消耗: %w (hp=%d/%d stack=%d×%d)%s", err, hp, maxHP, st.ObjectID, st.Count, c.recentMessages())
	}
	// 成功證據到達才記 ack：伺服器的藥水使用延遲自「處理」時間起算，下一瓶的合法 not-before 以此為下限（pacePotion）
	c.markPotionAck()
	return nil
}

// errInterrupted：操作期間角色死亡，伺服器依規則忽略請求；不計成功也不計失敗，另計 interrupted。
var errInterrupted = errors.New("操作被死亡中斷")

// opEquip 裝備指定武器：挑一件尚未裝備的該物品（同 ID 多把時避免點到已裝備者而變成脫下），
// 成功證據為 S_CHARSYNACK 0x42 該物件 equipped=1。
func (run *worldRun) opEquip(c *worldClient, itemID int32) error {
	st := c.findUnequippedStack(itemID)
	if st == nil {
		if c.anyEquipped(itemID) {
			return fmt.Errorf("%w: 武器 %d 只有已裝備的那一件", errSkipped, itemID)
		}
		return fmt.Errorf("%w: 背包沒有武器 %d", errSkipped, itemID)
	}
	w := c.expect(predEquipSlot(st.ObjectID, true))
	deadlineAt := time.Now().Add(run.cfg.OpTimeout) // 送出前建立的絕對截止
	if err := c.sendUseItem(st.ObjectID); err != nil {
		c.cancel(w)
		return err
	}
	if _, err := c.waitUntil(w, deadlineAt, c.isDead); err != nil {
		if errors.Is(err, errStopped) {
			return fmt.Errorf("%w: 換裝期間死亡", errInterrupted)
		}
		return fmt.Errorf("等待裝備確認 obj=%d: %w%s", st.ObjectID, err, c.recentMessages())
	}
	return nil
}

// opDropPickup 自丟自撿一瓶藥水：地面 PutObject → C_GET → S_REMOVE_OBJECT 且背包數量回復。
// 分別記錄 drop 與 pickup 延遲。
func (run *worldRun) opDropPickup(c *worldClient) error {
	itemID := run.m.Items.HealPotion
	st := c.findStack(itemID)
	if st == nil || st.Count < 2 {
		return fmt.Errorf("%w: 藥水不足 2 瓶", errSkipped)
	}
	before := c.committedCount(itemID)
	name := run.names.nameOf(itemID)
	px, py, _ := c.position()

	c.setOp("drop")
	dropStart := time.Now()
	// 只接受「自己這個 stack 扣 1 的證據之後、緊接出現在自己腳下」的同名地面物：
	// 同格鄰人同時丟同名物時，對方那瓶在自己的扣除之前到達，不會被選到（見 ownDropTracker）。
	tracker := &ownDropTracker{stackObjID: st.ObjectID, expectCount: st.Count - 1, selfID: c.charID, name: name, x: px, y: py}
	ground := c.expect(tracker.pred)
	if err := c.sendDrop(st.ObjectID, 1); err != nil {
		c.cancel(ground)
		run.finishOp(c, "drop", dropStart, err)
		return err
	}
	rp, err := c.wait(ground, run.cfg.OpTimeout)
	if err != nil {
		phase := "尚未收到自身 stack 扣除證據"
		if tracker.armed.Load() {
			phase = "已收到自身扣除但腳下未出現對應地面物"
		}
		err = fmt.Errorf("等待地面物出現（stack %d %d→%d，%s）: %w%s", st.ObjectID, st.Count, st.Count-1, phase, err, c.recentMessages())
		run.finishOp(c, "drop", dropStart, err)
		return err
	}
	_, _, groundID, _, _ := parsePutObjectHead(rp)
	// 丟棄的 -1 已登記後才會收到地面物封包；此時切換標籤
	run.finishOp(c, "drop", dropStart, nil)

	c.setOp("pickup")
	pickStart := time.Now()
	removed := c.expect(predRemoveObject(groundID))
	if err := c.sendPickup(groundID, 1); err != nil {
		c.cancel(removed)
		run.finishOp(c, "pickup", pickStart, err)
		return err
	}
	if _, err := c.wait(removed, run.cfg.OpTimeout); err != nil {
		err = fmt.Errorf("等待地面物移除: %w%s", err, c.recentMessages())
		run.finishOp(c, "pickup", pickStart, err)
		return err
	}
	err = run.waitUntil(run.cfg.OpTimeout, func() bool { return c.committedCount(itemID) == before })
	if err != nil {
		err = fmt.Errorf("撿取後藥水數量未回復 %d→%d: %w", before, c.countOf(itemID), err)
	}
	run.finishOp(c, "pickup", pickStart, err)
	return err
}

func (c *worldClient) sendDestroy(objID, count int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_DESTROY_ITEM)
	w.WriteD(objID)
	w.WriteD(count)
	return c.sendPkt(w)
}

// opDestroyLoot 銷毀一筆超出起始數量的掉落物：keep 為永不銷毀的物品 ID（金幣、藥水、卷軸、交易／倉庫／商店物），
// 其餘物品依 startCount 保留起始數量，超出部分（含與起始同 ID 的新掉落武器）以 C_DESTROY_ITEM 清理。
// 成功證據：該 objectID 的 S_REMOVE_INVENTORY 或數量更新。回傳是否找到可銷毀物。
func (run *worldRun) opDestroyLoot(c *worldClient, keep map[int32]bool, startCount map[int32]int64) (bool, error) {
	var target *invStack
	var destroyQty int32
	current := map[int32]int64{}
	stacks := c.inventorySnapshot()
	for _, st := range stacks {
		current[st.ItemID] += int64(st.Count)
	}
	for _, st := range stacks {
		if st.ItemID == 0 || keep[st.ItemID] || st.Count <= 0 {
			continue
		}
		excess := current[st.ItemID] - startCount[st.ItemID]
		if excess <= 0 {
			continue
		}
		copy := st
		target = &copy
		destroyQty = int32(excess)
		if destroyQty > st.Count {
			destroyQty = st.Count
		}
		break
	}
	if target == nil {
		return false, nil
	}
	w := c.expect(predItemChange(target.ObjectID))
	if err := c.sendDestroy(target.ObjectID, destroyQty); err != nil {
		c.cancel(w)
		return true, err
	}
	if _, err := c.wait(w, run.cfg.OpTimeout); err != nil {
		return true, fmt.Errorf("等待銷毀 %s(%d)×%d: %w%s", target.Name, target.ItemID, destroyQty, err, c.recentMessages())
	}
	return true, nil
}

// waitUntil 以短輪詢等待狀態條件（狀態由 dispatcher 更新）。
func (run *worldRun) waitUntil(timeout time.Duration, cond func() bool) error {
	deadline := time.Now().Add(timeout)
	for {
		if cond() {
			return nil
		}
		if time.Now().After(deadline) {
			return errTimeout
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// opRestart 死亡後重生：C_RESTART → 自身 PutObject。
func (run *worldRun) opRestart(c *worldClient) error {
	w := c.expect(predSelfPutObject(c.charID))
	if err := c.sendRestart(); err != nil {
		c.cancel(w)
		return err
	}
	if _, err := c.wait(w, run.cfg.OpTimeout*2); err != nil {
		return fmt.Errorf("等待重生落點: %w", err)
	}
	return nil
}

// opTeleport 書籤傳送：S_WORLD → 自身 PutObject，並比對預期落點。
func (run *worldRun) opTeleport(c *worldClient, bookmarkID int32, expect *worldLoc) error {
	st := c.findStack(run.m.Items.TeleportScroll)
	if st == nil || st.Count <= 0 {
		return fmt.Errorf("%w: 沒有傳送卷軸 %d", errSkipped, run.m.Items.TeleportScroll)
	}
	mapW := c.expect(predOpcode(opWorldMapID))
	putW := c.expect(predSelfPutObject(c.charID))
	_, _, heading := c.position()
	// 絕對截止在送出前建立，S_MapID 與自身 PutObject 兩段等待共用、不延長；
	// 伺服器對死亡角色的卷軸使用靜默返回（HandleUseItem Dead／HP<=0），截止前觀測到自身死亡即 interrupted，截止後不翻案
	deadlineAt := time.Now().Add(run.cfg.OpTimeout)
	if err := c.sendUseTeleportScroll(st.ObjectID, c.actor.MapID, bookmarkID); err != nil {
		c.cancel(mapW)
		c.cancel(putW)
		return err
	}
	sentAt := time.Now()
	mapRP, err := c.waitUntil(mapW, deadlineAt, c.isDead)
	if err != nil {
		c.cancel(putW)
		if errors.Is(err, errStopped) {
			return fmt.Errorf("%w: 傳送期間死亡（等待 S_MapID，送出後 %dms）", errInterrupted, time.Since(sentAt)/time.Millisecond)
		}
		return fmt.Errorf("等待 S_MapID: %w%s", err, c.recentMessages())
	}
	gotMap := int16(mapRP.NewReader().ReadH())
	rp, err := c.waitUntil(putW, deadlineAt, c.isDead)
	if err != nil {
		if errors.Is(err, errStopped) {
			return fmt.Errorf("%w: 傳送期間死亡（等待自身 PutObject，送出後 %dms）", errInterrupted, time.Since(sentAt)/time.Millisecond)
		}
		return fmt.Errorf("等待傳送後自身 PutObject: %w", err)
	}
	x, y, _, _, _ := parsePutObjectHead(rp)
	c.setPosition(x, y, heading)
	c.stateMu.Lock()
	c.mapID = gotMap
	c.stateMu.Unlock()
	if expect != nil && (x != expect.X || y != expect.Y || gotMap != expect.MapID) {
		return fmt.Errorf("傳送落點 (%d,%d) 地圖 %d 不符預期 (%d,%d) 地圖 %d", x, y, gotMap, expect.X, expect.Y, expect.MapID)
	}
	return nil
}

// opChat 一般聊天：observer 收到 S_SAY 且 sender 為自己、含唯一序號。
// predTradeAskReply：伺服器對 C_ASK_XCHG 的兩種拒絕回覆（S_MESSAGE type 9）：
// 「找不到交易對象。」（findFaceToFace 為 nil）與「<名字> 正在進行交易中。」（對方 TradePartnerID 過期）。
// 只比對這兩條，避免先到的無關 global／system chat 搶走一次性等待者而讓真正的拒絕訊息遺失。
func predTradeAskReply() func(*ReceivedPacket) bool {
	return func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opGlobalChat {
			return false
		}
		r := rp.NewReader()
		if r.ReadC() != 9 {
			return false
		}
		text := r.ReadS()
		return strings.Contains(text, "找不到交易對象") || strings.Contains(text, "正在進行交易中")
	}
}

// tradePartnerTileShared 列出 init 視野中站在 partner 格、且是本次壓測其他 bot（charID 已知）的物件；
// 空切片表示從 bot 可得的證據看不到歧義（仍可能有非 bot 玩家或視野尚未同步，送出後逾時診斷會再列）。
func (run *worldRun) tradePartnerTileShared(init, resp *worldClient) []string {
	rx, ry, _ := resp.position()
	byID := map[int32]*worldClient{}
	for _, o := range run.clients {
		if o != nil && o != init && o != resp && o.charID != 0 {
			byID[o.charID] = o
		}
	}
	init.mu.Lock()
	var shared []string
	for id, obj := range init.objects {
		if id == init.charID || id == resp.charID || obj.X != rx || obj.Y != ry {
			continue
		}
		if o, ok := byID[id]; ok {
			shared = append(shared, fmt.Sprintf("%s#%d", o.label, id))
		}
	}
	init.mu.Unlock()
	sort.Strings(shared)
	return shared
}

// tradeAskDiag 在等待 YN 逾時時組診斷（逾時本身不改判）：
//   - init 是否收到伺服器回覆（「找不到交易對象」→ 幾何；「正在進行交易中」→ 對方狀態過期）；
//   - resp 是否收到別人的 252（有人在搶對方）；
//   - 掃 run.clients 的邀請小環，列出本次 ASK 之後收到來自 init.charName 的 252 的實際 recipient；
//   - 雙方對 init 格與 partner 格的物件觀測（疊格第三者）與雙方自認座標／朝向／地圖／死亡／連線。
func (run *worldRun) tradeAskDiag(init, resp *worldClient, since time.Time, askReply, otherAsk *pktWaiter) string {
	reply := "未捕捉交易拒絕訊息"
	if rp := init.fired(askReply); rp != nil {
		r := rp.NewReader()
		_ = r.ReadC()
		reply = "init 收到交易拒絕「" + r.ReadS() + "」"
	}
	other := ""
	if rp := resp.fired(otherAsk); rp != nil {
		_, name := parseYesNo(rp)
		other = fmt.Sprintf("；resp 收到 %s 的交易詢問", name)
	}
	var recipients []string
	for _, c := range run.clients {
		if c == nil {
			continue
		}
		if hits := c.tradeInvitesFrom(init.charName, since); len(hits) > 0 {
			tag := c.label
			if c == resp {
				tag += "(partner)"
			}
			recipients = append(recipients, fmt.Sprintf("%s@%s", tag, hits[len(hits)-1].Format("15:04:05.000")))
		}
	}
	recv := "本次 ASK 後無任何 client 收到 init 的 252"
	if len(recipients) > 0 {
		recv = "實際收到 252 邀請: " + joinStrings(recipients, ",")
	}
	ix, iy, _ := init.position()
	rx, ry, _ := resp.position()
	return fmt.Sprintf(" [%s%s；%s；init 視野 partner 格 %v / init 格 %v；resp 視野 partner 格 %v / init 格 %v；%s；%s]",
		reply, other, recv,
		init.objectNamesAt(rx, ry), init.objectNamesAt(ix, iy), resp.objectNamesAt(rx, ry), resp.objectNamesAt(ix, iy),
		init.whereabouts(), resp.whereabouts())
}

func (run *worldRun) opChat(c, obs *worldClient, seq int64) error {
	marker := fmt.Sprintf("wl%d-%d", c.actor.Index, seq)
	w := obs.expect(predSayFrom(c.charID, marker))
	// 診斷用：伺服器對一般聊天會回送 sender 自己一份 S_SAY；收到與否只寫進逾時診斷，
	// 成功判據仍是 observer 收到廣播，絕不以 self echo 取代。
	self := c.expect(predSayFrom(c.charID, marker))
	startSnap := fmt.Sprintf("起始 sender %s / observer %s", c.whereabouts(), obs.whereabouts())
	if err := c.sendChat(marker); err != nil {
		obs.cancel(w)
		c.cancel(self)
		return err
	}
	if _, err := obs.wait(w, run.cfg.OpTimeout); err != nil {
		echo := c.fired(self) != nil // 非阻塞：未命中即取消
		sx, sy, _ := c.position()
		ox, oy, _ := obs.position()
		return fmt.Errorf("observer 未收到聊天: %w [self echo=%v；%s；逾時時 sender %s / observer %s 距離 %d]",
			err, echo, startSnap, c.whereabouts(), obs.whereabouts(), chebyshev(sx, sy, ox, oy))
	}
	c.cancel(self)
	return nil
}

// opPartyInvite 邀請 partner 組隊：partner 由 dispatcher 自動同意，邀請者收到 msg 424。
// 失敗（逾時或 952/415/416/417/423）時附上雙方座標／地圖／死亡／連線與 partner charID：
// 伺服器 PartySystem.Invite 以 7 格＋同地圖判 952，partner 死亡重生在遠處時會連續失敗直到它回家。
func (run *worldRun) opPartyInvite(c, partner *worldClient) error {
	w := c.expect(predMessage(424, 415, 416, 417, 423, 952))
	startSnap := fmt.Sprintf("起始 inviter %s / partner %s", c.whereabouts(), partner.whereabouts())
	if err := c.sendPartyInvite(partner.charID); err != nil {
		c.cancel(w)
		return err
	}
	diag := func() string {
		cx, cy, _ := c.position()
		px, py, _ := partner.position()
		return fmt.Sprintf(" [partner charID %d；%s；現在 inviter %s / partner %s 距離 %d]", partner.charID, startSnap, c.whereabouts(), partner.whereabouts(), chebyshev(cx, cy, px, py))
	}
	rp, err := c.wait(w, run.cfg.OpTimeout)
	if err != nil {
		return fmt.Errorf("等待組隊回應: %w%s%s", err, diag(), c.recentMessages())
	}
	if id, _ := parseMessageCode(rp); id != 424 {
		return fmt.Errorf("組隊未成立 msg#%d%s", id, diag())
	}
	return nil
}

// opPartyLeave 離隊：自身收到 420（離隊）或 418（解散）。
func (run *worldRun) opPartyLeave(c *worldClient) error {
	w := c.expect(predMessage(420, 418))
	if err := c.sendLeaveParty(); err != nil {
		c.cancel(w)
		return err
	}
	if _, err := c.wait(w, run.cfg.OpTimeout); err != nil {
		return fmt.Errorf("等待離隊訊息: %w%s", err, c.recentMessages())
	}
	return nil
}

// ---- NPC 商店 ----

type shopState struct {
	npcObjID int32
	opened   bool
}

// resolveNpc 以 manifest 的 gfx＋精確座標在視野中找 NPC objectID。
// fixture 放置的商人／倉庫 NPC 是靜態的，而熱點佈局同 gfx 商人每 3 格一個：
// 「最近的同 gfx」（且舊實作的距離是以上一次自身 PutObject 落點算的，不是目前位置）會拿到別人的商人，
// 之後對它送 buy 會因伺服器 HandleNpcAction 的 5 格規則被靜默丟棄而逾時。找不到就回錯誤，不退回最近者猜測。
func (run *worldRun) resolveNpc(c *worldClient, npc worldNpc) (int32, error) {
	if npc.ObjectID > 0 {
		// 已綁定 objectID：只檢查這個 ID 本身，任何不符都失敗，不改選精確座標或同 gfx 的其他候選
		if err := c.checkPinnedNpc(npc, npc.ObjectID); err != nil {
			return 0, fmt.Errorf("%s NPC %d pin %w%s", c.label, npc.NpcID, err, c.resolveNpcDiag(npc))
		}
		return npc.ObjectID, nil
	}
	if id := c.objectAtExact(npc.GfxID, npc.X, npc.Y); id != 0 {
		return id, nil
	}
	return 0, fmt.Errorf("%s 視野內 (%d,%d) 找不到 gfx=%d 的 NPC %d%s", c.label, npc.X, npc.Y, npc.GfxID, npc.NpcID, c.resolveNpcDiag(npc))
}

// checkPinnedNpc 核對指定 objectID 是否就是 manifest 這個 NPC：同圖、可見、gfx 相同、觀測座標等於 manifest 座標。
// 只回答「是／不是」，不提供替代候選。
func (c *worldClient) checkPinnedNpc(npc worldNpc, id int32) error {
	if cm := c.currentMap(); cm != npc.MapID {
		return fmt.Errorf("objID %d：目前地圖 %d ≠ NPC 地圖 %d", id, cm, npc.MapID)
	}
	ox, oy, gfx, ok := c.objectInfo(id)
	if !ok {
		return fmt.Errorf("objID %d 不在視野", id)
	}
	if gfx != npc.GfxID {
		return fmt.Errorf("objID %d gfx=%d ≠ %d", id, gfx, npc.GfxID)
	}
	if ox != npc.X || oy != npc.Y {
		return fmt.Errorf("objID %d 位於 (%d,%d) ≠ manifest 座標 (%d,%d)", id, ox, oy, npc.X, npc.Y)
	}
	return nil
}

// resolveNpcDiag 解析失敗時的唯讀診斷：自身座標／地圖、可見物件數、manifest 座標上實際站著什麼、
// 同 gfx 但座標不同的可見物件（有界）。只描述資料流狀態，不據此改選任何候選。
func (c *worldClient) resolveNpcDiag(npc worldNpc) string {
	px, py, _ := c.position()
	c.mu.Lock()
	total := 0
	var atExact, sameGfx []string
	for id, obj := range c.objects {
		if id == c.charID {
			continue
		}
		total++
		if obj.X == npc.X && obj.Y == npc.Y {
			atExact = append(atExact, fmt.Sprintf("%s#%d(gfx %d)", obj.Name, id, obj.Gfx))
		} else if obj.Gfx == npc.GfxID {
			sameGfx = append(sameGfx, fmt.Sprintf("%s#%d(%d,%d)", obj.Name, id, obj.X, obj.Y))
		}
	}
	c.mu.Unlock()
	sort.Strings(atExact)
	sort.Strings(sameGfx)
	const capList = 6
	more := ""
	if len(sameGfx) > capList {
		more = fmt.Sprintf(" …共 %d", len(sameGfx))
		sameGfx = sameGfx[:capList]
	}
	exact := "無"
	if len(atExact) > 0 {
		exact = joinStrings(atExact, " ")
	}
	same := "無"
	if len(sameGfx) > 0 {
		same = joinStrings(sameGfx, " ") + more
	}
	return fmt.Sprintf("（自身 (%d,%d) map %d，NPC 地圖 %d；可見物件 %d；該座標上: %s；同 gfx %d 其他位置: %s）",
		px, py, c.currentMap(), npc.MapID, total, exact, npc.GfxID, same)
}

// errNpcStale：快取的 NPC objectID 已不可用（不同圖／不在視野／gfx 不符／即時距離超過 5 格）；沒有送出任何封包。
var errNpcStale = errors.New("NPC 對話目標失效")

// verifyNpcTarget 在送出 NPC 動作前以即時狀態驗證快取 objectID：同圖、仍在可見物件表、gfx 相同、
// 以「物件觀測座標」對「自身目前座標」X／Y 各 <= 5（伺服器 HandleNpcAction 的規則，超過即靜默丟棄）。
func (run *worldRun) verifyNpcTarget(c *worldClient, st *shopState, npc worldNpc) error {
	if npc.ObjectID > 0 && st.npcObjID != npc.ObjectID {
		return fmt.Errorf("%w: 快取 objID %d ≠ manifest pin %d", errNpcStale, st.npcObjID, npc.ObjectID)
	}
	if cm := c.currentMap(); cm != npc.MapID {
		return fmt.Errorf("%w: 目前地圖 %d ≠ NPC 地圖 %d", errNpcStale, cm, npc.MapID)
	}
	ox, oy, gfx, ok := c.objectInfo(st.npcObjID)
	if !ok {
		return fmt.Errorf("%w: objID %d 不在視野", errNpcStale, st.npcObjID)
	}
	if gfx != npc.GfxID {
		return fmt.Errorf("%w: objID %d gfx=%d ≠ %d", errNpcStale, st.npcObjID, gfx, npc.GfxID)
	}
	// fixture 的商人／倉庫 NPC 是靜態的：觀測座標必須等於 manifest 精確座標，
	// 否則在 5 格內的另一個同 gfx 商人（熱點每 3 格一個）仍會通過距離檢查而被沿用。
	if ox != npc.X || oy != npc.Y {
		return fmt.Errorf("%w: objID %d 位於 (%d,%d) ≠ manifest NPC %d 座標 (%d,%d)", errNpcStale, st.npcObjID, ox, oy, npc.NpcID, npc.X, npc.Y)
	}
	px, py, _ := c.position()
	if abs32(px-ox) > npcActionRange || abs32(py-oy) > npcActionRange {
		return fmt.Errorf("%w: objID %d 位於 (%d,%d)，自身 (%d,%d) 超過 %d 格", errNpcStale, st.npcObjID, ox, oy, px, py, npcActionRange)
	}
	return nil
}

// npcTargetDiag 把 NPC objectID／觀測座標／自身座標／地圖串成逾時診斷。
func (c *worldClient) npcTargetDiag(objID int32) string {
	px, py, _ := c.position()
	if ox, oy, gfx, ok := c.objectInfo(objID); ok {
		return fmt.Sprintf("（npc objID %d gfx=%d 於 (%d,%d)，自身 (%d,%d) map %d）", objID, gfx, ox, oy, px, py, c.currentMap())
	}
	return fmt.Sprintf("（npc objID %d 不在視野，自身 (%d,%d) map %d）", objID, px, py, c.currentMap())
}

// openNpc 首次對話取得 S_HYPERTEXT。
func (run *worldRun) openNpc(c *worldClient, st *shopState) error {
	if st.opened {
		return nil
	}
	w := c.expect(predOpcode(opHypertext))
	if err := c.sendDialog(st.npcObjID); err != nil {
		c.cancel(w)
		return err
	}
	// 等待期間即時觀測死亡（每 50ms）：伺服器對死亡角色的 NPC 請求不回應，立刻判 interrupted，
	// 不等逾時、也不在逾時後只憑「已死」改判（waitOrStop 只在等待中命中才回 errStopped）。
	if _, err := c.waitOrStop(w, run.cfg.OpTimeout, c.isDead); err != nil {
		if errors.Is(err, errStopped) {
			return fmt.Errorf("%w: 等待 NPC 對話期間死亡%s", errInterrupted, c.npcTargetDiag(st.npcObjID))
		}
		return fmt.Errorf("等待 NPC 對話: %w%s", err, c.npcTargetDiag(st.npcObjID))
	}
	st.opened = true
	return nil
}

// sellListRow 是 S_SELL_LIST（NPC 賣給玩家）的一列。
type sellListRow struct {
	Index int32
	Price int32
	Name  string
}

func parseSellList(rp *ReceivedPacket) (npcObjID int32, rows []sellListRow) {
	r := rp.NewReader()
	npcObjID = r.ReadD()
	n := int(r.ReadH())
	for i := 0; i < n && r.Remaining() > 0; i++ {
		var row sellListRow
		row.Index = r.ReadD()
		_ = r.ReadH()
		row.Price = r.ReadD()
		row.Name = r.ReadS()
		statusLen := int(r.ReadC())
		if statusLen > 0 {
			_ = r.ReadBytes(statusLen)
		}
		rows = append(rows, row)
	}
	return
}

// opShopBuy：對話 → "buy" 取清單 → C_Result type 0 → 金幣與物品更新。
// 實際扣款 = 列表價 + 戰爭稅 15% + 城堡稅（manifest npcs[].castle_tax_rate），不以列表價為總成本。
func (run *worldRun) opShopBuy(c *worldClient, st *shopState, castleTaxRate int32) error {
	return run.opShopBuyQty(c, st, castleTaxRate, run.m.Items.ShopBuyQty)
}

// opShopBuyQty 以指定數量購買（補給用）。
func (run *worldRun) opShopBuyQty(c *worldClient, st *shopState, castleTaxRate int32, qty int32) error {
	it := run.m.Items
	if err := run.openNpc(c, st); err != nil {
		return err
	}
	// 基準餘額與基準序號在同一把鎖下取出（已登記帳本的 shadow），之後任何已證實掉落都以提交序號 > 基準計入，
	// 不論掉落發生在等待清單期間或送出購買之後；已含在基準裡的掉落（即使同一 tick 時間戳）不會重算。
	before, since := c.balanceSnapshot(it.Gold, it.ShopBuy)
	goldBefore, itemBefore := before[it.Gold], before[it.ShopBuy]
	price := shopPaymentForListPrice(it.ShopBuyPrice, qty, castleTaxRate)
	if goldBefore < price {
		return fmt.Errorf("%w: 金幣 %d 不足購買 %d", errSkipped, goldBefore, price)
	}
	list := c.expect(predOpcode(opWorldSellList))
	if err := c.sendAction(st.npcObjID, "buy"); err != nil {
		c.cancel(list)
		return err
	}
	rp, err := c.waitOrStop(list, run.cfg.OpTimeout, c.isDead)
	if err != nil {
		if errors.Is(err, errStopped) {
			return fmt.Errorf("%w: 等待商店清單期間死亡%s", errInterrupted, c.npcTargetDiag(st.npcObjID))
		}
		return fmt.Errorf("等待商店清單: %w%s%s", err, c.npcTargetDiag(st.npcObjID), c.recentMessages())
	}
	_, rows := parseSellList(rp)
	want := run.names.nameOf(it.ShopBuy)
	var row *sellListRow
	for i := range rows {
		if baseItemName(rows[i].Name) == want {
			row = &rows[i]
			break
		}
	}
	if row == nil {
		return fmt.Errorf("商店清單沒有 %s（%d 列）", want, len(rows))
	}
	if row.Price != it.ShopBuyPrice {
		return fmt.Errorf("商店列表價 %d 與 manifest shop_buy_price %d 不符", row.Price, it.ShopBuyPrice)
	}
	if err := c.sendBuySell(st.npcObjID, 0, row.Index, qty); err != nil {
		return err
	}
	// 精確差值：扣款 ＋ 僅限「已由 msg 143／813 證實」且發生在基準快照之後的掉落增額；
	// 無證據的增額不會讓條件成立，會逾時失敗。
	err = run.waitUntil(run.cfg.OpTimeout, func() bool {
		loot := c.explainedGainsSince(it.Gold, since)
		lootItem := c.explainedGainsSince(it.ShopBuy, since)
		return c.committedCount(it.Gold) == goldBefore-price+loot && c.committedCount(it.ShopBuy) == itemBefore+int64(qty)+lootItem
	})
	if err != nil {
		return fmt.Errorf("購買後資產不符: 金幣 %d→%d（預期 %d＋已證實掉落 %d）物品 %d→%d（預期 %d＋已證實掉落 %d）: %w%s",
			goldBefore, c.countOf(it.Gold), goldBefore-price, c.explainedGainsSince(it.Gold, since),
			itemBefore, c.countOf(it.ShopBuy), itemBefore+int64(qty), c.explainedGainsSince(it.ShopBuy, since), err, c.recentMessages())
	}
	return nil
}

// opShopSell：對話 → "sell" 取收購清單（objID, price）→ C_Result type 1 → 物品減少、金幣增加。
func (run *worldRun) opShopSell(c *worldClient, st *shopState) error {
	it := run.m.Items
	if err := run.openNpc(c, st); err != nil {
		return err
	}
	stack := c.findStack(it.ShopSell)
	if stack == nil || int64(stack.Count) < int64(it.ShopSellQty) {
		return fmt.Errorf("%w: 可賣物 %d 不足", errSkipped, it.ShopSell)
	}
	goldBefore := c.countOf(it.Gold)
	itemBefore := c.countOf(it.ShopSell)
	list := c.expect(predOpcode(opWorldBuyList))
	if err := c.sendAction(st.npcObjID, "sell"); err != nil {
		c.cancel(list)
		return err
	}
	rp, err := c.wait(list, run.cfg.OpTimeout)
	if err != nil {
		return fmt.Errorf("等待收購清單: %w%s", err, c.recentMessages())
	}
	r := rp.NewReader()
	_ = r.ReadD()
	n := int(r.ReadH())
	var price int32 = -1
	for i := 0; i < n && r.Remaining() >= 8; i++ {
		obj, p := r.ReadD(), r.ReadD()
		if obj == stack.ObjectID {
			price = p
		}
	}
	if price < 0 {
		return fmt.Errorf("收購清單不含物品 %d（%d 列）", it.ShopSell, n)
	}
	if price != it.ShopSellPrice {
		return fmt.Errorf("收購價 %d 與 manifest shop_sell_price %d 不符", price, it.ShopSellPrice)
	}
	if err := c.sendBuySell(st.npcObjID, 1, stack.ObjectID, it.ShopSellQty); err != nil {
		return err
	}
	earn := int64(price) * int64(it.ShopSellQty)
	err = run.waitUntil(run.cfg.OpTimeout, func() bool {
		return c.committedCount(it.Gold) == goldBefore+earn && c.committedCount(it.ShopSell) == itemBefore-int64(it.ShopSellQty)
	})
	if err != nil {
		return fmt.Errorf("賣出後資產不符: 金幣 %d→%d（預期 %d）: %w%s", goldBefore, c.countOf(it.Gold), goldBefore+earn, err, c.recentMessages())
	}
	return nil
}

// ---- 倉庫 ----

// openWarehouseW 送 retrieve 取清單。
func (run *worldRun) openWarehouseW(c *worldClient, st *shopState) ([]warehouseRow, error) {
	if err := run.openNpc(c, st); err != nil {
		return nil, err
	}
	w := c.expect(predOpcode(opRetrieve))
	if err := c.sendAction(st.npcObjID, "retrieve"); err != nil {
		c.cancel(w)
		return nil, err
	}
	rp, err := c.wait(w, run.cfg.OpTimeout)
	if err != nil {
		return nil, fmt.Errorf("等待倉庫清單: %w%s", err, c.recentMessages())
	}
	_, _, rows, _ := parseRetrieveList(rp)
	return rows, nil
}

// opWarehouseCycle 存入 → 取清單 → 領出；分別記錄 deposit / withdraw / cycle。
// 回傳是否完成一次領出（供手續費核對）。
func (run *worldRun) opWarehouseCycle(c *worldClient, st *shopState) (withdrew bool, err error) {
	it := run.m.Items
	cycleStart := time.Now()
	goldBefore := c.countOf(it.Gold)
	itemBefore := c.countOf(it.WhItem)
	stack := c.findStack(it.WhItem)
	if stack == nil || int64(stack.Count) < int64(it.WhCount) {
		err = fmt.Errorf("%w: 倉庫物品 %d 不足", errSkipped, it.WhItem)
		run.finishOp(c, "warehouse_cycle", cycleStart, err)
		return false, err
	}
	if goldBefore < int64(it.WhFee) {
		err = fmt.Errorf("%w: 金幣不足以付手續費", errSkipped)
		run.finishOp(c, "warehouse_cycle", cycleStart, err)
		return false, err
	}
	if err = run.openNpc(c, st); err != nil {
		run.finishOp(c, "warehouse_cycle", cycleStart, err)
		return false, err
	}

	depositStart := time.Now()
	dw := c.expect(predItemChange(stack.ObjectID))
	if err = c.sendBuySell(st.npcObjID, 2, stack.ObjectID, it.WhCount); err != nil {
		c.cancel(dw)
	} else if _, err = c.wait(dw, run.cfg.OpTimeout); err != nil {
		err = fmt.Errorf("等待存入更新: %w%s", err, c.recentMessages())
	} else if got := c.countOf(it.WhItem); got != itemBefore-int64(it.WhCount) {
		err = fmt.Errorf("存入後數量不符 %d→%d", itemBefore, got)
	}
	run.finishOp(c, "warehouse_deposit", depositStart, err)
	if err != nil {
		run.finishOp(c, "warehouse_cycle", cycleStart, err)
		return false, err
	}

	withdrawStart := time.Now()
	rows, err := run.openWarehouseW(c, st)
	var row *warehouseRow
	if err == nil {
		want := run.names.nameOf(it.WhItem)
		for i := range rows {
			if rows[i].Name == want && rows[i].Count >= it.WhCount {
				row = &rows[i]
				break
			}
		}
		if row == nil {
			err = fmt.Errorf("倉庫清單找不到 %s（%d 列）", want, len(rows))
		}
	}
	if err == nil {
		err = c.sendBuySell(st.npcObjID, 3, row.ObjectID, it.WhCount)
	}
	if err == nil {
		err = run.waitUntil(run.cfg.OpTimeout, func() bool {
			return c.committedCount(it.WhItem) == itemBefore && c.committedCount(it.Gold) == goldBefore-int64(it.WhFee)
		})
		if err != nil {
			err = fmt.Errorf("領出後資產不符: 物品 %d→%d 金幣 %d→%d（預期 %d）: %w%s",
				itemBefore, c.countOf(it.WhItem), goldBefore, c.countOf(it.Gold), goldBefore-int64(it.WhFee), err, c.recentMessages())
		}
	}
	run.finishOp(c, "warehouse_withdraw", withdrawStart, err)
	run.finishOp(c, "warehouse_cycle", cycleStart, err)
	return err == nil, err
}

// ---- 雙人交易 ----

// opTrade 對稱交易，另記 trade_confirm：雙方送出確認到雙方收到 S_TRADESTATUS=0。
func (run *worldRun) opTrade(init, resp *worldClient) error {
	it := run.m.Items
	timeout := run.cfg.OpTimeout
	pair := []*worldClient{init, resp}
	goldBefore := [2]int64{init.countOf(it.Gold), resp.countOf(it.Gold)}
	itemBefore := [2]int64{init.countOf(it.TradeItem), resp.countOf(it.TradeItem)}
	for i, c := range pair {
		if goldBefore[i] < int64(it.TradeGold) || itemBefore[i] < int64(it.TradeCount) {
			return fmt.Errorf("%w: %s 金幣／物品不足交易", errSkipped, c.label)
		}
	}
	// 送出前歧義檢查：C_ASK_XCHG 不帶目標，伺服器 findFaceToFace 依 AOI 順序取 init 面前格第一個朝向相反的玩家。
	// 熱點下 partner 格若還疊著另一個 bot，邀請可能送到第三者，partner 永遠收不到 252 → 真逾時。
	// 這裡只以 init 視野中「其他 bot 的 charID」為證據（非 bot 的玩家不可判定，仍交給送出後的 tradeAskDiag），
	// 成立就 pre-send idle（errNoAction：不計 attempt／completed／逾時），本槽不送任何封包。
	if shared := run.tradePartnerTileShared(init, resp); len(shared) > 0 {
		rx, ry, _ := resp.position()
		return fmt.Errorf("%w: partner 格 (%d,%d) 同時站著其他 bot %s，C_ASK_XCHG 無目標欄位可能送錯對象", errNoAction, rx, ry, joinStrings(shared, ","))
	}
	// 所有等待者集中登記，任何失敗路徑都取消，不在兩邊的 waiters 留下殘餘
	var pending []struct {
		c *worldClient
		w *pktWaiter
	}
	track := func(c *worldClient, w *pktWaiter) *pktWaiter {
		pending = append(pending, struct {
			c *worldClient
			w *pktWaiter
		}{c, w})
		return w
	}
	defer func() {
		for _, p := range pending {
			p.c.cancel(p.w)
		}
	}()
	fail := func(err error) error {
		_ = init.sendPkt(packet.NewWriterWithOpcode(packet.C_OPCODE_CANCEL_XCHG))
		_ = resp.sendPkt(packet.NewWriterWithOpcode(packet.C_OPCODE_CANCEL_XCHG))
		time.Sleep(200 * time.Millisecond)
		return err
	}

	// 1. 發起 → 對方 S_Message_YN(252)
	ask := track(resp, resp.expect(func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opYesNo {
			return false
		}
		t, name := parseYesNo(rp)
		return t == 252 && name == init.charName
	}))
	// 逾時診斷用等待者（不影響成功判據）：init 收到的伺服器回覆（找不到對象／對方交易中）、
	// resp 收到的「別人」的交易邀請。用等待者而非 recent 環：熱點下 32 格環在 5 秒內必然轉掉。
	askReply := track(init, init.expect(predTradeAskReply()))
	otherAsk := track(resp, resp.expect(func(rp *ReceivedPacket) bool {
		if rp.Opcode() != opYesNo {
			return false
		}
		t, name := parseYesNo(rp)
		return t == 252 && name != init.charName
	}))
	openW := [2]*pktWaiter{track(init, init.expect(predOpcode(opTradeOpen))), track(resp, resp.expect(predOpcode(opTradeOpen)))}
	askStart := time.Now()
	if err := init.sendPkt(packet.NewWriterWithOpcode(packet.C_OPCODE_ASK_XCHG)); err != nil {
		return fail(err)
	}
	if _, err := resp.wait(ask, timeout); err != nil {
		return fail(fmt.Errorf("等待交易確認視窗: %w%s", err, run.tradeAskDiag(init, resp, askStart, askReply, otherAsk)))
	}
	// 2. 接受 → 雙方 S_TRADE
	if err := resp.sendTradeAnswerW(true); err != nil {
		return fail(err)
	}
	for i, c := range pair {
		if _, err := c.wait(openW[i], timeout); err != nil {
			return fail(fmt.Errorf("%s 等待交易視窗: %w", c.label, err))
		}
	}
	// 3. 加入金幣與物品：各自等自己側與對方側的「金幣」與「交易物品」各一筆。
	// 兩個等待者的述詞必須不同（panel＋名稱），否則同一筆金幣封包會同時滿足兩者、未確認物品就送出 ACCEPT。
	type panelWait struct{ w [2][2]*pktWaiter }
	var waits [2]panelWait
	goldName := run.names.nameOf(it.Gold)
	itemName := run.names.nameOf(it.TradeItem)
	for i, c := range pair {
		for panel := 0; panel < 2; panel++ {
			waits[i].w[panel][0] = track(c, c.expect(predTradeAdd(byte(panel), goldName)))
			waits[i].w[panel][1] = track(c, c.expect(predTradeAdd(byte(panel), itemName)))
		}
	}
	for _, c := range pair {
		item := c.findStack(it.TradeItem)
		if item == nil {
			return fail(fmt.Errorf("%s 找不到交易物品", c.label))
		}
		if err := c.sendTradeAddW(0, it.TradeGold); err != nil {
			return fail(err)
		}
		if err := c.sendTradeAddW(item.ObjectID, it.TradeCount); err != nil {
			return fail(err)
		}
	}
	for i, c := range pair {
		for panel := 0; panel < 2; panel++ {
			for n := 0; n < 2; n++ {
				if _, err := c.wait(waits[i].w[panel][n], timeout); err != nil {
					return fail(fmt.Errorf("%s 等待交易清單(panel %d): %w", c.label, panel, err))
				}
			}
		}
	}
	// 4. 雙方確認 → S_TRADESTATUS 0（單獨量測 trade_confirm）
	statusW := [2]*pktWaiter{track(init, init.expect(predOpcode(opTradeStatus))), track(resp, resp.expect(predOpcode(opTradeStatus)))}
	confirmStart := time.Now()
	for _, c := range pair {
		if err := c.sendPkt(packet.NewWriterWithOpcode(packet.C_OPCODE_ACCEPT_XCHG)); err != nil {
			return fail(err)
		}
	}
	var confirmErr error
	for i, c := range pair {
		rp, err := c.wait(statusW[i], timeout)
		if err != nil {
			confirmErr = fmt.Errorf("%s 等待交易結果: %w", c.label, err)
			break
		}
		if status := rp.NewReader().ReadC(); status != 0 {
			confirmErr = fmt.Errorf("%s 交易被取消 (status=%d)%s", c.label, status, c.recentMessages())
			break
		}
	}
	if confirmErr == nil {
		// 5. 對稱交換後資產應回到原值
		confirmErr = run.waitUntil(timeout, func() bool {
			for i, c := range pair {
				if c.committedCount(it.Gold) != goldBefore[i] || c.committedCount(it.TradeItem) != itemBefore[i] {
					return false
				}
			}
			return true
		})
		if confirmErr != nil {
			confirmErr = fmt.Errorf("交易後資產不符: %w", confirmErr)
		}
	}
	run.finishOp(init, "trade_confirm", confirmStart, confirmErr)
	if confirmErr != nil {
		return fail(confirmErr)
	}
	return nil
}
