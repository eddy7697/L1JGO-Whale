package handler

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// Captured with tools/EddyPacketFixtures.java. Setting L1J_EDDY_JAR to the
// absolute path of a trusted local jar also checks the fixtures against a
// fresh JVM. Set JAVA_HOME to JDK 25. No server or DB is needed.
const eddyPackets = `buff fa9a410102240000
buff_clear fa9a000002240000
buff_cap fa9aff7f02240000
delay faf3410140e20100
learn_1 a4200800000000000000000000000000000000000000000000000000000000000000000000000000
learn_5 a4320000000040000000000000000000000000000000000000000000000000000000000000000000
learn_9 a4640000000000000000800000000000000000000000000000000000000000000000000000000000
login_9 a4640000000000000000800000000000000000000000000000000000000000000000000000000000
speed ff87d6120001d002
brave 4387d6120003d002
effect 3787d61200022400
weather 73100000
hp e180380100905f0100000000
hp_zero e101000000905f0100000000
mp 2170110100683c0100000000
reset 40030700
invite db000001000000b90354657374000000
duel db000002000000760254657374000000`

func TestEddyJVMPackets(t *testing.T) {
	if jar := os.Getenv("L1J_EDDY_JAR"); jar != "" {
		java := filepath.Join(os.Getenv("JAVA_HOME"), "bin", "java")
		cmd := exec.Command(java, "-cp", jar, "../tools/EddyPacketFixtures.java")
		cmd.Dir = "../../bin"
		if err := os.MkdirAll(cmd.Dir, 0755); err != nil {
			t.Fatal(err)
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("Eddy JVM: %v\n%s", err, out)
		}
		if strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n")) != eddyPackets {
			t.Fatalf("local Eddy getContent() changed\n%s", out)
		}
	}

	s := newHandlerTestSession(t, 1)
	s.Godot = true
	d := &Deps{Config: &config.Config{}}
	d.Config.Godot.BuffIconPacket = true
	for _, seconds := range []int{321, -1, 40000} {
		SendGodotBuffIcon(s, 103, seconds, d)
	}
	SendGodotSkillDelay(s, 321, 123456)
	for _, sk := range []*data.SkillInfo{{SkillLevel: 1, IDBitmask: 8}, {SkillLevel: 5, IDBitmask: 64}, {SkillLevel: 9, IDBitmask: 128}} {
		SendAddSingleSkill(s, sk)
	}
	sendSkillList(s, []*data.SkillInfo{{SkillLevel: 9, IDBitmask: 128}})
	got := drainHandlerTestPackets(s) // the test session queues eight packets
	sendSpeedPacket(s, 1234567, 1, 720)
	sendBravePacket(s, 1234567, 3, 720)
	SendSkillEffect(s, 1234567, 9218)
	SendWeather(s, 16)
	got = append(got, drainHandlerTestPackets(s)...)
	SendHpUpdate(s, &world.PlayerInfo{HP: 80000, MaxHP: 90000})
	SendHpUpdate(s, &world.PlayerInfo{HP: 0, MaxHP: 90000})
	SendMpUpdate(s, &world.PlayerInfo{MP: 70000, MaxMP: 81000})
	SendCharResetElixir(s, 7)
	// The standalone JVM starts with no prior prompts.
	prev := eddyYesNoCounter.Swap(0)
	t.Cleanup(func() { eddyYesNoCounter.Store(prev) })
	SendYesNoDialog(s, 953, "Test")
	SendYesNoDialog(s, 630, "Test")
	got = append(got, drainHandlerTestPackets(s)...)
	rows := strings.Split(eddyPackets, "\n")
	if len(got) != len(rows) {
		t.Fatalf("got %d packets, want %d", len(got), len(rows))
	}

	for i, row := range rows {
		name, raw, _ := strings.Cut(row, " ")
		want, err := hex.DecodeString(raw)
		if err != nil {
			t.Fatal(err)
		}
		t.Run(name, func(t *testing.T) {
			if !bytes.Equal(got[i], want) {
				t.Errorf("Go %x, Eddy %x", got[i], want)
			}
		})
	}
}

func TestGodotPromptRoundTrip(t *testing.T) {
	d := &Deps{World: world.NewState(), Log: zap.NewNop()}
	a := &world.PlayerInfo{SessionID: 1, Session: newHandlerTestSession(t, 1), CharID: 101, Name: "A"}
	b := &world.PlayerInfo{SessionID: 2, Session: newHandlerTestSession(t, 2), CharID: 102, Name: "B"}
	a.Session.Godot, b.Session.Godot = true, true
	d.World.AddPlayer(a)
	d.World.AddPlayer(b)
	prev := eddyYesNoCounter.Swap(0)
	t.Cleanup(func() { eddyYesNoCounter.Store(prev) })
	for i, answer := range []uint16{0, 1} {
		a.FightId, b.FightId = b.CharID, a.CharID
		b.PendingYesNoType, b.PendingYesNoData = 630, a.CharID
		SendYesNoDialog(b.Session, 630, a.Name)
		pkts := drainHandlerTestPackets(b.Session)
		if len(pkts) != 1 || len(pkts[0]) != 12 {
			t.Fatalf("unexpected prompt %x", pkts)
		}
		p := pkts[0]
		seq, kind := binary.LittleEndian.Uint32(p[3:]), binary.LittleEndian.Uint16(p[7:])
		if seq != uint32(i+1) || kind != 630 {
			t.Fatalf("unexpected prompt fields: %x", p)
		}
		// Godot CAttr::encode echoes both the type and sequence.
		w := packet.NewWriterWithOpcode(packet.C_OPCODE_ATTR)
		w.WriteH(kind)
		w.WriteDU(seq)
		w.WriteH(kind)
		w.WriteH(answer)
		HandleAttr(b.Session, packet.NewReader(w.RawBytes()), d)
		if b.PendingYesNoType != 0 || (a.FightId != 0) != (answer == 1) || (b.FightId != 0) != (answer == 1) {
			t.Fatalf("sequence %d was confused with answer %d", seq, answer)
		}
	}
}

func TestLogin38PacketFormatsUnchanged(t *testing.T) {
	s := newHandlerTestSession(t, 1)
	SendHpUpdate(s, &world.PlayerInfo{MaxHP: 90000})
	SendMpUpdate(s, &world.PlayerInfo{MP: 70000, MaxMP: 81000})
	SendWeather(s, 16)
	SendCharResetElixir(s, 7)
	sendBravePacket(s, 1234567, 3, 720)
	sendSkillList(s, []*data.SkillInfo{{SkillLevel: 9, IDBitmask: 128}})
	SendYesNoDialog(s, 630, "A")
	SendAddSingleSkill(s, &data.SkillInfo{SkillLevel: 7, IDBitmask: 0})
	p := drainHandlerTestPackets(s)
	if len(p) != 8 || len(p[0]) != 16 || binary.LittleEndian.Uint32(p[0][1:]) != 0 ||
		len(p[1]) != 16 || len(p[2]) != 8 || len(p[3]) != 8 || len(p[4]) != 16 ||
		len(p[5]) != 40 || p[5][1] != 32 || p[5][10] != 128 ||
		len(p[6]) != 16 || binary.LittleEndian.Uint32(p[6][3:]) != 0 ||
		len(p[7]) != 40 || p[7][1] != 50 {
		t.Fatalf("unexpected Login38 packets: %x", p)
	}
}
