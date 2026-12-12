package main

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/handler"
	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

// ---------------------------------------------------------------
// 統計
// ---------------------------------------------------------------

func TestPercentileNearestRank(t *testing.T) {
	sorted := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if got := percentile(sorted, 0.5); got != 5 {
		t.Fatalf("p50=%v want 5", got)
	}
	if got := percentile(sorted, 0.95); got != 10 {
		t.Fatalf("p95=%v want 10", got)
	}
	if got := percentile(sorted, 0.99); got != 10 {
		t.Fatalf("p99=%v want 10", got)
	}
	if got := percentile([]float64{7}, 0.5); got != 7 {
		t.Fatalf("single=%v", got)
	}
	if got := percentile(nil, 0.5); got != 0 {
		t.Fatalf("empty=%v", got)
	}
}

func TestOpMetricsSeparatesWarmupAndKeepsMax(t *testing.T) {
	m := newOpMetrics(3, 1)
	now := time.Now()
	m.record(outcomeSuccess, 50*time.Millisecond, false, now)
	m.record(outcomeError, 0, false, now)
	m.record(outcomeTimeout, 0, false, now)
	for i, ms := range []int{10, 20, 30, 40, 900} {
		m.record(outcomeSuccess, time.Duration(ms)*time.Millisecond, true, now.Add(time.Duration(i)*time.Second))
	}
	m.record(outcomeTimeout, 5*time.Second, true, now)
	m.record(outcomeError, time.Millisecond, true, now)
	r := m.report(10 * time.Second)
	if r.Warmup != (opCounts{Attempts: 3, Success: 1, Errors: 1, Timeouts: 1}) {
		t.Fatalf("warmup counts %+v", r.Warmup)
	}
	if r.Attempts != 7 || r.Success != 5 || r.Errors != 1 || r.Timeouts != 1 {
		t.Fatalf("measured counts %+v", r.opCounts)
	}
	if r.Latency.Samples != 3 || r.Latency.Total != 5 {
		t.Fatalf("reservoir kept=%d total=%d", r.Latency.Samples, r.Latency.Total)
	}
	if r.Latency.Max != 900 {
		t.Fatalf("max=%v want 900（不受抽樣影響）", r.Latency.Max)
	}
	if r.Latency.Mean != 200 {
		t.Fatalf("mean=%v want 200", r.Latency.Mean)
	}
	if r.Throughput != 0.5 {
		t.Fatalf("throughput=%v want 0.5", r.Throughput)
	}
}

func TestJudgeReportStrict(t *testing.T) {
	good := &loadReport{
		Ops:    map[string]opReport{"move": {opCounts: opCounts{Attempts: 10, Success: 10}}},
		Assets: map[string]assetReport{"item_40308": {OK: true}},
	}
	if ok, why := judgeReport(good, nil); !ok {
		t.Fatalf("clean report judged failed: %s", why)
	}
	cases := map[string]*loadReport{
		"warmup timeout": {Ops: map[string]opReport{"move": {Warmup: opCounts{Timeouts: 1}}}},
		"measured error": {Ops: map[string]opReport{"trade": {opCounts: opCounts{Errors: 1}}}},
		"asset":          {Assets: map[string]assetReport{"item_40308": {OK: false}}},
		"disconnect":     {Disconnects: 1},
		"overflow":       {PacketBufferOverflows: 1},
	}
	for name, r := range cases {
		if ok, _ := judgeReport(r, nil); ok {
			t.Fatalf("%s should fail", name)
		}
	}
	if ok, why := judgeReport(good, errors.New("wh")); ok || !strings.Contains(why, "倉庫") {
		t.Fatalf("holdings error should fail: %v %s", ok, why)
	}
}

// ---------------------------------------------------------------
// 設定／分組
// ---------------------------------------------------------------

