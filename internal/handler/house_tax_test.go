package handler

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// 盟屋稅管家動作測試（audit 2-7）— Java: C_NPCAction pay / payfee / expel / rem。
// 稅期、免繳與扣款邏輯由 system 層測試；這裡只驗證 handler 的條件鏈與封包。

const (
	taxTestHouseID  int32 = 262145 // 奇岩 → tel0 = (33419, 32810) map 4
	taxTestKeeperID int32 = 50501
	taxTestOtherNPC int32 = 50531 // 不在 HouseTable
)

// houseTaxStub 記錄 HouseTaxManager 呼叫。
type houseTaxStub struct {
	deadline   time.Time
	deadlineOK bool
	result     HouseTaxPayResult
	payCalls   []int32
	payPlayer  *world.PlayerInfo
}

func (s *houseTaxStub) TaxDeadline(houseID int32) (time.Time, bool) {
	return s.deadline, s.deadlineOK
}

func (s *houseTaxStub) PayTax(player *world.PlayerInfo, houseID int32) HouseTaxPayResult {
	s.payCalls = append(s.payCalls, houseID)
	s.payPlayer = player
	return s.result
}

func loadHouseTaxTestHouses(t *testing.T) *data.HouseTable {
	t.Helper()
	dir := t.TempDir()
	yamlPath := filepath.Join(dir, "house_list.yaml")
	yamlContent := `houses:
  - house_id: 262145
    keeper_id: 50501
    map_id: 4
    basement_map_id: 5068
    home_x: 100
    home_y: 100
    x1: 95
    y1: 95
    x2: 105
    y2: 105
`
	if err := os.WriteFile(yamlPath, []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("寫入 house_list.yaml 失敗: %v", err)
	}
	tbl, err := data.LoadHouseTable(yamlPath)
	if err != nil {
		t.Fatalf("LoadHouseTable: %v", err)
	}
	return tbl
}

// newHouseTaxTestDeps 建立擁有 262145 的血盟 77 與其盟員 member。
func newHouseTaxTestDeps(t *testing.T, tax HouseTaxManager) (*Deps, *world.State, *world.PlayerInfo) {
	t.Helper()
	ws := world.NewState()
	member := &world.PlayerInfo{
		SessionID: 1,
		CharID:    9100,
		Name:      "member",
		ClanID:    77,
		Inv:       world.NewInventory(),
		X:         100, Y: 100, MapID: 4,
	}
	ws.AddPlayer(member)
	ws.Clans.AddClan(&world.ClanInfo{
		ClanID:     77,
		ClanName:   "OwnerClan",
		LeaderID:   member.CharID,
		LeaderName: member.Name,
		HasHouse:   taxTestHouseID,
		Members: map[int32]*world.ClanMember{
			member.CharID: {CharID: member.CharID, CharName: member.Name, Rank: 0},
		},
	})
	deps := &Deps{
		World:    ws,
		Houses:   loadHouseTaxTestHouses(t),
		Npcs:     data.NewNpcTable(&data.NpcTemplate{NpcID: taxTestKeeperID, Name: "Keeper"}),
		HouseTax: tax,
		Config:   &config.Config{},
		Log:      zap.NewNop(),
	}
	return deps, ws, member
}

// hypertextPacket 解析 S_HYPERTEXT（opcode 39）：objID、htmlID 與資料字串（測試只用 ASCII）。
type hypertextPacket struct {
	objID  int32
	htmlID string
	data   []string
}

func readCString(p []byte, off int) (string, int) {
	end := off
	for end < len(p) && p[end] != 0 {
		end++
	}
	return string(p[off:end]), end + 1
}

func parseHypertextPackets(pkts [][]byte) []hypertextPacket {
	var out []hypertextPacket
	for _, p := range pkts {
		if len(p) < 5 || p[0] != packet.S_OPCODE_HYPERTEXT {
			continue
		}
		h := hypertextPacket{objID: int32(binary.LittleEndian.Uint32(p[1:5]))}
		var off int
		h.htmlID, off = readCString(p, 5)
		if off+4 > len(p) {
			out = append(out, h)
			continue
		}
		flag := binary.LittleEndian.Uint16(p[off : off+2])
		count := int(binary.LittleEndian.Uint16(p[off+2 : off+4]))
		off += 4
		if flag == 1 {
			for i := 0; i < count && off < len(p); i++ {
				var s string
				s, off = readCString(p, off)
				h.data = append(h.data, s)
			}
		}
		out = append(out, h)
	}
	return out
}

