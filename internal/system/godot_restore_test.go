package system

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

func TestGodotWisdomPotionSP(t *testing.T) {
	for _, action := range []string{"expire", "remove", "death", "gm", "refresh"} {
		t.Run(action, func(t *testing.T) {
			deps := &handler.Deps{World: world.NewState()}
			skills := NewSkillSystem(deps)
			deps.Skill = skills
			use := NewItemUseSystem(deps)
			p := addSkillTestPlayer(deps.World, &world.PlayerInfo{
				CharID: 100, SessionID: 1, Session: newSkillTestSession(t, 1),
				SP: 3, MR: 50, BaseMR: 45,
			})
			p.Session.Godot = true
			use.applyWisdom(p.Session, p, 60, 2, 0)
			drainSkillTestPackets(p.Session)
			switch action {
			case "expire":
				p.GetBuff(handler.SkillStatusWisdomPotion).TicksLeft = 1
				skills.TickPlayerBuffs(p)
			case "remove":
				skills.RemoveBuffAndRevert(p, handler.SkillStatusWisdomPotion)
			case "death":
				skills.ClearAllBuffsOnDeath(p)
			case "gm":
				skills.GMClearAllStatuses(p)
			case "refresh":
				use.applyWisdom(p.Session, p, 60, 2, 0)
			}
			found := false
			for _, msg := range drainSkillTestPackets(p.Session) {
				if msg[0] == packet.S_OPCODE_MAGIC_STATUS {
					found = true
					if !bytes.Equal(msg, []byte{packet.S_OPCODE_MAGIC_STATUS, 3, 5, 0}) {
						t.Errorf("S_SPMR = %x, want equipment SP 3, MR 5", msg)
					}
				}
			}
			if !found {
				t.Error("missing S_SPMR")
			}
			if action == "refresh" {
				if p.SP != 5 || p.WisdomSP != 2 || p.WisdomTicks != 300 || !p.HasBuff(handler.SkillStatusWisdomPotion) {
					t.Fatalf("refresh: SP=%d wisdom=%d ticks=%d", p.SP, p.WisdomSP, p.WisdomTicks)
				}
			} else if p.SP != 3 || p.WisdomSP != 0 || p.WisdomTicks != 0 || p.HasBuff(handler.SkillStatusWisdomPotion) {
				t.Fatalf("removal: SP=%d wisdom=%d ticks=%d", p.SP, p.WisdomSP, p.WisdomTicks)
			}
		})
	}
}

func TestGodotDisconnectReturnsTradeItems(t *testing.T) {
	player := newTradeTestPlayer(t, 1, 100, "A")
	partner := newTradeTestPlayer(t, 2, 200, "B")
	player.Session.Godot = true
	player.Session.ItemDescNoGfxFallback = true
	trades := newTradeStateSystem(t, player, partner)
	items := trades.deps.Items
	items.Get(1003).ItemDescID = 4321
	input := &InputSystem{worldState: trades.deps.World}
	input.SetItemTable(items)

	wand := addTradeStateItem(player)
	wand.Identified = true
	player.Inv.AddItem(world.AdenaItemID, 50, "金幣", 5, 0, true, 1)
	openTradeForTest(player, partner)
	trades.AddItem(player.Session, player, wand.ObjectID, 1)
	trades.AddItem(player.Session, player, 0, 50)
	drainSkillTestPackets(player.Session)
	partner.Session.Close()
	input.worldState.RemovePlayer(partner.SessionID)
	input.cancelDisconnectedTrade(partner)

	returned := player.Inv.FindByObjectID(wand.ObjectID)
	gold := player.Inv.FindByItemID(world.AdenaItemID)
	if returned == nil || !returned.Identified || returned.ChargeCount != 7 || gold == nil || gold.Count != 50 {
		t.Fatalf("restored wand=%+v, gold=%+v", returned, gold)
	}
	if player.TradePartnerID != 0 || player.TradeGold != 0 || len(player.TradeItems) != 0 || partner.TradePartnerID != 0 {
		t.Fatal("trade was not cleared")
	}
	got := drainSkillTestPackets(player.Session)
	if len(got) < 2 || len(got[0]) < 24 || binary.LittleEndian.Uint16(got[0][5:]) != 4321 || binary.LittleEndian.Uint32(got[0][len(got[0])-5:]) != 7 {
		t.Fatalf("missing item description or tradable flag: %x", got)
	}
	if gold.InvGfx != 5 || gold.Bless != 1 {
		t.Fatalf("incorrect restored gold: %+v", gold)
	}
	handler.SendAddItem(player.Session, returned, items.Get(1003))
	handler.SendAddItem(player.Session, gold, items.Get(world.AdenaItemID))
	handler.SendWeightUpdate(player.Session, player)
	handler.SendTradeStatus(player.Session, 1)
	want := drainSkillTestPackets(player.Session)
	if len(got) != len(want) {
		t.Fatalf("got %x, want %x", got, want)
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("packet %d: got %x, want %x", i, got[i], want[i])
		}
	}
}