func TestValidateLoadConfigLoopbackAndParity(t *testing.T) {
	base := loadConfig{Addr: "127.0.0.1:7001", Clients: 2, Duration: time.Second, Scenario: "move", Password: "x",
		TradeGold: 1, TradeItemCount: 1, WhItemCount: 1}
	if err := validateLoadConfig(&base); err != nil {
		t.Fatal(err)
	}
	odd := base
	odd.Clients = 3
	if err := validateLoadConfig(&odd); err == nil {
		t.Fatal("odd clients accepted")
	}
	remote := base
	remote.Addr = "10.0.0.5:7001"
	if err := validateLoadConfig(&remote); err == nil {
		t.Fatal("remote accepted without -allow-remote")
	}
	remote.AllowRemote = true
	if err := validateLoadConfig(&remote); err != nil {
		t.Fatal(err)
	}
	mixed := base
	mixed.Scenario = "mixed"
	if err := validateLoadConfig(&mixed); err == nil {
		t.Fatal("mixed with 2 clients accepted")
	}
	noPass := base
	noPass.Password = ""
	if err := validateLoadConfig(&noPass); err == nil {
		t.Fatal("empty password accepted")
	}
}

func TestAssignGroupsMixedRoundRobin(t *testing.T) {
	groups := assignGroups("mixed", 8)
	want := []string{"move", "trade", "warehouse", "move"}
	for i, g := range groups {
		if g.scenario != want[i] || g.a != 2*i || g.b != 2*i+1 {
			t.Fatalf("group %d = %+v", i, g)
		}
	}
	for _, g := range assignGroups("trade", 4) {
		if g.scenario != "trade" {
			t.Fatalf("plain scenario altered: %+v", g)
		}
	}
}

// ---------------------------------------------------------------
// 封包解析
// ---------------------------------------------------------------

func TestBaseItemName(t *testing.T) {
	cases := map[string]string{
		"金幣 (1000)":     "金幣",
		"治癒藥水":          "治癒藥水",
		"+7 匕首 ($9)":    "匕首",
		"匕首 (2)":        "匕首",
		"-1 匕首":         "匕首",
		"治癒藥水 (5) ($9)": "治癒藥水",
	}
	for in, want := range cases {
		if got := baseItemName(in); got != want {
			t.Errorf("%q → %q want %q", in, got, want)
		}
	}
}

func TestParseMoveObjectMatchesServerBuilder(t *testing.T) {
	rp := &ReceivedPacket{Raw: handler.BuildMoveObject(12345, 32020, 32021, 6)}
	id, x, y, heading := parseMoveObject(rp)
	if id != 12345 || x != 32020 || y != 32021 || heading != 6 {
		t.Fatalf("parsed %d %d %d %d", id, x, y, heading)
	}
}

func TestParseRetrieveListAndYesNo(t *testing.T) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_RETRIEVE_LIST)
	w.WriteD(777)
	w.WriteH(2)
	w.WriteC(3)
	for _, row := range []struct {
		id    int32
		count int32
		name  string
	}{{1000001, 5, "治癒藥水 (5)"}, {1000002, 1, "+3 匕首"}} {
		w.WriteD(row.id)
		w.WriteC(0)
		w.WriteH(80)
		w.WriteC(1)
		w.WriteD(row.count)
		w.WriteC(1)
		w.WriteS(row.name)
	}
	w.WriteD(30)
	npc, whType, rows, fee := parseRetrieveList(&ReceivedPacket{Raw: w.Bytes()})
	if npc != 777 || whType != 3 || fee != 30 || len(rows) != 2 {
		t.Fatalf("npc=%d type=%d fee=%d rows=%d", npc, whType, fee, len(rows))
	}
	if rows[0].Name != "治癒藥水" || rows[0].Count != 5 || rows[1].Name != "匕首" || rows[1].ObjectID != 1000002 {
		t.Fatalf("rows=%+v", rows)
	}

	y := packet.NewWriterWithOpcode(packet.S_OPCODE_YES_NO)
	y.WriteH(0)
	y.WriteD(9)
	y.WriteH(252)
	y.WriteS("load001")
	if msgType, name := parseYesNo(&ReceivedPacket{Raw: y.Bytes()}); msgType != 252 || name != "load001" {
		t.Fatalf("yesno %d %q", msgType, name)
	}
}

// ---------------------------------------------------------------
// 連線層：以 net.Pipe + 真實 cipher 模擬伺服器
// ---------------------------------------------------------------

