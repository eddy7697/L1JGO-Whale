package system

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestUpdateSettingsEchoesAnnouncementAndNotes(t *testing.T) {
	prevAnn, prevNotes := saveClanAnnouncement, saveClanMemberNotes
	t.Cleanup(func() {
		saveClanAnnouncement = prevAnn
		saveClanMemberNotes = prevNotes
	})
	var savedAnn []byte
	var savedNotes []byte
	var annCalls, noteCalls int
	saveClanAnnouncement = func(_ *ClanSystem, _ context.Context, clanID int32, announcement []byte) error {
		annCalls++
		if clanID != 3 {
			t.Fatalf("clan id %d", clanID)
		}
		savedAnn = append([]byte(nil), announcement...)
		return nil
	}
	saveClanMemberNotes = func(_ *ClanSystem, _ context.Context, clanID, charID int32, notes []byte) error {
		noteCalls++
		if clanID != 3 || charID != 11 {
			t.Fatalf("notes target %d/%d", clanID, charID)
		}
		savedNotes = append([]byte(nil), notes...)
		return nil
	}

	ws := world.NewState()
	leader := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 11, Name: "Ada", SessionID: 1, Session: newSkillTestSession(t, 1), ClanID: 3,
	})
	member := &world.ClanMember{CharID: 11, CharName: "Ada", Rank: world.ClanRankPrince}
	clan := &world.ClanInfo{
		ClanID: 3, ClanName: "knights", LeaderID: 11,
		Members: map[int32]*world.ClanMember{11: member},
	}
	ws.Clans.AddClan(clan)
	sys := NewClanSystem(&handler.Deps{World: ws, Log: zap.NewNop()})

	longText := strings.Repeat("a", 500)
	sys.UpdateSettings(leader.Session, leader, 15, longText)
	if annCalls != 1 || len(savedAnn) != 478 || string(clan.Announcement) != strings.Repeat("a", 478) {
		t.Fatalf("announcement was not truncated to 478 bytes, calls=%d len=%d", annCalls, len(savedAnn))
	}
	annPkt := onePacketBox(t, drainSkillTestPackets(leader.Session), 168)
	if got := string(annPkt[2 : 2+478]); got != strings.Repeat("a", 478) || annPkt[2+478] != 0 {
		t.Fatal("packet 168 did not echo the saved announcement")
	}

	sys.UpdateSettings(leader.Session, leader, 16, "note")
	if noteCalls != 1 || string(savedNotes) != "note" || string(member.Notes) != "note" {
		t.Fatalf("notes were not saved: %q", member.Notes)
	}
	notePkt := onePacketBox(t, drainSkillTestPackets(leader.Session), 169)
	if string(notePkt[2:6]) != "Ada\x00" {
		t.Fatalf("notes packet name = %q", notePkt[2:6])
	}
	fixed := notePkt[6 : 6+62]
	if string(fixed[:4]) != "note" || fixed[4] != 0 || fixed[61] != 0 {
		t.Fatal("notes packet is not a 62-byte zero-padded field")
	}
}

func TestUpdateSettingsRejectsANonLeaderAndAFailedSave(t *testing.T) {
	prevAnn := saveClanAnnouncement
	t.Cleanup(func() { saveClanAnnouncement = prevAnn })
	calls := 0
	saveClanAnnouncement = func(*ClanSystem, context.Context, int32, []byte) error {
		calls++
		return errors.New("db down")
	}

	ws := world.NewState()
	leader := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 11, Name: "Ada", SessionID: 1, Session: newSkillTestSession(t, 1), ClanID: 3,
	})
	other := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 12, Name: "Bea", SessionID: 2, Session: newSkillTestSession(t, 2), ClanID: 3,
	})
	clan := &world.ClanInfo{ClanID: 3, ClanName: "knights", LeaderID: 11, Members: map[int32]*world.ClanMember{}}
	ws.Clans.AddClan(clan)
	sys := NewClanSystem(&handler.Deps{World: ws, Log: zap.NewNop()})

	sys.UpdateSettings(other.Session, other, 15, "nope")
	refused := drainSkillTestPackets(other.Session)
	if calls != 0 || clan.Announcement != nil || packetSubcode(refused) == 168 || !hasServerMessage(refused, 518) {
		t.Fatal("a non-leader should be refused before the announcement is saved")
	}

	sys.UpdateSettings(leader.Session, leader, 15, "hello")
	if calls != 1 || clan.Announcement != nil {
		t.Fatal("a failed save changed the in-memory announcement")
	}
	if box := packetSubcode(drainSkillTestPackets(leader.Session)); box == 168 {
		t.Fatal("a failed save sent packet 168")
	}

	outsider := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 13, Name: "Cyd", SessionID: 3, Session: newSkillTestSession(t, 3),
	})
	sys.UpdateSettings(outsider.Session, outsider, 15, "hello")
	if calls != 1 {
		t.Fatal("a player without a clan reached the save")
	}
}

func onePacketBox(t *testing.T, packets [][]byte, sub byte) []byte {
	t.Helper()
	var found []byte
	for _, pkt := range packets {
		if len(pkt) >= 2 && pkt[0] == packet.S_OPCODE_EVENT && pkt[1] == sub {
			if found != nil {
				t.Fatalf("more than one packet %d", sub)
			}
			found = pkt
		}
	}
	if found == nil {
		t.Fatalf("missing packet box %d among %d packets", sub, len(packets))
	}
	return found
}

func packetSubcode(packets [][]byte) byte {
	for _, pkt := range packets {
		if len(pkt) >= 2 && pkt[0] == packet.S_OPCODE_EVENT {
			return pkt[1]
		}
	}
	return 0
}