func serverMessageIDs(pkts [][]byte) []uint16 {
	var ids []uint16
	for _, p := range pkts {
		if len(p) >= 3 && p[0] == packet.S_OPCODE_MESSAGE_CODE {
			ids = append(ids, binary.LittleEndian.Uint16(p[1:3]))
		}
	}
	return ids
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// --- pay ---

func TestHousePayOwnerShowsRealDeadline(t *testing.T) {
	stub := &houseTaxStub{deadline: time.Date(2026, time.November, 3, 7, 45, 0, 0, time.Local), deadlineOK: true}
	deps, _, member := newHouseTaxTestDeps(t, stub)
	sess := newHandlerTestSession(t, 1)
	member.Session = sess

	if !handleHousekeeperAction(sess, member, 999, taxTestKeeperID, "pay", deps) {
		t.Fatal("pay 應由管家動作處理")
	}
	hts := parseHypertextPackets(drainHandlerTestPackets(sess))
	if len(hts) != 1 || hts[0].htmlID != "agpay" || hts[0].objID != 999 {
		t.Fatalf("應送一個 agpay 給 objID 999，實際=%+v", hts)
	}
	want := []string{"Keeper", "2000", "11", "3", "7"}
	if !equalStrings(hts[0].data, want) {
		t.Fatalf("agpay 參數應為 %v，實際=%v", want, hts[0].data)
	}
}

func TestHousePayNonOwnerShowsDefaultStrings(t *testing.T) {
	stub := &houseTaxStub{deadline: time.Date(2026, time.November, 3, 7, 0, 0, 0, time.Local), deadlineOK: true}
	deps, ws, _ := newHouseTaxTestDeps(t, stub)
	outsider := &world.PlayerInfo{SessionID: 2, CharID: 9200, Name: "outsider", ClanID: 0, Inv: world.NewInventory()}
	ws.AddPlayer(outsider)
	sess := newHandlerTestSession(t, 2)
	outsider.Session = sess

	handleHousePay(sess, outsider, 999, taxTestKeeperID, deps)

	hts := parseHypertextPackets(drainHandlerTestPackets(sess))
	want := []string{"Keeper", "2000", "1", "1", "00"}
	if len(hts) != 1 || hts[0].htmlID != "agpay" || !equalStrings(hts[0].data, want) {
		t.Fatalf("非所有者應收到預設 agpay %v，實際=%+v", want, hts)
	}
}

func TestHousePayOwnerWrongKeeperShowsDefaultStrings(t *testing.T) {
	stub := &houseTaxStub{deadline: time.Date(2026, time.November, 3, 7, 0, 0, 0, time.Local), deadlineOK: true}
	deps, _, member := newHouseTaxTestDeps(t, stub)
	sess := newHandlerTestSession(t, 1)
	member.Session = sess

	handleHousePay(sess, member, 999, taxTestOtherNPC, deps)

	hts := parseHypertextPackets(drainHandlerTestPackets(sess))
	want := []string{"", "2000", "1", "1", "00"} // 50531 無模板 → 名稱空字串
	if len(hts) != 1 || !equalStrings(hts[0].data, want) {
		t.Fatalf("管家不符應收到預設參數 %v，實際=%+v", want, hts)
	}
}

func TestHousePayWithoutTaxServiceOrDeadlineFallsBack(t *testing.T) {
	deps, _, member := newHouseTaxTestDeps(t, nil)
	sess := newHandlerTestSession(t, 1)
	member.Session = sess
	handleHousePay(sess, member, 999, taxTestKeeperID, deps)
	hts := parseHypertextPackets(drainHandlerTestPackets(sess))
	want := []string{"Keeper", "2000", "1", "1", "00"}
	if len(hts) != 1 || !equalStrings(hts[0].data, want) {
		t.Fatalf("無稅務服務應回預設參數，實際=%+v", hts)
	}

	deps.HouseTax = &houseTaxStub{deadlineOK: false}
	handleHousePay(sess, member, 999, taxTestKeeperID, deps)
	hts = parseHypertextPackets(drainHandlerTestPackets(sess))
	if len(hts) != 1 || !equalStrings(hts[0].data, want) {
		t.Fatalf("TaxDeadline ok=false 應回預設參數，實際=%+v", hts)
	}
}

// --- payfee ---

func TestHousePayFeeExemptAndPaidSendAgpayfee(t *testing.T) {
	for _, result := range []HouseTaxPayResult{HouseTaxPayExempt, HouseTaxPayPaid} {
		stub := &houseTaxStub{result: result}
		deps, _, member := newHouseTaxTestDeps(t, stub)
		sess := newHandlerTestSession(t, 1)
		member.Session = sess

		if !handleHousekeeperAction(sess, member, 999, taxTestKeeperID, "payfee", deps) {
			t.Fatal("payfee 應由管家動作處理")
		}
		if len(stub.payCalls) != 1 || stub.payCalls[0] != taxTestHouseID || stub.payPlayer != member {
			t.Fatalf("result=%d 應以 (member, %d) 呼叫 PayTax 一次，實際=%v", result, taxTestHouseID, stub.payCalls)
		}
		pkts := drainHandlerTestPackets(sess)
		hts := parseHypertextPackets(pkts)
		want := []string{"Keeper", "2000"}
		if len(hts) != 1 || hts[0].htmlID != "agpayfee" || !equalStrings(hts[0].data, want) {
			t.Fatalf("result=%d 應送 agpayfee %v，實際=%+v", result, want, hts)
		}
		if ids := serverMessageIDs(pkts); len(ids) != 0 {
			t.Fatalf("result=%d 不應送系統訊息，實際=%v", result, ids)
		}
	}
}

// assertPayFeeCloseWindow 斷言只收到 Java 失敗路徑的關窗封包：htmlid "" 帶 {管家名,"2000"}。
func assertPayFeeCloseWindow(t *testing.T, pkts [][]byte, keeperName string, what string) {
	t.Helper()
	hts := parseHypertextPackets(pkts)
	want := []string{keeperName, "2000"}
	if len(hts) != 1 || hts[0].htmlID != "" || hts[0].objID != 999 || !equalStrings(hts[0].data, want) {
		t.Fatalf("%s 應只送 htmlid \"\" 帶 %v 的關窗封包，實際=%+v", what, want, hts)
	}
}

func TestHousePayFeeNotEnoughAdenaSends189ThenCloses(t *testing.T) {
	stub := &houseTaxStub{result: HouseTaxPayNotEnoughAdena}
	deps, _, member := newHouseTaxTestDeps(t, stub)
	sess := newHandlerTestSession(t, 1)
	member.Session = sess

	handleHousePayFee(sess, member, 999, taxTestKeeperID, deps)

	pkts := drainHandlerTestPackets(sess)
	if ids := serverMessageIDs(pkts); len(ids) != 1 || ids[0] != 189 {
		t.Fatalf("金幣不足應送一次 189，實際=%v", ids)
	}
	assertPayFeeCloseWindow(t, pkts, "Keeper", "金幣不足")
	if len(pkts) != 2 || pkts[0][0] != packet.S_OPCODE_MESSAGE_CODE {
		t.Fatalf("應先送 189 再關窗，實際 %d 個封包", len(pkts))
	}
}

func TestHousePayFeeFailedOnlyClosesWindow(t *testing.T) {
	stub := &houseTaxStub{result: HouseTaxPayFailed}
	deps, _, member := newHouseTaxTestDeps(t, stub)
	sess := newHandlerTestSession(t, 1)
	member.Session = sess

	handleHousePayFee(sess, member, 999, taxTestKeeperID, deps)

	pkts := drainHandlerTestPackets(sess)
	if len(pkts) != 1 {
		t.Fatalf("系統失敗應只送關窗封包，實際 %d 個", len(pkts))
	}
	assertPayFeeCloseWindow(t, pkts, "Keeper", "系統失敗")
	if len(stub.payCalls) != 1 {
		t.Fatalf("仍應呼叫 PayTax 一次，實際=%v", stub.payCalls)
	}
}

func TestHousePayFeeRejectsNonOwnerAndWrongKeeper(t *testing.T) {
	stub := &houseTaxStub{result: HouseTaxPayPaid}
	deps, ws, member := newHouseTaxTestDeps(t, stub)

	// 無血盟
	outsider := &world.PlayerInfo{SessionID: 2, CharID: 9200, Name: "outsider", Inv: world.NewInventory()}
	ws.AddPlayer(outsider)
	sess2 := newHandlerTestSession(t, 2)
	outsider.Session = sess2
	handleHousePayFee(sess2, outsider, 999, taxTestKeeperID, deps)
	pkts := drainHandlerTestPackets(sess2)
	if len(pkts) != 1 || len(stub.payCalls) != 0 {
		t.Fatalf("無血盟者不應呼叫 PayTax，pkts=%d calls=%v", len(pkts), stub.payCalls)
	}
	assertPayFeeCloseWindow(t, pkts, "Keeper", "無血盟者")

	// 有血盟但無屋
	other := &world.PlayerInfo{SessionID: 3, CharID: 9300, Name: "other", ClanID: 88, Inv: world.NewInventory()}
	ws.AddPlayer(other)
	ws.Clans.AddClan(&world.ClanInfo{ClanID: 88, ClanName: "NoHouse", LeaderID: other.CharID, Members: map[int32]*world.ClanMember{}})
	sess3 := newHandlerTestSession(t, 3)
	other.Session = sess3
	handleHousePayFee(sess3, other, 999, taxTestKeeperID, deps)
	pkts = drainHandlerTestPackets(sess3)
	if len(pkts) != 1 || len(stub.payCalls) != 0 {
		t.Fatalf("無屋血盟不應呼叫 PayTax，pkts=%d calls=%v", len(pkts), stub.payCalls)
	}
	assertPayFeeCloseWindow(t, pkts, "Keeper", "無屋血盟")

	// 所有者但管家不符（50531 無模板 → 名稱空字串）
	sess1 := newHandlerTestSession(t, 1)
	member.Session = sess1
	handleHousePayFee(sess1, member, 999, taxTestOtherNPC, deps)
	pkts = drainHandlerTestPackets(sess1)
	if len(pkts) != 1 || len(stub.payCalls) != 0 {
		t.Fatalf("管家不符不應呼叫 PayTax，pkts=%d calls=%v", len(pkts), stub.payCalls)
	}
	assertPayFeeCloseWindow(t, pkts, "", "管家不符")

	// 無稅務服務
	deps.HouseTax = nil
	handleHousePayFee(sess1, member, 999, taxTestKeeperID, deps)
	pkts = drainHandlerTestPackets(sess1)
	if len(pkts) != 1 {
		t.Fatalf("HouseTax 未接線時應只關窗，實際 %d 個", len(pkts))
	}
	assertPayFeeCloseWindow(t, pkts, "Keeper", "未接線")
}

// --- expel ---

type expelFixture struct {
	deps   *Deps
	issuer *world.PlayerInfo
	addPC  func(id int32, clanID int32, x, y int32, mapID int16) *world.PlayerInfo
}

func newExpelFixture(t *testing.T) *expelFixture {
	t.Helper()
	deps, ws, member := newHouseTaxTestDeps(t, nil)
	member.Session = newHandlerTestSession(t, 1)
	var nextSess uint64 = 10
	f := &expelFixture{deps: deps, issuer: member}
	f.addPC = func(id int32, clanID int32, x, y int32, mapID int16) *world.PlayerInfo {
		nextSess++
		p := &world.PlayerInfo{
			SessionID: nextSess, CharID: id, Name: "pc" + string(rune('a'+id)), ClanID: clanID,
			Inv: world.NewInventory(), X: x, Y: y, MapID: mapID,
		}
		p.Session = newHandlerTestSession(t, nextSess)
		ws.AddPlayer(p)
		return p
	}
	return f
}

func assertAt(t *testing.T, p *world.PlayerInfo, x, y int32, mapID int16, what string) {
	t.Helper()
	if p.X != x || p.Y != y || p.MapID != mapID {
		t.Fatalf("%s 應在 (%d,%d,%d)，實際 (%d,%d,%d)", what, x, y, mapID, p.X, p.Y, p.MapID)
	}
}

func TestHouseExpelTeleportsOtherClansInsideHouseAndBasement(t *testing.T) {
	f := newExpelFixture(t)
	inside := f.addPC(1, 88, 100, 100, 4)
	subRange := f.addPC(2, 0, 105, 95, 4) // 無血盟外人，範圍邊界
	basement := f.addPC(3, 99, 1, 1, 5068)
	sameClan := f.addPC(4, 77, 101, 101, 4)
	outside := f.addPC(5, 88, 200, 200, 4)
	otherMap := f.addPC(6, 88, 100, 100, 5)

	if !handleHousekeeperAction(f.issuer.Session, f.issuer, 999, taxTestKeeperID, "expel", f.deps) {
		t.Fatal("expel 應由管家動作處理")
	}
	assertExpelCloseWindow(t, f.issuer)

	assertAt(t, inside, 33419, 32810, 4, "屋內外盟玩家")
	assertAt(t, subRange, 33419, 32810, 4, "屋內無血盟玩家")
	assertAt(t, basement, 33419, 32810, 4, "地下室外盟玩家")
	assertAt(t, sameClan, 101, 101, 4, "同盟玩家")
	assertAt(t, outside, 200, 200, 4, "屋外玩家")
	assertAt(t, otherMap, 100, 100, 5, "他圖玩家")
	assertAt(t, f.issuer, 100, 100, 4, "施令者")
}

func TestHouseExpelByClanlessIssuerKeepsOtherClanless(t *testing.T) {
	f := newExpelFixture(t)
	f.issuer.ClanID = 0 // Java 不檢查施令者血盟；clanId 0 == 0 不驅逐
	clanless := f.addPC(1, 0, 100, 100, 4)
	clanned := f.addPC(2, 88, 100, 100, 4)

	handleHouseExpel(f.issuer.Session, f.issuer, 999, taxTestKeeperID, f.deps)

	assertAt(t, clanless, 100, 100, 4, "無血盟玩家")
	assertAt(t, clanned, 33419, 32810, 4, "有血盟玩家")
	assertExpelCloseWindow(t, f.issuer)
}

func TestHouseExpelUnknownKeeperOnlyClosesWindow(t *testing.T) {
	f := newExpelFixture(t)
	inside := f.addPC(1, 88, 100, 100, 4)

	if !handleHouseExpel(f.issuer.Session, f.issuer, 999, taxTestOtherNPC, f.deps) {
		t.Fatal("未知管家仍應回 true")
	}
	assertAt(t, inside, 100, 100, 4, "屋內玩家")
	assertExpelCloseWindow(t, f.issuer)
}

// assertExpelCloseWindow 斷言施令者收到 Java expel 的關窗封包（htmlid ""、無資料）且無其他 hypertext。
func assertExpelCloseWindow(t *testing.T, issuer *world.PlayerInfo) {
	t.Helper()
	hts := parseHypertextPackets(drainHandlerTestPackets(issuer.Session))
	if len(hts) != 1 || hts[0].htmlID != "" || hts[0].objID != 999 || len(hts[0].data) != 0 {
		t.Fatalf("expel 應只送一個 htmlid \"\" 無資料的關窗封包，實際=%+v", hts)
	}
}

// --- rem ---

func TestHouseRemClosesWindowWithoutPackets(t *testing.T) {
	deps, _, member := newHouseTaxTestDeps(t, nil)
	sess := newHandlerTestSession(t, 1)
	member.Session = sess
	if !handleHousekeeperAction(sess, member, 999, taxTestKeeperID, "rem", deps) {
		t.Fatal("rem 應由管家動作處理")
	}
	if pkts := drainHandlerTestPackets(sess); len(pkts) != 0 {
		t.Fatalf("rem 為 Java 空動作，不應送封包，實際 %d 個", len(pkts))
	}
}
