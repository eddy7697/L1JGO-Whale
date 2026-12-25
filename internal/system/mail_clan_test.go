package system

import (
	"context"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

type memMail struct {
	next int32
	rows map[int32]persist.MailRow
}

func newMemMail() *memMail {
	return &memMail{next: 1, rows: map[int32]persist.MailRow{}}
}

func (m *memMail) LoadByInbox(_ context.Context, inboxID int32, mailType int16) ([]persist.MailRow, error) {
	ids := make([]int32, 0)
	for id, row := range m.rows {
		if row.InboxID == inboxID && row.Type == mailType {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	out := make([]persist.MailRow, 0, len(ids))
	for i := len(ids) - 1; i >= 0; i-- {
		out = append(out, m.rows[ids[i]])
	}
	return out, nil
}

func (m *memMail) GetByID(_ context.Context, id int32) (*persist.MailRow, error) {
	row, ok := m.rows[id]
	if !ok {
		return nil, nil
	}
	return &row, nil
}

func (m *memMail) Write(_ context.Context, row *persist.MailRow) (int32, error) {
	id := m.next
	m.next++
	stored := *row
	stored.ID = id
	stored.Subject = append([]byte(nil), row.Subject...)
	stored.Content = append([]byte(nil), row.Content...)
	m.rows[id] = stored
	return id, nil
}

func (m *memMail) SetReadStatus(_ context.Context, id int32) error {
	row := m.rows[id]
	row.ReadStatus = 1
	m.rows[id] = row
	return nil
}

func (m *memMail) SetType(_ context.Context, id int32, newType int16) error {
	row := m.rows[id]
	row.Type = newType
	m.rows[id] = row
	return nil
}

func (m *memMail) Delete(_ context.Context, id int32) error {
	delete(m.rows, id)
	return nil
}

func (m *memMail) CountByInbox(_ context.Context, inboxID int32, mailType int16) (int, error) {
	n := 0
	for _, row := range m.rows {
		if row.InboxID == inboxID && row.Type == mailType {
			n++
		}
	}
	return n, nil
}

func (m *memMail) seed(inboxID int32, mailType int16, n int) {
	for i := 0; i < n; i++ {
		_, _ = m.Write(context.Background(), &persist.MailRow{
			Type: mailType, Sender: "old", Receiver: "box", InboxID: inboxID,
			Subject: []byte{0, 0}, Content: []byte{0},
		})
	}
}

type memCharNames map[string]int32

func (m memCharNames) LoadByName(_ context.Context, name string) (*persist.CharacterRow, error) {
	id, ok := m[name]
	if !ok {
		return nil, nil
	}
	return &persist.CharacterRow{ID: id, Name: name}, nil
}

func newClanMailSystem(ws *world.State, mails *memMail, names memCharNames, cost int) *MailSystem {
	sys := NewMailSystem(&handler.Deps{
		World:    ws,
		MailRepo: mails,
		Log:      zap.NewNop(),
		Config:   &config.Config{Gameplay: config.GameplayConfig{MailSendCost: cost}},
	})
	sys.offlineNames = names
	return sys
}

func giveAdena(p *world.PlayerInfo, count int32) {
	p.Inv.AddItem(world.AdenaItemID, count, "adena", 0, 0, true, 0)
}

func adenaCount(p *world.PlayerInfo) int32 {
	item := p.Inv.FindByItemID(world.AdenaItemID)
	if item == nil {
		return 0
	}
	return item.Count
}

func clanMailText() []byte {
	return []byte("hi\x00\x00body\x00\x00")
}

func hasClanMailList(packets [][]byte) bool {
	for _, pkt := range packets {
		if len(pkt) >= 4 && pkt[0] == packet.S_OPCODE_MAIL && pkt[1] == byte(handler.MailTypeClan) {
			return true
		}
	}
	return false
}

func hasClanMailResult(packets [][]byte) bool {
	for _, pkt := range packets {
		if len(pkt) >= 2 && pkt[0] == packet.S_OPCODE_MAIL && pkt[1] == 0x21 {
			return true
		}
	}
	return false
}

func hasMailSound(packets [][]byte, objID int32) bool {
	for _, pkt := range packets {
		if len(pkt) >= 7 && pkt[0] == packet.S_OPCODE_SOUND_EFFECT &&
			int32(binary.LittleEndian.Uint32(pkt[1:5])) == objID &&
			binary.LittleEndian.Uint16(pkt[5:7]) == 1091 {
			return true
		}
	}
	return false
}

func mailsFor(m *memMail, inboxID int32) []persist.MailRow {
	rows, err := m.LoadByInbox(context.Background(), inboxID, handler.MailTypeClan)
	if err != nil {
		return nil
	}
	var fresh []persist.MailRow
	for _, row := range rows {
		if row.Sender == "Ada" {
			fresh = append(fresh, row)
		}
	}
	return fresh
}

func TestClanMailRequiresAClan(t *testing.T) {
	ws := world.NewState()
	ada := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 1, Name: "Ada", SessionID: 1, Session: newSkillTestSession(t, 1),
	})
	giveAdena(ada, 100)
	mails := newMemMail()
	sys := newClanMailSystem(ws, mails, nil, 50)

	sys.SendClanMail(ada.Session, ada, "Wolves", clanMailText())

	if adenaCount(ada) != 100 || len(mails.rows) != 0 {
		t.Fatalf("adena=%d mails=%d", adenaCount(ada), len(mails.rows))
	}
	if !hasServerMessage(drainSkillTestPackets(ada.Session), 1262) {
		t.Fatal("missing message 1262")
	}
}

func TestClanMailDeliversToMembersAndKeepsShortAdena(t *testing.T) {
	ws := world.NewState()
	ada := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 1, Name: "Ada", SessionID: 1, Session: newSkillTestSession(t, 1), ClanID: 7,
	})
	bea := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 2, Name: "Bea", SessionID: 2, Session: newSkillTestSession(t, 2), ClanID: 7,
	})
	dee := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 4, Name: "Dee", SessionID: 4, Session: newSkillTestSession(t, 4), ClanID: 7,
	})
	giveAdena(ada, 40)
	ws.Clans.AddClan(&world.ClanInfo{
		ClanID: 7, ClanName: "Wolves",
		Members: map[int32]*world.ClanMember{
			1: {CharID: 1, CharName: "Ada"},
			2: {CharID: 2, CharName: "Bea"},
			3: {CharID: 3, CharName: "Cid"},
			4: {CharID: 4, CharName: "Dee"},
			5: {CharID: 5, CharName: "Ghost"},
		},
	})
	mails := newMemMail()
	mails.seed(2, handler.MailTypeNormal, 40)
	mails.seed(4, handler.MailTypeClan, clanMailBoxLimit)
	sys := newClanMailSystem(ws, mails, memCharNames{"Cid": 3}, 50)

	sys.SendClanMail(ada.Session, ada, "Wolves", clanMailText())

	if adenaCount(ada) != 40 {
		t.Fatalf("short adena was consumed: %d", adenaCount(ada))
	}
	wantReceiver := map[int32]string{1: "Ada", 2: "Bea", 3: "Cid"}
	for _, id := range []int32{1, 2, 3} {
		got := mailsFor(mails, id)
		if len(got) != 1 || got[0].Receiver != wantReceiver[id] || got[0].Type != handler.MailTypeClan ||
			string(got[0].Subject) != "hi\x00\x00" || string(got[0].Content) != "body" {
			t.Fatalf("inbox %d = %+v", id, got)
		}
	}
	if got := mailsFor(mails, 4); len(got) != 0 {
		t.Fatalf("full box received %d", len(got))
	}
	if got := mailsFor(mails, 5); len(got) != 0 {
		t.Fatalf("unknown offline member received %d", len(got))
	}
	adaPkts := drainSkillTestPackets(ada.Session)
	beaPkts := drainSkillTestPackets(bea.Session)
	if !hasClanMailList(adaPkts) || !hasMailSound(adaPkts, ada.CharID) || hasClanMailResult(adaPkts) {
		t.Fatal("sender notification mismatch")
	}
	if !hasClanMailList(beaPkts) || !hasMailSound(beaPkts, bea.CharID) {
		t.Fatal("online member was not notified")
	}
	if pkts := drainSkillTestPackets(dee.Session); hasClanMailList(pkts) || hasMailSound(pkts, dee.CharID) {
		t.Fatal("a full mailbox was notified")
	}
}

