package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
)

// 負載模式使用的 opcode（與 internal/net/packet/opcodes.go 相同數值）。
const (
	opInvList     = packet.S_OPCODE_ADD_INVENTORY_BATCH // 5
	opAddItem     = packet.S_OPCODE_ADD_ITEM            // 15
	opItemCount   = packet.S_OPCODE_CHANGE_ITEM_USE     // 24
	opRemoveItem  = packet.S_OPCODE_REMOVE_INVENTORY    // 57
	opPutObject   = packet.S_OPCODE_PUT_OBJECT          // 87
	opMoveObject  = packet.S_OPCODE_MOVE_OBJECT         // 10
	opYesNo       = packet.S_OPCODE_YES_NO              // 219
	opTradeOpen   = packet.S_OPCODE_TRADE               // 52
	opTradeAdd    = packet.S_OPCODE_TRADEADDITEM        // 35
	opTradeStatus = packet.S_OPCODE_TRADESTATUS         // 112
	opRetrieve    = packet.S_OPCODE_RETRIEVE_LIST       // 176
	opMessageCode = packet.S_OPCODE_MESSAGE_CODE        // 71
	opHypertext   = packet.S_OPCODE_HYPERTEXT           // 39
	opGlobalChat  = packet.S_OPCODE_MESSAGE             // 243
)

// errClientClosed 代表連線已斷，所有等待立即失敗。
var errClientClosed = errors.New("連線已關閉")

// errTimeout 代表等待指定封包逾時。
var errTimeout = errors.New("等待封包逾時")

// seenObject 是曾經可見的物件（玩家或 NPC）。
type seenObject struct {
	X, Y int32
	Gfx  uint16
	Name string
}

// invStack 是 bot 追蹤的背包物品（以伺服器封包為準）。
type invStack struct {
	ObjectID int32
	ItemID   int32 // 由名稱對應；對不到為 0（同名物品以最小 ID 代表，world 模式另以 DescID/Bless 區分）
	Name     string
	Count    int32
	InvGfx   uint16
	DescID   uint16 // itemdesc_id（S_AddItem / S_InvList 第二欄）
	Bless    byte   // Login38 未鑑定物品以 3 隱藏祝福狀態，Godot 傳實際值
}

// botClient 是負載模式的無頭客戶端：每連線一個收包 goroutine 獨立解密，
// 操作端以 waitFor 依條件取包；未命中的封包留在 backlog 供後續等待使用。
type botClient struct {
	label   string
	index   int
	conn    net.Conn
	cipher  *l1net.Cipher
	verbose bool
	names   *itemNameIndex

	charName string
	charID   int32
	x, y     int32
	heading  byte

	mu      sync.Mutex
	inv     map[int32]*invStack
	objects map[int32]seenObject // 可見物件快照（S_PUT_OBJECT / S_REMOVE_OBJECT）

	overflows atomic.Int64 // 收包緩衝溢出次數（丟棄最舊封包）
	// evicted：登入期 backlog 達上限而被淘汰的最舊封包數；onEvict 讓上層在淘汰當下先保住與順序無關的狀態
	//（world 模式：S_WORLD 地圖、S_OwnCharStatus、S_EquipmentSlot 0x42），否則熱點登入時其他 bot 的廣播會把
	// enterworld 最早的幾個封包擠出 backlog，之後 startDispatcher 重放時這些狀態就永久遺失。
	evicted atomic.Int64
	onEvict func(*ReceivedPacket)

	packets chan *ReceivedPacket
	done    chan struct{}
	readErr error
	backlog []*ReceivedPacket

	closeOnce sync.Once
}

const (
	botPacketBuffer = 4096
	botBacklogMax   = 512
)

func dialBot(addr, label string, index int, names *itemNameIndex, verbose bool) (*botClient, error) {
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("連線失敗: %w", err)
	}
	return &botClient{
		label:   label,
		index:   index,
		conn:    conn,
		verbose: verbose,
		names:   names,
		inv:     map[int32]*invStack{},
		objects: map[int32]seenObject{},
		packets: make(chan *ReceivedPacket, botPacketBuffer),
		done:    make(chan struct{}),
	}, nil
}

