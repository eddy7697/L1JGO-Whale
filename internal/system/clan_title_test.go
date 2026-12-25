package system

import (
	"testing"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestSetTitleRejectsAnEmptyNameOrTitle(t *testing.T) {
	ws := world.NewState()
	player := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 1, Name: "Ada", SessionID: 1, Session: newSkillTestSession(t, 1),
		Level: 50, Title: "old",
	})
	sys := NewClanSystem(&handler.Deps{World: ws, Log: zap.NewNop()})

	sys.SetTitle(player.Session, player, "", "Captain")
	sys.SetTitle(player.Session, player, "Ada", "")
	if player.Title != "old" {
		t.Fatalf("empty input changed the title to %q", player.Title)
	}
	packets := drainSkillTestPackets(player.Session)
	if !hasServerMessage(packets, 196) {
		t.Fatal("empty name or title should send message 196")
	}
}

func TestGMCanRetitleAnyOnlinePlayer(t *testing.T) {
	ws := world.NewState()
	gm := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 1, Name: "GM", SessionID: 1, Session: newSkillTestSession(t, 1),
		AccessLevel: world.AccessLevelGM, Level: 1,
	})
	target := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 2, Name: "Newbie", SessionID: 2, Session: newSkillTestSession(t, 2),
		Level: 1, ClanID: 9, X: 200, Y: 200, MapID: 4,
	})
	sys := NewClanSystem(&handler.Deps{World: ws, Log: zap.NewNop()})

	sys.SetTitle(gm.Session, gm, "missing", "Nope")
	if target.Title != "" {
		t.Fatal("an unknown name changed a title")
	}

	sys.SetTitle(gm.Session, gm, "Newbie", "Summoned")
	if target.Title != "Summoned" || !target.Dirty {
		t.Fatalf("GM title = %q dirty=%v", target.Title, target.Dirty)
	}
	if !hasCharTitlePacket(drainSkillTestPackets(target.Session), target.CharID) {
		t.Fatal("the target did not receive the title packet")
	}

	gm.GMModeOff = true
	sys.SetTitle(gm.Session, gm, "Newbie", "Blocked")
	if target.Title != "Summoned" {
		t.Fatal("a GM with GM mode off bypassed the title rules")
	}
}

func TestCrownWhoIsNotLeaderGetsMessage201(t *testing.T) {
	ws := world.NewState()
	crown := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 11, Name: "Crown", SessionID: 1, Session: newSkillTestSession(t, 1),
		ClassType: 0, ClanID: 5, ClanName: "knights", Level: 40,
	})
	member := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 12, Name: "Member", SessionID: 2, Session: newSkillTestSession(t, 2),
		ClanID: 5, Level: 20, Title: "keep", X: 80, Y: 80, MapID: 4,
	})
	outsider := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 13, Name: "Out", SessionID: 3, Session: newSkillTestSession(t, 3),
		ClanID: 6, Level: 20, Title: "stay", X: 90, Y: 90, MapID: 4,
	})
	knight := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 14, Name: "Knight", SessionID: 4, Session: newSkillTestSession(t, 4),
		ClassType: 1, ClanID: 5, Level: 40,
	})
	ws.Clans.AddClan(&world.ClanInfo{
		ClanID: 5, ClanName: "knights", LeaderID: 99,
		Members: map[int32]*world.ClanMember{
			11: {CharID: 11, CharName: "Crown"},
			12: {CharID: 12, CharName: "Member"},
			14: {CharID: 14, CharName: "Knight"},
		},
	})
	sys := NewClanSystem(&handler.Deps{World: ws, Log: zap.NewNop()})

	sys.SetTitle(crown.Session, crown, "Member", "changed")
	refused := drainSkillTestPackets(crown.Session)
	if member.Title != "keep" || !hasServerMessage(refused, 201) {
		t.Fatal("a non-leader crown should get message 201 and leave the title")
	}

	sys.SetTitle(crown.Session, crown, "Out", "changed")
	if outsider.Title != "stay" || hasServerMessage(drainSkillTestPackets(crown.Session), 201) {
		t.Fatal("a crown got message 201 for a different clan")
	}

	sys.SetTitle(knight.Session, knight, "Member", "changed")
	if member.Title != "keep" || hasServerMessage(drainSkillTestPackets(knight.Session), 201) {
		t.Fatal("a knight got message 201")
	}

	ws.Clans.GetClan(5).LeaderID = crown.CharID
	sys.SetTitle(crown.Session, crown, "Member", "Granted")
	if member.Title != "Granted" {
		t.Fatal("the clan leader should still grant a title")
	}
}