func TestClanMailChargesTheFeeAndCanTargetAnotherClan(t *testing.T) {
	ws := world.NewState()
	ada := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 1, Name: "Ada", SessionID: 1, Session: newSkillTestSession(t, 1), ClanID: 9,
	})
	bea := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 2, Name: "Bea", SessionID: 2, Session: newSkillTestSession(t, 2), ClanID: 7,
	})
	giveAdena(ada, 80)
	ws.Clans.AddClan(&world.ClanInfo{
		ClanID: 7, ClanName: "Wolves",
		Members: map[int32]*world.ClanMember{
			2: {CharID: 2, CharName: "Bea"},
		},
	})
	mails := newMemMail()
	sys := newClanMailSystem(ws, mails, nil, 50)

	sys.SendClanMail(ada.Session, ada, "missing", clanMailText())
	if adenaCount(ada) != 30 || len(mailsFor(mails, 2)) != 0 {
		t.Fatalf("unknown clan adena=%d mails=%d", adenaCount(ada), len(mails.rows))
	}

	sys.SendClanMail(ada.Session, ada, "Wolves", clanMailText())
	if adenaCount(ada) != 30 {
		t.Fatalf("adena=%d", adenaCount(ada))
	}
	got := mailsFor(mails, 2)
	if len(got) != 1 || got[0].Receiver != "Bea" || got[0].Sender != "Ada" {
		t.Fatalf("target clan mail = %+v", got)
	}
	if len(mailsFor(mails, 1)) != 0 {
		t.Fatal("sender outside the target clan got a copy")
	}
	if !hasClanMailList(drainSkillTestPackets(bea.Session)) {
		t.Fatal("target member was not notified")
	}
}
