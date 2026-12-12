package system

import (
	"bytes"
	"testing"
	"time"

	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestGodotDecisionIsNotSequence(t *testing.T) {
	for _, tc := range []struct {
		seq                     int32
		response, echo          uint16
		truncate, join, ignored bool
	}{
		{0, 1, 953, false, true, false}, {1, 0, 953, false, false, false},
		{2, 1, 953, true, false, true}, {3, 1, 954, false, false, true}, {4, 2, 953, false, false, true},
	} {
		ws := world.NewState()
		deps := &handler.Deps{World: ws, Log: zap.NewNop()}
		deps.Party = NewPartySystem(deps)
		a := addSkillTestPlayer(ws, &world.PlayerInfo{SessionID: 1, Session: newSkillTestSession(t, 1), CharID: 1001, Name: "a"})
		b := addSkillTestPlayer(ws, &world.PlayerInfo{SessionID: 2, Session: newSkillTestSession(t, 2), CharID: 1002, Name: "b"})
		b.Session.Godot = true
		b.PendingYesNoType = 953
		b.PendingYesNoData = a.CharID
		w := packet.NewWriterWithOpcode(packet.C_OPCODE_ATTR)
		w.WriteH(953)
		w.WriteD(tc.seq)
		w.WriteH(tc.echo)
		w.WriteH(tc.response)
		raw := w.RawBytes()
		if tc.truncate {
			raw = raw[:10]
		}
		handler.HandleAttr(b.Session, packet.NewReader(raw), deps)
		if ws.Parties.IsInParty(b.CharID) != tc.join || (b.PendingYesNoType != 0) != tc.ignored {
			t.Errorf("unexpected party state for %+v", tc)
		}
	}
}

func TestGodotSkillAndLevelLimits(t *testing.T) {
	s := newSkillTestSystem(t, world.NewState())
	s.deps.Config = &config.Config{}
	p := &world.PlayerInfo{Session: newSkillTestSession(t, 1), ClassType: 1, MaxHP: 110, MaxMP: 49}
	c := s.deps.Config
	c.Character.MaxHP[1], c.Character.MaxMP[1] = 100, 50
	p.EquipBonuses.AddHP = 10
	p.AddBuff(&world.ActiveBuff{SkillID: 7, DeltaMaxHP: 5})
	applyLevelGrowth(p, 20, 10, s.deps)
	if p.MaxHP != 115 || p.MaxMP != 50 {
		t.Fatalf("total hp/mp = %d/%d", p.MaxHP, p.MaxMP)
	}
	now := time.Now()
	sk := &data.SkillInfo{SkillID: 13, ReuseDelay: 500}
	s.startSkillDelay(p, sk, now)
	if !p.SkillDelayUntil.Equal(now.Add(500*time.Millisecond)) || len(drainSkillTestPackets(p.Session)) != 0 {
		t.Fatal("disabled UI must not disable cooldown")
	}
	c.Godot.SkillDelayPacket = true
	s.startSkillDelay(p, sk, now)
	s.startSkillDelay(p, &data.SkillInfo{}, now)
	pkts := drainSkillTestPackets(p.Session)
	if len(pkts) != 1 || !bytes.Equal(pkts[0], []byte{250, 243, 13, 0, 244, 1, 0, 0}) {
		t.Fatalf("delay: %x", pkts)
	}
}
