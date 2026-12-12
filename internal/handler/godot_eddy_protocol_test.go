package handler

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

func TestGodotEddyPlayerPackets(t *testing.T) {
	sess := newHandlerTestSession(t, 1)
	deps := &Deps{Config: &config.Config{}, Log: zap.NewNop()}
	deps.Config.Godot.Enabled = true
	deps.Config.Server.StartTime = 1171222333
	HandleVersion(sess, nil, deps)
	p := &world.PlayerInfo{CharID: 345, Level: 61, HP: 80000, MaxHP: 90000, MP: 70000, MaxMP: 81000,
		AC: -20, Food: 218, Lawful: -2, FireRes: 15, WaterRes: -11, WindRes: 20, EarthRes: -7,
		MR: 61, BaseMR: 71, SP: 6, WisdomSP: 2, Inv: world.NewInventory(),
		ResetTempLevel: 60, ResetMaxLevel: 77, Str: 15, Cha: 17}
	SendPlayerStatus(sess, p)
	SendAbilityScores(sess, p)
	SendMagicStatus(sess, p, 22)
	SendCharResetInit(sess, 14, 2, 77)
	SendCharResetLevel(sess, p)
	sendNewCharPack(sess, &persist.CharacterRow{Name: "Buddy3", MaxHP: 14, MaxMP: 2, AC: 10, Level: 1})
	pkts := drainHandlerTestPackets(sess)
	if !sess.Godot || len(pkts) != 7 {
		t.Fatalf("version did not select Godot: %x", pkts)
	}
	if v := pkts[0]; len(v) != 36 || v[0] != 139 || binary.LittleEndian.Uint32(v[26:]) != 0x087f7dc2 || binary.LittleEndian.Uint32(v[30:]) != 1171222333 {
		t.Fatalf("S_ServerVersion %x", v)
	}
	// l1_proto380 SOwnCharStatus::decode: 32-bit HP/MP, one-byte AC, clock, food, weight and signed resistances.
	status := pkts[1]
	if len(status) != 53 || status[0] != 8 || binary.LittleEndian.Uint32(status[16:]) != 80000 ||
		binary.LittleEndian.Uint32(status[28:]) != 81000 || status[32] != 236 || binary.LittleEndian.Uint32(status[33:])%300 != 0 ||
		!bytes.Equal(status[37:], []byte{218, 0, 254, 255, 15, 0, 245, 255, 20, 0, 249, 255, 0, 0, 0, 0}) {
		t.Fatalf("S_OwnCharStatus %x", status)
	}
	if !bytes.Equal(pkts[2], []byte{174, 236, 15, 0, 245, 255, 20, 0, 249, 255}) || !bytes.Equal(pkts[3], []byte{37, 4, 246, 255}) {
		t.Fatalf("S_OwnCharAttrDef or S_SPMR %x", pkts[2:4])
	}
	if !bytes.Equal(pkts[4], []byte{64, 1, 14, 0, 2, 0, 10, 77}) ||
		!bytes.Equal(pkts[5], []byte{64, 2, 60, 77, 0x90, 0x5f, 0x68, 0x3c, 236, 255, 15, 0, 0, 0, 0, 17}) {
		t.Fatalf("S_CharReset %x", pkts[4:6])
	}
	if b := pkts[6]; len(b) != 35 || b[0] != 127 || b[13] != 14 || b[17] != 2 || b[21] != 10 || b[22] != 1 || b[34] != 1 {
		t.Fatalf("S_NewCharPacket %x", b)
	}
}

func TestEddyCharacterName(t *testing.T) {
	for raw, want := range map[string]string{" 測　試 012\t": "測試012", "  　": "", "A-1": "", "A7": "A7"} {
		if got := normalizeCharacterName(raw); got != want {
			t.Errorf("name %q = %q want %q", raw, got, want)
		}
	}
}