func (b *botClient) close() {
	b.closeOnce.Do(func() {
		b.conn.Close()
	})
}

// readFrameRaw 同步讀一個框架（僅握手期使用，收包 goroutine 尚未啟動）。
func (b *botClient) readFrameRaw(timeout time.Duration) ([]byte, error) {
	b.conn.SetReadDeadline(time.Now().Add(timeout))
	var header [2]byte
	if _, err := io.ReadFull(b.conn, header[:]); err != nil {
		return nil, err
	}
	totalLen := int(binary.LittleEndian.Uint16(header[:]))
	if totalLen < 3 {
		return nil, fmt.Errorf("框架長度無效: %d", totalLen)
	}
	payload := make([]byte, totalLen-2)
	if _, err := io.ReadFull(b.conn, payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// startReader 啟動收包 goroutine；只有它呼叫 cipher.Decrypt。
func (b *botClient) startReader() {
	go func() {
		defer close(b.done)
		for {
			b.conn.SetReadDeadline(time.Now().Add(10 * time.Minute))
			payload, err := b.readFrameRaw(10 * time.Minute)
			if err != nil {
				b.readErr = err
				return
			}
			b.cipher.Decrypt(payload)
			if b.verbose {
				fmt.Printf("  [%s] ← RX opcode=%d len=%d\n", b.label, payload[0], len(payload))
			}
			select {
			case b.packets <- &ReceivedPacket{Raw: payload}:
			default:
				// 緩衝滿：丟棄最舊一筆以保留最新狀態；計入溢出，整體結果判為失敗
				b.overflows.Add(1)
				select {
				case <-b.packets:
				default:
				}
				b.packets <- &ReceivedPacket{Raw: payload}
			}
		}
	}()
}

// send 加密並送出（同一連線的送出只由其操作 goroutine 呼叫）。
func (b *botClient) send(w *packet.Writer) error {
	data := w.Bytes()
	if b.verbose {
		fmt.Printf("  [%s] → TX opcode=%d len=%d\n", b.label, data[0], len(data))
	}
	encrypted := make([]byte, len(data))
	copy(encrypted, data)
	if b.cipher != nil {
		b.cipher.Encrypt(encrypted)
	}
	frame := make([]byte, 2+len(encrypted))
	binary.LittleEndian.PutUint16(frame, uint16(len(encrypted)+2))
	copy(frame[2:], encrypted)
	b.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := b.conn.Write(frame); err != nil {
		return fmt.Errorf("寫入失敗: %w", err)
	}
	return nil
}

// clearBacklog 丟棄操作開始前殘留的封包（仍先經過狀態追蹤）。
func (b *botClient) clearBacklog() {
	b.backlog = b.backlog[:0]
	for {
		select {
		case rp := <-b.packets:
			b.track(rp)
		default:
			return
		}
	}
}

// evictOldest 在 backlog 達上限時淘汰最舊封包；淘汰前交給 onEvict（若有）保住登入期狀態，並計數。
func (b *botClient) evictOldest() {
	for len(b.backlog) >= botBacklogMax {
		oldest := b.backlog[0]
		b.backlog = b.backlog[1:]
		b.evicted.Add(1)
		if b.onEvict != nil {
			b.onEvict(oldest)
		}
	}
}

// drainIntoBacklog 非阻塞地把佇列中的封包全部移入 backlog（經過 track）。
func (b *botClient) drainIntoBacklog() {
	for {
		select {
		case rp, ok := <-b.packets:
			if !ok {
				return
			}
			b.track(rp)
			b.evictOldest()
			b.backlog = append(b.backlog, rp)
		default:
			return
		}
	}
}

// waitFor 依序檢查 backlog 與新封包，直到 pred 回傳 true 或逾時。
// 每個封包不論是否命中都先交給 track 更新狀態。
func (b *botClient) waitFor(timeout time.Duration, pred func(*ReceivedPacket) bool) (*ReceivedPacket, error) {
	for i, rp := range b.backlog {
		if pred(rp) {
			b.backlog = append(b.backlog[:i], b.backlog[i+1:]...)
			return rp, nil
		}
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		select {
		case rp, ok := <-b.packets:
			if !ok {
				return nil, errClientClosed
			}
			b.track(rp)
			if pred(rp) {
				return rp, nil
			}
			b.evictOldest()
			b.backlog = append(b.backlog, rp)
		case <-b.done:
			// 收包結束：先把剩餘封包讀完
			for {
				select {
				case rp := <-b.packets:
					b.track(rp)
					if pred(rp) {
						return rp, nil
					}
				default:
					return nil, fmt.Errorf("%w: %v", errClientClosed, b.readErr)
				}
			}
		case <-deadline.C:
			return nil, errTimeout
		}
	}
}

// waitOpcode 等待指定 opcode 的封包。
func (b *botClient) waitOpcode(timeout time.Duration, opcode byte) (*ReceivedPacket, error) {
	return b.waitFor(timeout, func(rp *ReceivedPacket) bool { return rp.Opcode() == opcode })
}

// ---------------------------------------------------------------
// 狀態追蹤（背包、自身位置）
// ---------------------------------------------------------------

var stackSuffixRe = regexp.MustCompile(` \(\d+\)$`)

// baseItemName 去掉強化前綴與數量後綴，取得物品表名稱。
func baseItemName(view string) string {
	name := view
	for {
		trimmed := stackSuffixRe.ReplaceAllString(name, "")
		trimmed = strings.TrimSuffix(trimmed, " ($9)")
		trimmed = strings.TrimSuffix(trimmed, " ($117)")
		if trimmed == name {
			break
		}
		name = trimmed
	}
	if idx := strings.Index(name, " "); idx > 0 && (name[0] == '+' || name[0] == '-') {
		if _, err := fmt.Sscanf(name[:idx], "%d", new(int)); err == nil {
			name = name[idx+1:]
		}
	}
	return name
}

func (b *botClient) track(rp *ReceivedPacket) {
	switch rp.Opcode() {
	case opInvList:
		b.trackInvList(rp)
	case opAddItem:
		r := rp.NewReader()
		objID := r.ReadD()
		desc := r.ReadH()
		_ = r.ReadC()
		_ = r.ReadC()
		gfx := r.ReadH()
		bless := r.ReadC()
		count := r.ReadD()
		_ = r.ReadC()
		name := r.ReadS()
		b.setStack(objID, name, count, gfx, desc, bless)
	case opItemCount:
		r := rp.NewReader()
		objID := r.ReadD()
		name := r.ReadS()
		count := r.ReadD()
		b.mu.Lock()
		if st, ok := b.inv[objID]; ok {
			st.Count = count
			st.Name = baseItemName(name)
		} else {
			b.inv[objID] = &invStack{ObjectID: objID, Name: baseItemName(name), Count: count, ItemID: b.names.lookup(baseItemName(name))}
		}
		b.mu.Unlock()
	case opRemoveItem:
		r := rp.NewReader()
		objID := r.ReadD()
		b.mu.Lock()
		delete(b.inv, objID)
		b.mu.Unlock()
	case opPutObject:
		r := rp.NewReader()
		x := int32(r.ReadH())
		y := int32(r.ReadH())
		id := r.ReadD()
		gfx := r.ReadH()
		_ = r.ReadC()
		heading := r.ReadC()
		_ = r.ReadC()
		_ = r.ReadC()
		_ = r.ReadD()
		_ = r.ReadH()
		name := r.ReadS()
		b.mu.Lock()
		b.objects[id] = seenObject{X: x, Y: y, Gfx: gfx, Name: name}
		b.mu.Unlock()
		if name == b.charName && b.charName != "" {
			b.charID = id
			b.x, b.y, b.heading = x, y, heading
		}
	case packet.S_OPCODE_REMOVE_OBJECT:
		id := rp.NewReader().ReadD()
		b.mu.Lock()
		delete(b.objects, id)
		b.mu.Unlock()
	}
}

// nearestObjectByGfx 在可見物件快照中找指定 gfx 且離自己最近者（0 表示沒有）。
func (b *botClient) nearestObjectByGfx(gfx uint16) int32 {
	b.mu.Lock()
	defer b.mu.Unlock()
	best, bestDist := int32(0), int64(1<<62)
	for id, obj := range b.objects {
		if obj.Gfx != gfx || id == b.charID {
			continue
		}
		dx, dy := int64(obj.X-b.x), int64(obj.Y-b.y)
		if d := dx*dx + dy*dy; d < bestDist {
			best, bestDist = id, d
		}
	}
	return best
}

func (b *botClient) trackInvList(rp *ReceivedPacket) {
	r := rp.NewReader()
	n := int(r.ReadC())
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := 0; i < n && r.Remaining() > 0; i++ {
		objID := r.ReadD()
		desc := r.ReadH()
		_ = r.ReadC()
		_ = r.ReadC()
		gfx := r.ReadH()
		bless := r.ReadC()
		count := r.ReadD()
		_ = r.ReadC()
		name := r.ReadS()
		statusLen := int(r.ReadC())
		if statusLen > 0 {
			_ = r.ReadBytes(statusLen)
		}
		// Entry suffix length excludes its own byte. Login38 uses 10, Godot 23.
		suffix := int(r.ReadC())
		if (suffix != 10 && suffix != 23) || r.Remaining() < suffix {
			return
		}
		for i := 0; i < suffix; i++ {
			_ = r.ReadC()
		}
		base := baseItemName(name)
		b.inv[objID] = &invStack{ObjectID: objID, Name: base, Count: count, InvGfx: gfx, DescID: desc, Bless: bless, ItemID: b.names.lookup(base)}
	}
}

func (b *botClient) setStack(objID int32, viewName string, count int32, gfx uint16, desc uint16, bless byte) {
	base := baseItemName(viewName)
	b.mu.Lock()
	b.inv[objID] = &invStack{ObjectID: objID, Name: base, Count: count, InvGfx: gfx, DescID: desc, Bless: bless, ItemID: b.names.lookup(base)}
	b.mu.Unlock()
}

// findStack 依 itemID 找背包堆疊（可能多個，取第一個）。
func (b *botClient) findStack(itemID int32) *invStack {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, st := range b.inv {
		if st.ItemID == itemID {
			c := *st
			return &c
		}
	}
	return nil
}

// countOf 回傳背包中 itemID 的總數。
func (b *botClient) countOf(itemID int32) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	var total int64
	for _, st := range b.inv {
		if st.ItemID == itemID {
			total += int64(st.Count)
		}
	}
	return total
}

func (b *botClient) stackByObjID(objID int32) *invStack {
	b.mu.Lock()
	defer b.mu.Unlock()
	if st, ok := b.inv[objID]; ok {
		c := *st
		return &c
	}
	return nil
}

func (b *botClient) slotCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.inv)
}