type fakePeer struct {
	conn   net.Conn
	cipher *l1net.Cipher
	mu     sync.Mutex
}

// newBotLink 建立已握手完成的 botClient 與伺服器端 peer。
func newBotLink(t *testing.T, names *itemNameIndex) (*botClient, *fakePeer) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	const seed = int32(0x1234567)
	b := &botClient{
		label: "bot", conn: clientConn, names: names, cipher: l1net.NewCipher(seed),
		inv: map[int32]*invStack{}, objects: map[int32]seenObject{},
		packets: make(chan *ReceivedPacket, botPacketBuffer), done: make(chan struct{}),
	}
	b.startReader()
	peer := &fakePeer{conn: serverConn, cipher: l1net.NewCipher(seed)}
	t.Cleanup(func() { clientConn.Close(); serverConn.Close() })
	return b, peer
}

func (p *fakePeer) send(t *testing.T, raw []byte) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	enc := append([]byte(nil), raw...)
	p.cipher.Encrypt(enc)
	frame := make([]byte, 2+len(enc))
	binary.LittleEndian.PutUint16(frame, uint16(len(enc)+2))
	copy(frame[2:], enc)
	p.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if _, err := p.conn.Write(frame); err != nil {
		t.Fatalf("peer write: %v", err)
	}
}

func (p *fakePeer) recv(t *testing.T) []byte {
	t.Helper()
	p.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var header [2]byte
	if _, err := io.ReadFull(p.conn, header[:]); err != nil {
		t.Fatalf("peer read header: %v", err)
	}
	payload := make([]byte, int(binary.LittleEndian.Uint16(header[:]))-2)
	if _, err := io.ReadFull(p.conn, payload); err != nil {
		t.Fatalf("peer read payload: %v", err)
	}
	p.mu.Lock()
	p.cipher.Decrypt(payload)
	p.mu.Unlock()
	return payload
}

func addItemPacket(objID int32, name string, count int32) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_ADD_ITEM)
	w.WriteD(objID)
	w.WriteH(0)
	w.WriteC(0)
	w.WriteC(0)
	w.WriteH(80)
	w.WriteC(1)
	w.WriteD(count)
	w.WriteC(0)
	w.WriteS(name)
	w.WriteC(0)
	w.WriteC(10)
	w.WriteH(0)
	w.WriteD(0)
	w.WriteD(0)
	return w.Bytes()
}

func itemCountPacket(objID int32, name string, count int32) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_CHANGE_ITEM_USE)
	w.WriteD(objID)
	w.WriteS(name)
	w.WriteD(count)
	w.WriteC(0)
	return w.Bytes()
}

func removeItemPacket(objID int32) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_REMOVE_INVENTORY)
	w.WriteD(objID)
	return w.Bytes()
}

func testNames() *itemNameIndex {
	idx := newItemNameIndex()
	idx.add(world.AdenaItemID, "金幣")
	idx.add(40010, "治癒藥水")
	return idx
}

func TestBotTracksInventoryAndKeepsBacklog(t *testing.T) {
	b, peer := newBotLink(t, testNames())
	peer.send(t, addItemPacket(1000000, "金幣 (1000)", 1000))
	peer.send(t, addItemPacket(1000001, "治癒藥水 (100)", 100))
	peer.send(t, itemCountPacket(1000001, "治癒藥水 (95)", 95))

	// 等待第三個封包；前兩個未命中的封包應留在 backlog
	if _, err := b.waitFor(2*time.Second, func(rp *ReceivedPacket) bool { return rp.Opcode() == opItemCount }); err != nil {
		t.Fatal(err)
	}
	if got := b.countOf(world.AdenaItemID); got != 1000 {
		t.Fatalf("adena=%d", got)
	}
	if got := b.countOf(40010); got != 95 {
		t.Fatalf("potion=%d", got)
	}
	if len(b.backlog) != 2 {
		t.Fatalf("backlog=%d want 2", len(b.backlog))
	}
	// backlog 中的封包可被後續等待取用，且取用後移除
	if _, err := b.waitFor(0, func(rp *ReceivedPacket) bool { return rp.Opcode() == opAddItem }); err != nil {
		t.Fatal(err)
	}
	if len(b.backlog) != 1 {
		t.Fatalf("backlog after take=%d want 1", len(b.backlog))
	}
	peer.send(t, removeItemPacket(1000001))
	if _, err := b.waitOpcode(2*time.Second, opRemoveItem); err != nil {
		t.Fatal(err)
	}
	if got := b.countOf(40010); got != 0 {
		t.Fatalf("potion after remove=%d", got)
	}
	// 逾時回傳 errTimeout；連線關閉回傳 errClientClosed
	if _, err := b.waitOpcode(50*time.Millisecond, opTradeOpen); !errors.Is(err, errTimeout) {
		t.Fatalf("expected timeout, got %v", err)
	}
	peer.conn.Close()
	if _, err := b.waitOpcode(2*time.Second, opTradeOpen); !errors.Is(err, errClientClosed) {
		t.Fatalf("expected closed, got %v", err)
	}
}

