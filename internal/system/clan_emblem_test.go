package system

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestUploadEmblemAllowsPrinceAndLeaguePrince(t *testing.T) {
	prev := saveClanEmblemID
	t.Cleanup(func() { saveClanEmblemID = prev })
	var saves int
	saveClanEmblemID = func(_ *ClanSystem, _ context.Context, clanID, emblemID int32) error {
		saves++
		if clanID != 8 || emblemID == 0 {
			t.Fatalf("saved clan=%d emblem=%d", clanID, emblemID)
		}
		return nil
	}

	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(wd); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})
	if err := os.Mkdir("emblem", 0o755); err != nil {
		t.Fatal(err)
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
		ClanID: 8, ClanName: "union", LeaderID: guardian.CharID,
		Members: map[int32]*world.ClanMember{
			league.CharID:   {CharID: league.CharID, CharName: league.Name},
			prince.CharID:   {CharID: prince.CharID, CharName: prince.Name},
			guardian.CharID: {CharID: guardian.CharID, CharName: guardian.Name},
			99:              {CharID: 99, CharName: "offline"},
		},
	}
	ws.Clans.AddClan(clan)
	sys := NewClanSystem(&handler.Deps{World: ws, Log: zap.NewNop()})
	emblem := bytes.Repeat([]byte{0xAB}, 384)

	sys.UploadEmblem(guardian.Session, guardian, emblem)
	if saves != 0 || clan.EmblemID != 0 {
		t.Fatal("a guardian uploaded an emblem")
	}
	sys.UploadEmblem(league.Session, league, emblem[:383])
	if saves != 0 || clan.EmblemID != 0 {
		t.Fatal("a short emblem was accepted")
	}

	sys.UploadEmblem(league.Session, league, emblem)
	if saves != 1 || clan.EmblemStatus != 1 || clan.EmblemID == 0 {
		t.Fatalf("league prince upload saves=%d id=%d status=%d", saves, clan.EmblemID, clan.EmblemStatus)
	}
	firstID := clan.EmblemID
	stored, err := os.ReadFile(fmt.Sprintf("emblem/%d", firstID))
	if err != nil || !bytes.Equal(stored, emblem) {
		t.Fatalf("emblem file: %v", err)
	}
	assertEmblemReset(t, drainSkillTestPackets(league.Session), league.CharID, firstID)
	assertEmblemReset(t, drainSkillTestPackets(prince.Session), prince.CharID, firstID)
	if len(drainSkillTestPackets(guardian.Session)) == 0 {
		t.Fatal("an online guardian should still see the new emblem")
	}

	sys.UploadEmblem(prince.Session, prince, bytes.Repeat([]byte{0xCD}, 384))
	if saves != 2 || clan.EmblemID == firstID {
		t.Fatal("a prince should be able to replace the emblem")
	}

	outsider := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 24, Name: "Out", SessionID: 4, Session: newSkillTestSession(t, 4),
		ClanRank: world.ClanRankPrince,
	})
	sys.UploadEmblem(outsider.Session, outsider, emblem)
	if saves != 2 {
		t.Fatal("a prince without a clan uploaded an emblem")
	}
}

func TestUploadEmblemKeepsTheOldIDWhenTheSaveFails(t *testing.T) {
	prev := saveClanEmblemID
	t.Cleanup(func() { saveClanEmblemID = prev })
	saveClanEmblemID = func(*ClanSystem, context.Context, int32, int32) error {
		return errors.New("db down")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(wd); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})
	if err := os.Mkdir("emblem", 0o755); err != nil {
		t.Fatal(err)
	}

	ws := world.NewState()
	prince := addSkillTestPlayer(ws, &world.PlayerInfo{
		CharID: 31, Name: "Prince", SessionID: 1, Session: newSkillTestSession(t, 1),
		ClanID: 4, ClanRank: world.ClanRankPrince,
	})
	clan := &world.ClanInfo{
		ClanID: 4, ClanName: "house", LeaderID: 31, EmblemID: 7,
		Members: map[int32]*world.ClanMember{31: {CharID: 31, CharName: "Prince"}},
	}
	ws.Clans.AddClan(clan)
	sys := NewClanSystem(&handler.Deps{World: ws, Log: zap.NewNop()})
	sys.UploadEmblem(prince.Session, prince, bytes.Repeat([]byte{1}, 384))
	if clan.EmblemID != 7 || clan.EmblemStatus != 0 {
		t.Fatalf("failed save changed the emblem to %d status %d", clan.EmblemID, clan.EmblemStatus)
	}
}

func assertEmblemReset(t *testing.T, packets [][]byte, charID, emblemID int32) {
	t.Helper()
	for _, pkt := range packets {
		if len(pkt) < 10 || pkt[0] != packet.S_OPCODE_CHARSYNACK || pkt[1] != 0x3c {
			continue
		}
		gotID := int32(pkt[2]) | int32(pkt[3])<<8 | int32(pkt[4])<<16 | int32(pkt[5])<<24
		gotEmblem := int32(pkt[6]) | int32(pkt[7])<<8 | int32(pkt[8])<<16 | int32(pkt[9])<<24
		if gotID == charID && gotEmblem == emblemID {
			return
		}
	}
	t.Fatalf("missing emblem reset for char %d emblem %d", charID, emblemID)
}