// ---------------------------------------------------------------
// 登入流程
// ---------------------------------------------------------------

// loginBot 完成握手、登入、選角、進入世界，並等到自身 S_PUT_OBJECT 與背包清單。
func (b *botClient) loginBot(account, password string, timeout time.Duration) error {
	payload, err := b.readFrameRaw(timeout)
	if err != nil {
		return fmt.Errorf("未收到 InitPacket: %w", err)
	}
	if len(payload) < 16 || payload[0] != packet.S_OPCODE_INITPACKET {
		return fmt.Errorf("InitPacket 格式錯誤 len=%d op=%d", len(payload), payload[0])
	}
	seed := int32(binary.LittleEndian.Uint32(payload[1:5]))
	if seed <= 0 {
		return fmt.Errorf("seed 無效: %d", seed)
	}
	b.cipher = l1net.NewCipher(seed)
	b.startReader()

	if err := b.send(packet.NewWriterWithOpcode(packet.C_OPCODE_VERSION)); err != nil {
		return err
	}
	vp, err := b.waitOpcode(timeout, packet.S_OPCODE_VERSION_CHECK)
	if err != nil {
		return fmt.Errorf("版本交換: %w", err)
	}
	if vr := vp.NewReader(); vr.ReadC() != 0 {
		return fmt.Errorf("S_VERSION_CHECK authOK 非 0")
	}

	lw := packet.NewWriterWithOpcode(packet.C_OPCODE_LOGIN)
	lw.WriteS(account)
	lw.WriteS(password)
	if err := b.send(lw); err != nil {
		return err
	}
	lp, err := b.waitOpcode(timeout, packet.S_OPCODE_LOGIN_CHECK)
	if err != nil {
		return fmt.Errorf("登入回應: %w", err)
	}
	if reason := lp.NewReader().ReadH(); reason != 0 {
		return fmt.Errorf("登入失敗 reason=%d", reason)
	}

	np, err := b.waitOpcode(timeout, packet.S_OPCODE_NUM_CHARACTER)
	if err != nil {
		return fmt.Errorf("角色數量: %w", err)
	}
	nr := np.NewReader()
	charCount := int(nr.ReadC())
	if charCount == 0 {
		return fmt.Errorf("帳號 %s 沒有角色", account)
	}
	cp, err := b.waitOpcode(timeout, packet.S_OPCODE_CHARACTER_INFO)
	if err != nil {
		return fmt.Errorf("角色資訊: %w", err)
	}
	b.charName = cp.NewReader().ReadS()
	// 其餘角色資訊封包留在 backlog 無妨
	for i := 1; i < charCount; i++ {
		if _, err := b.waitOpcode(timeout, packet.S_OPCODE_CHARACTER_INFO); err != nil {
			break
		}
	}

	ew := packet.NewWriterWithOpcode(packet.C_OPCODE_ENTER_WORLD)
	ew.WriteS(b.charName)
	if err := b.send(ew); err != nil {
		return err
	}
	if _, err := b.waitOpcode(timeout, packet.S_OPCODE_ENTER_WORLD_CHECK); err != nil {
		return fmt.Errorf("進入世界確認: %w", err)
	}
	// 自身 S_PUT_OBJECT（track 會設定 charID）
	if _, err := b.waitFor(timeout, func(rp *ReceivedPacket) bool {
		return rp.Opcode() == opPutObject && b.charID != 0
	}); err != nil {
		return fmt.Errorf("自身 PutObject: %w", err)
	}
	// 背包清單（fixture 保證有物品）
	if _, err := b.waitOpcode(timeout, opInvList); err != nil {
		return fmt.Errorf("背包清單: %w", err)
	}
	// 讓進入世界的其餘封包落地（保留在 backlog：倉庫 NPC 的 PutObject 需從中找出）
	time.Sleep(200 * time.Millisecond)
	b.drainIntoBacklog()
	return nil
}