func TestBotObjectSnapshotFindsWarehouseNpc(t *testing.T) {
	b, peer := newBotLink(t, testNames())
	b.charName = "load000"
	put := func(x, y, id int32, gfx uint16, name string) []byte {
		w := packet.NewWriterWithOpcode(packet.S_OPCODE_PUT_OBJECT)
		w.WriteH(uint16(x))
		w.WriteH(uint16(y))
		w.WriteD(id)
		w.WriteH(gfx)
		w.WriteC(0)
		w.WriteC(2)
		w.WriteC(0)
		w.WriteC(0)
		w.WriteD(1)
		w.WriteH(0)
		w.WriteS(name)
		w.WriteS("")
		return w.Bytes()
	}
	peer.send(t, put(32020, 32020, 10000, 0, "load000"))
	peer.send(t, put(32020, 32022, 500, 10669, "$309"))
	peer.send(t, put(32032, 32022, 501, 10669, "$309"))
	peer.send(t, put(32021, 32020, 10001, 0, "load001"))
	if _, err := b.waitFor(2*time.Second, func(rp *ReceivedPacket) bool {
		_, _, id, _, _ := parsePutObjectHead(rp)
		return rp.Opcode() == opPutObject && id == 10001
	}); err != nil {
		t.Fatal(err)
	}
	// 模擬操作前清空 backlog：NPC 仍可由物件快照找到
	b.clearBacklog()
	if b.charID != 10000 || b.x != 32020 || b.y != 32020 {
		t.Fatalf("self not tracked: id=%d (%d,%d)", b.charID, b.x, b.y)
	}
	if got := b.nearestObjectByGfx(10669); got != 500 {
		t.Fatalf("nearest npc=%d want 500", got)
	}
	peer.send(t, handler.BuildRemoveObject(500))
	if _, err := b.waitOpcode(2*time.Second, packet.S_OPCODE_REMOVE_OBJECT); err != nil {
		t.Fatal(err)
	}
	if got := b.nearestObjectByGfx(10669); got != 501 {
		t.Fatalf("after remove nearest npc=%d want 501", got)
	}
}

