package handler

import (
	"bytes"
	"testing"

	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestClanOfficerChatReachesOnlyOfficers(t *testing.T) {
	ws, guardian, prince, public, blocked := clanChatPlayers(t)
	blocked.ExcludeList = []string{guardian.Name}
	deps := &Deps{World: ws, Log: zap.NewNop()}

	HandleChat(guardian.Session, chatShowIDReader(ChatClanOfficer, "hold"), deps)

	officer := buildGlobalChat(ChatClan, "{{"+guardian.Name+"}} hold")
	if !clanChatSaw(drainHandlerTestPackets(guardian.Session), officer) || !clanChatSaw(drainHandlerTestPackets(prince.Session), officer) {
		t.Fatal("幹部頻道應送給守護騎士與君主，封包 type 為血盟 4")
	}
	if clanChatSaw(drainHandlerTestPackets(public.Session), officer) || clanChatSaw(drainHandlerTestPackets(blocked.Session), officer) {
		t.Fatal("一般成員與已斷絕的幹部不應收到幹部頻道")
	}

	HandleChat(public.Session, chatShowIDReader(ChatClanOfficer, "nope"), deps)
	if clanChatSaw(drainHandlerTestPackets(prince.Session), buildGlobalChat(ChatClan, "{{"+public.Name+"}} nope")) {
		t.Fatal("一般成員不能發送幹部頻道")
	}
}

func TestClanPrinceAnnouncementReachesTheWholeClan(t *testing.T) {
	ws, guardian, prince, public, blocked := clanChatPlayers(t)
	blocked.ExcludeList = []string{prince.Name}
	deps := &Deps{World: ws, Log: zap.NewNop()}

	HandleChat(prince.Session, chatShowIDReader(ChatClanPrince, "hear"), deps)

	notice := buildGlobalChat(ChatClanPrince, "{"+prince.Name+"}hear")
	if !clanChatSaw(drainHandlerTestPackets(prince.Session), notice) || !clanChatSaw(drainHandlerTestPackets(guardian.Session), notice) || !clanChatSaw(drainHandlerTestPackets(public.Session), notice) {
		t.Fatal("王族公告應送給全盟，文字是 {名字} 直接接內容")
	}
	if clanChatSaw(drainHandlerTestPackets(blocked.Session), notice) {
		t.Fatal("斷絕君主的成員不應收到王族公告")
	}

	HandleChat(guardian.Session, chatShowIDReader(ChatClanPrince, "nope"), deps)
	if clanChatSaw(drainHandlerTestPackets(prince.Session), buildGlobalChat(ChatClanPrince, "{"+guardian.Name+"}nope")) {
		t.Fatal("守護騎士不能發送王族公告")
	}
}

func TestLeaguePrinceCanAnnounceAndOfficerChat(t *testing.T) {
	ws := world.NewState()
	leader := clanChatPlayer(t, ws, 1, "League", world.ClanRankLeaguePrince)
	member := clanChatPlayer(t, ws, 2, "Ally", world.ClanRankLeaguePublic)
	addClanChat(ws, 8, leader, member)
	deps := &Deps{World: ws, Log: zap.NewNop()}

	HandleChat(leader.Session, chatShowIDReader(ChatClanPrince, "war"), deps)
	if !clanChatSaw(drainHandlerTestPackets(member.Session), buildGlobalChat(ChatClanPrince, "{League}war")) {
		t.Fatal("聯盟君主應能發送王族公告")
	}

	HandleChat(leader.Session, chatShowIDReader(ChatClanOfficer, "plan"), deps)
	if clanChatSaw(drainHandlerTestPackets(member.Session), buildGlobalChat(ChatClan, "{{League}} plan")) {
		t.Fatal("聯盟一般成員不應收到幹部頻道")
	}
	if !clanChatSaw(drainHandlerTestPackets(leader.Session), buildGlobalChat(ChatClan, "{{League}} plan")) {
		t.Fatal("聯盟君主屬於幹部，應收到自己的幹部頻道")
	}
}

func clanChatPlayers(t *testing.T) (*world.State, *world.PlayerInfo, *world.PlayerInfo, *world.PlayerInfo, *world.PlayerInfo) {
	t.Helper()
	ws := world.NewState()
	guardian := clanChatPlayer(t, ws, 1, "Guard", world.ClanRankGuardian)
	prince := clanChatPlayer(t, ws, 2, "King", world.ClanRankPrince)
	public := clanChatPlayer(t, ws, 3, "Folk", world.ClanRankPublic)
	blocked := clanChatPlayer(t, ws, 4, "Shut", world.ClanRankGuardian)
	addClanChat(ws, 3, guardian, prince, public, blocked)
	return ws, guardian, prince, public, blocked
}

func clanChatPlayer(t *testing.T, ws *world.State, id int32, name string, rank int16) *world.PlayerInfo {
	t.Helper()
	p := &world.PlayerInfo{
		Session:   newRecallSession(t, uint64(id)),
		SessionID: uint64(id),
		CharID:    id,
		Name:      name,
		ClanRank:  rank,
		X:         100,
		Y:         100,
		MapID:     4,
		Inv:       world.NewInventory(),
	}
	ws.AddPlayer(p)
	return p
}

func addClanChat(ws *world.State, clanID int32, members ...*world.PlayerInfo) {
	clan := &world.ClanInfo{ClanID: clanID, ClanName: "Kent", Members: map[int32]*world.ClanMember{}}
	ws.Clans.AddClan(clan)
	for _, member := range members {
		member.ClanID = clanID
		member.ClanName = clan.ClanName
		ws.Clans.AddMember(clanID, &world.ClanMember{CharID: member.CharID, CharName: member.Name, Rank: member.ClanRank})
	}
}

func clanChatSaw(packets [][]byte, want []byte) bool {
	for _, pkt := range packets {
		if bytes.Equal(pkt, want) {
			return true
		}
	}
	return false
}