// ---------------------------------------------------------------
// 指令封包
// ---------------------------------------------------------------

func (b *botClient) sendMove(heading byte) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_MOVE)
	w.WriteH(uint16(b.x))
	w.WriteH(uint16(b.y))
	w.WriteC(heading ^ 0x49)
	return b.send(w)
}

func (b *botClient) sendAskTrade() error {
	return b.send(packet.NewWriterWithOpcode(packet.C_OPCODE_ASK_XCHG))
}

// godotAnswer echoes the sequence and message type exactly as CAttr::encode.
// A one-byte reply would miss regressions where the sequence becomes the answer.
func godotAnswer(prompt *ReceivedPacket, yes bool) *packet.Writer {
	r := prompt.NewReader()
	_ = r.ReadH()
	seq, kind := r.ReadD(), r.ReadH()
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_ATTR)
	w.WriteH(kind)
	w.WriteD(seq)
	w.WriteH(kind)
	if yes {
		w.WriteH(1)
	} else {
		w.WriteH(0)
	}
	return w
}

func (b *botClient) sendTradeAdd(objectID, count int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_ADD_XCHG)
	w.WriteD(objectID)
	w.WriteD(count)
	return b.send(w)
}

func (b *botClient) sendTradeAccept() error {
	return b.send(packet.NewWriterWithOpcode(packet.C_OPCODE_ACCEPT_XCHG))
}