// TestTradeExchangeAgainstFakeServer 以假伺服器跑完整交易流程：
// 發起 → 確認 → 雙方加入 → 確認 → 狀態 0 → 背包歸位。
func TestTradeExchangeAgainstFakeServer(t *testing.T) {
	names := testNames()
	a, peerA := newBotLink(t, names)
	b, peerB := newBotLink(t, names)
	a.charName, a.charID = "load000", 10000
	b.charName, b.charID = "load001", 10001
	for _, link := range []struct {
		bot  *botClient
		peer *fakePeer
		base int32
	}{{a, peerA, 1000000}, {b, peerB, 1000100}} {
		link.peer.send(t, addItemPacket(link.base, "金幣 (1000000)", 1000000))
		link.peer.send(t, addItemPacket(link.base+1, "治癒藥水 (100)", 100))
		if _, err := link.bot.waitFor(2*time.Second, func(rp *ReceivedPacket) bool {
			return rp.Opcode() == opAddItem && rp.NewReader().ReadD() == link.base+1
		}); err != nil {
			t.Fatal(err)
		}
	}

	run := &loadRun{cfg: &loadConfig{OpTimeout: 2 * time.Second, TradeGold: 1000, TradeItemID: 40010, TradeItemCount: 5}, names: names}

	// 假伺服器：依收到的客戶端封包回應
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- fakeTradeServer(t, peerA, peerB)
	}()
	if err := run.tradeExchange(a, b); err != nil {
		t.Fatalf("tradeExchange: %v", err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
	if a.countOf(world.AdenaItemID) != 1000000 || a.countOf(40010) != 100 || b.countOf(world.AdenaItemID) != 1000000 || b.countOf(40010) != 100 {
		t.Fatalf("assets after trade: a=%d/%d b=%d/%d", a.countOf(world.AdenaItemID), a.countOf(40010), b.countOf(world.AdenaItemID), b.countOf(40010))
	}
}

func fakeTradeServer(t *testing.T, peerA, peerB *fakePeer) error {
	// 1. A 發起
	if op := peerA.recv(t)[0]; op != packet.C_OPCODE_ASK_XCHG {
		return errors.New("expected ASK_XCHG")
	}
	y := packet.NewWriterWithOpcode(packet.S_OPCODE_YES_NO)
	y.WriteH(0)
	y.WriteD(2)
	y.WriteH(252)
	y.WriteS("load000")
	peerB.send(t, y.Bytes())
	// 2. B 接受
	ans := peerB.recv(t)
	if ans[0] != packet.C_OPCODE_ATTR {
		return errors.New("expected C_ATTR")
	}
	r := packet.NewReader(ans)
	if mode := r.ReadH(); mode != 252 || r.ReadD() != 2 || r.ReadH() != 252 || r.ReadH() != 1 {
		return errors.New("bad trade answer")
	}
	for _, p := range []*fakePeer{peerA, peerB} {
		w := packet.NewWriterWithOpcode(packet.S_OPCODE_TRADE)
		w.WriteS("partner")
		p.send(t, w.Bytes())
	}
	// 3. 雙方各兩筆加入（金幣、藥水）
	tradeAdd := func(p *fakePeer, panel byte, name string) {
		w := packet.NewWriterWithOpcode(packet.S_OPCODE_TRADEADDITEM)
		w.WriteC(panel)
		w.WriteH(80)
		w.WriteS(name)
		w.WriteC(1)
		p.send(t, w.Bytes())
	}
	peers := []*fakePeer{peerA, peerB}
	bases := []int32{1000000, 1000100}
	for i, p := range peers {
		other := peers[1-i]
		for n := 0; n < 2; n++ {
			pkt := p.recv(t)
			if pkt[0] != packet.C_OPCODE_ADD_XCHG {
				return errors.New("expected ADD_XCHG")
			}
			r := packet.NewReader(pkt)
			objID, count := r.ReadD(), r.ReadD()
			if objID == 0 {
				if count != 1000 {
					return errors.New("bad gold amount")
				}
				p.send(t, itemCountPacket(bases[i], "金幣 (999000)", 999000))
				tradeAdd(p, 0, "金幣 (1000)")
				tradeAdd(other, 1, "金幣 (1000)")
			} else {
				if objID != bases[i]+1 || count != 5 {
					return errors.New("bad item add")
				}
				p.send(t, itemCountPacket(bases[i]+1, "治癒藥水 (95)", 95))
				tradeAdd(p, 0, "治癒藥水 (5)")
				tradeAdd(other, 1, "治癒藥水 (5)")
			}
		}
	}
	// 4. 雙方確認 → 成交：互相收到對方的金幣與藥水
	for _, p := range peers {
		if pkt := p.recv(t); pkt[0] != packet.C_OPCODE_ACCEPT_XCHG {
			return errors.New("expected ACCEPT_XCHG")
		}
	}
	for i, p := range peers {
		p.send(t, itemCountPacket(bases[i], "金幣 (1000000)", 1000000))
		p.send(t, itemCountPacket(bases[i]+1, "治癒藥水 (100)", 100))
		w := packet.NewWriterWithOpcode(packet.S_OPCODE_TRADESTATUS)
		w.WriteC(0)
		p.send(t, w.Bytes())
	}
	return nil
}
