package system

import (
	"context"
	"errors"
	"testing"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func emblemStatusPacket(status int) []byte {
	flag := byte(0)
	if status == 1 {
		flag = 1
	}
	return []byte{packet.S_OPCODE_EVENT, 173, 1, flag, 0, 0, 0, 0}
}

func hasEmblemStatus(packets [][]byte, status int) bool {
	want := emblemStatusPacket(status)
	for _, pkt := range packets {
		if len(pkt) == len(want) {
			match := true
			for i := range want {
				if pkt[i] != want[i] {
					match = false
					break
				}
			}
			if match {
				return true
			}
		}
	}
	return false
}

func TestSetEmblemStatusOnlyRulersNotifyOnlineMembers(t *testing.T) {
	prev := saveClanEmblemStatus
	t.Cleanup(func() { saveClanEmblemStatus = prev })
	var savedClan int32
	var savedStatus int16
	var saves int
	saveClanEmblemStatus = func(_ *ClanSystem, _ context.Context, clanID int32, status int16) error {
		saves++
		savedClan = clanID
		savedStatus = status
		return nil
	}

	ws := world.NewState()
	league := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 21, Name: "League", SessionID: 1, Session: newSkillTestSession(t, 1),
		ClanID: 8, ClanRank: world.ClanRankLeaguePrince,
	})
	prince := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 22, Name: "Prince", SessionID: 2, Session: newSkillTestSession(t, 2),
		ClanID: 8, ClanRank: world.ClanRankPrince,
	})
	guardian := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 23, Name: "Guard", SessionID: 3, Session: newSkillTestSession(t, 3),
		ClanID: 8, ClanRank: world.ClanRankGuardian,
	})
	clan := &world.ClanInfo{
		ClanID: 8, ClanName: "union", EmblemStatus: 1,
		Members: map[int32]*world.ClanMember{
			league.CharID:   {CharID: league.CharID, CharName: league.Name},
			prince.CharID:   {CharID: prince.CharID, CharName: prince.Name},
			guardian.CharID: {CharID: guardian.CharID, CharName: guardian.Name},
			99:              {CharID: 99, CharName: "offline"},
		},
	}
	ws.Clans.AddClan(clan)
	sys := NewClanSystem(&handler.Deps{World: ws, Log: zap.NewNop()})

	sys.SetEmblemStatus(guardian.Session, guardian, 0)
	if saves != 0 || clan.EmblemStatus != 1 || len(drainSkillTestPackets(prince.Session)) != 0 {
		t.Fatal("a guardian changed the emblem status")
	}

	sys.SetEmblemStatus(league.Session, league, 0)
	if saves != 1 || savedClan != 8 || savedStatus != 0 || clan.EmblemStatus != 0 {
		t.Fatalf("save clan=%d status=%d memory=%d saves=%d", savedClan, savedStatus, clan.EmblemStatus, saves)
	}
	if !hasEmblemStatus(drainSkillTestPackets(league.Session), 0) ||
		!hasEmblemStatus(drainSkillTestPackets(prince.Session), 0) ||
		!hasEmblemStatus(drainSkillTestPackets(guardian.Session), 0) {
		t.Fatal("an online member missed the off flag")
	}

	outsider := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 24, Name: "Out", SessionID: 4, Session: newSkillTestSession(t, 4),
		ClanRank: world.ClanRankPrince,
	})
	sys.SetEmblemStatus(outsider.Session, outsider, 1)
	if saves != 1 || clan.EmblemStatus != 0 {
		t.Fatal("a prince without a clan changed the emblem")
	}
}

func TestSetEmblemStatusNotifiesWhenTheSaveFails(t *testing.T) {
	prev := saveClanEmblemStatus
	t.Cleanup(func() { saveClanEmblemStatus = prev })
	saveClanEmblemStatus = func(*ClanSystem, context.Context, int32, int16) error {
		return errors.New("db down")
	}

	ws := world.NewState()
	prince := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 31, Name: "Prince", SessionID: 1, Session: newSkillTestSession(t, 1),
		ClanID: 4, ClanName: "house", ClanRank: world.ClanRankPrince,
	})
	clan := &world.ClanInfo{
		ClanID: 4, ClanName: "house",
		Members: map[int32]*world.ClanMember{31: {CharID: 31, CharName: "Prince"}},
	}
	ws.Clans.AddClan(clan)
	sys := NewClanSystem(&handler.Deps{World: ws, Log: zap.NewNop()})

	sys.SetEmblemStatus(prince.Session, prince, 2)
	if clan.EmblemStatus != 2 {
		t.Fatalf("status = %d", clan.EmblemStatus)
	}
	if !hasEmblemStatus(drainSkillTestPackets(prince.Session), 0) {
		t.Fatal("a non-one status should reach the client as off")
	}
}