func (b *botClient) sendTradeCancel() error {
	return b.send(packet.NewWriterWithOpcode(packet.C_OPCODE_CANCEL_XCHG))
}

func (b *botClient) sendNpcTalk(objID int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_DIALOG)
	w.WriteD(objID)
	return b.send(w)
}

func (b *botClient) sendNpcAction(objID int32, action string) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_HACTION)
	w.WriteD(objID)
	w.WriteS(action)
	return b.send(w)
}

// sendWarehouseOp 送 C_Result：[D npcObjID][C resultType][H count]{[D objID][D qty]}。
// resultType 2=個人存入、3=個人領出。
func (b *botClient) sendWarehouseOp(npcObjID int32, resultType byte, objID, qty int32) error {
	w := packet.NewWriterWithOpcode(packet.C_OPCODE_BUY_SELL)
	w.WriteD(npcObjID)
	w.WriteC(resultType)
	w.WriteH(1)
	w.WriteD(objID)
	w.WriteD(qty)
	return b.send(w)
}

// ---------------------------------------------------------------
// 封包解析輔助
// ---------------------------------------------------------------

// parseYesNo 解析 S_Message_YN：[H 0][D counter][H msgType][S name]。
func parseYesNo(rp *ReceivedPacket) (msgType uint16, name string) {
	r := rp.NewReader()
	_ = r.ReadH()
	_ = r.ReadD()
	msgType = r.ReadH()
	name = r.ReadS()
	return
}