func TestGodotEddyChatOptionsAndRouting(t *testing.T) {
	deps := &Deps{Config: &config.Config{}, World: world.NewState(), Log: zap.NewNop(), GMAdmin: NewGMAdminState()}
	cfg := &deps.Config.Gameplay
	cfg.GlobalChatLevel, cfg.WhisperChatLevel, cfg.WorldChatMinFood, cfg.WorldChatFoodCost = 5, 6, 6, 5
	a := &world.PlayerInfo{SessionID: 1, Session: newHandlerTestSession(t, 1), CharID: 71, Name: "A", Food: 100, Level: 5, ClanID: 7}
	b := &world.PlayerInfo{SessionID: 2, Session: newHandlerTestSession(t, 2), CharID: 72, Name: "B", ClanID: 7}
	deps.World.AddPlayer(a)
	deps.World.AddPlayer(b)
	deps.World.Clans.AddClan(&world.ClanInfo{ClanID: 7, Members: map[int32]*world.ClanMember{71: {}, 72: {}}})
	deps.World.Parties.CreateParty(71, 72, world.PartyTypeNormal)
	deps.World.ChatParties.CreateParty(71, 72)
	reg := packet.NewRegistry(deps.Log)
	RegisterAll(reg, deps)
	dispatch := func(p *world.PlayerInfo, data ...byte) {
		t.Helper()
		if err := reg.Dispatch(p.Session, packet.StateInWorld, data); err != nil {
			t.Fatal(err)
		}
	}
	expect := func(p *world.PlayerInfo, prefixes ...[]byte) {
		t.Helper()
		got := drainHandlerTestPackets(p.Session)
		if len(got) != len(prefixes) {
			t.Fatalf("%s got %x, want %x", p.Name, got, prefixes)
		}
		for i, pre := range prefixes {
			if !bytes.HasPrefix(got[i], pre) {
				t.Fatalf("%s packet %d got %x want prefix %x", p.Name, i, got[i], pre)
			}
		}
	}
	for _, preset := range []byte{90, 91, 94, 95, 122, 123, 126, 127} {
		dispatch(b, 26, 255, preset)
		if b.ChatDisabled.World != (preset&1 == 0) || b.ChatDisabled.Whisper != (preset&4 == 0) {
			t.Fatalf("chat preset %d gave %+v", preset, b.ChatDisabled)
		}
	}
	dispatch(b, 26, 0, 0) // Godot's automatic enter-world reply
	dispatch(b, 26, 0, 3)
	dispatch(b, 26, 255, 88)
	dispatch(b, 26, 2)
	if !b.ChatDisabled.World || b.ChatDisabled.Whisper {
		t.Fatal("invalid options changed channel state")
	}
	dispatch(a, 136, 3, 'x', 0)
	expect(b)
	expect(a, []byte{250, 11, 95}, []byte("\xf3\x03[A] x\x00"))
	dispatch(b, 26, 0, 1)
	dispatch(b, 26, 6, 0)
	dispatch(a, 136, 0, '$', 't', 0)
	expect(b)
	expect(a, []byte{250, 11, 90}, []byte("\xf3\x0c[A] t\x00"))
	dispatch(b, 26, 6, 1)
	dispatch(a, 136, 12, 't', 0)
	expect(b, []byte("\xf3\x0c[A] t\x00"))
	expect(a, []byte{250, 11, 85}, []byte{243, 12})
	dispatch(b, 26, 9, 1)
	dispatch(b, 26, 10, 0)
	dispatch(a, 136, 4, 'c', 0)
	dispatch(a, 136, 11, 'p', 0)
	expect(b)
	expect(a, []byte{243, 4}, []byte{243, 11})
	dispatch(b, 26, 9, 0)
	dispatch(b, 26, 10, 1)
	dispatch(a, 136, 4, 'c', 0)
	dispatch(a, 136, 11, 'p', 0)
	dispatch(a, 136, 14, 'h', 0)
	expect(b, []byte("\xf3\x04{A} c\x00"), []byte("\xf3\x0b(A) p\x00"), []byte{81, 14, 71, 0, 0, 0})
	expect(a, []byte{243, 4}, []byte{243, 11}, []byte{81, 14})
	code := packet.S_OPCODE_MESSAGE_CODE
	dispatch(a, 184, 'B', 0, 'w', 0)
	expect(a, []byte{code, 148, 1, 1, '6', 0}) // 404
	a.Level = 6
	dispatch(b, 26, 2, 0)
	dispatch(a, 184, 'B', 0, 'w', 0)
	expect(a, []byte{code, 205, 0, 1, 'B', 0})
	b.ExcludeList = []string{"A"}
	dispatch(a, 184, 'B', 0, 'w', 0)
	expect(a, []byte{code, 117, 0, 1, 'B', 0})
	expect(b)
	b.ExcludeList = nil
	dispatch(b, 26, 2, 1)
	dispatch(a, 184, 'B', 0, 'w', 0)
	expect(a, []byte("\xf3\x09-> (B) w\x00"))
	expect(b, []byte{73, 'A', 0, 'w', 0})
	a.Level = 4
	dispatch(a, 136, 3, 'x', 0)
	expect(a, []byte{code, 195, 0, 1, '5', 0})
	a.Level = 5
	a.Food = 5
	dispatch(a, 136, 12, 'x', 0)
	expect(a, []byte{code, 206, 1}) // 462
	deps.GMAdmin.WorldChatDisabled = true
	dispatch(a, 136, 3, 'x', 0)
	expect(a, []byte{code, 254, 1}) // 510
	expect(b)
	a.AccessLevel = 200
	dispatch(b, 26, 0, 0)
	dispatch(a, 136, 3, 'x', 0)
	expect(b, []byte("\xf3\x03[******] x\x00"))
	if a.Food != 5 {
		t.Fatal("rejected chat or GM announcement consumed food")
	}
}