// parseMoveObject 解析 S_MOVE_OBJECT：[D id][H x][H y][C heading]。
func parseMoveObject(rp *ReceivedPacket) (id int32, x, y int32, heading byte) {
	r := rp.NewReader()
	id = r.ReadD()
	x = int32(r.ReadH())
	y = int32(r.ReadH())
	heading = r.ReadC()
	return
}

// parsePutObjectHead 解析 S_PUT_OBJECT 前段：位置、objID、gfx、名稱。
func parsePutObjectHead(rp *ReceivedPacket) (x, y, id int32, gfx uint16, name string) {
	r := rp.NewReader()
	x = int32(r.ReadH())
	y = int32(r.ReadH())
	id = r.ReadD()
	gfx = r.ReadH()
	_ = r.ReadC()
	_ = r.ReadC()
	_ = r.ReadC()
	_ = r.ReadC()
	_ = r.ReadD()
	_ = r.ReadH()
	name = r.ReadS()
	return
}

// warehouseRow 是 S_RETRIEVE_LIST 的一列。
type warehouseRow struct {
	ObjectID int32
	InvGfx   uint16
	Count    int32
	Name     string
}

// parseRetrieveList 解析 S_RETRIEVE_LIST：[D npc][H n][C type]{[D obj][C use][H gfx][C bless][D count][C ident][S name]}[D fee]。
func parseRetrieveList(rp *ReceivedPacket) (npcObjID int32, whType byte, rows []warehouseRow, fee int32) {
	r := rp.NewReader()
	npcObjID = r.ReadD()
	n := int(r.ReadH())
	whType = r.ReadC()
	for i := 0; i < n && r.Remaining() > 0; i++ {
		var row warehouseRow
		row.ObjectID = r.ReadD()
		_ = r.ReadC()
		row.InvGfx = r.ReadH()
		_ = r.ReadC()
		row.Count = r.ReadD()
		_ = r.ReadC()
		row.Name = baseItemName(r.ReadS())
		rows = append(rows, row)
	}
	if whType != 9 && r.Remaining() >= 4 {
		fee = r.ReadD()
	}
	return
}

// parseMessageCode 解析 S_MESSAGE_CODE：[H msgID][C argc]{S}。
func parseMessageCode(rp *ReceivedPacket) (uint16, []string) {
	r := rp.NewReader()
	id := r.ReadH()
	argc := int(r.ReadC())
	var args []string
	for i := 0; i < argc && r.Remaining() > 0; i++ {
		args = append(args, r.ReadS())
	}
	return id, args
}

// ---------------------------------------------------------------
// 物品名稱索引
// ---------------------------------------------------------------

// itemNameIndex 以物品表名稱對應 itemID；伺服器封包不含 itemID。
type itemNameIndex struct {
	byName map[string]int32
	byID   map[int32]string
}

func newItemNameIndex() *itemNameIndex {
	return &itemNameIndex{byName: map[string]int32{}, byID: map[int32]string{}}
}

func (i *itemNameIndex) add(id int32, name string) {
	if _, dup := i.byName[name]; !dup {
		i.byName[name] = id
	}
	i.byID[id] = name
}

func (i *itemNameIndex) lookup(name string) int32 {
	if i == nil {
		return 0
	}
	return i.byName[name]
}

func (i *itemNameIndex) nameOf(id int32) string {
	if i == nil {
		return ""
	}
	return i.byID[id]
}
