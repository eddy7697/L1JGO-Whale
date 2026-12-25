package handler

import (
	"testing"

	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

type emblemClanStub struct {
	status int
	calls  int
}

func (emblemClanStub) Create(*net.Session, *world.PlayerInfo, string)               {}
func (emblemClanStub) JoinRequest(*net.Session, *world.PlayerInfo)                  {}
func (emblemClanStub) JoinResponse(*net.Session, *world.PlayerInfo, int32, bool)    {}
func (emblemClanStub) Leave(*net.Session, *world.PlayerInfo, string)                {}
func (emblemClanStub) BanMember(*net.Session, *world.PlayerInfo, string)            {}
func (emblemClanStub) ShowClanInfo(*net.Session, *world.PlayerInfo)                 {}
func (emblemClanStub) UpdateSettings(*net.Session, *world.PlayerInfo, byte, string) {}
func (emblemClanStub) ChangeRank(*net.Session, *world.PlayerInfo, int16, string)    {}
func (emblemClanStub) SetTitle(*net.Session, *world.PlayerInfo, string, string)     {}
func (emblemClanStub) HealMember(*net.Session, *world.PlayerInfo, int32)            {}
func (emblemClanStub) UploadEmblem(*net.Session, *world.PlayerInfo, []byte)         {}
func (emblemClanStub) DownloadEmblem(*net.Session, int32)                           {}
func (s *emblemClanStub) SetEmblemStatus(_ *net.Session, _ *world.PlayerInfo, status int) {
	s.calls++
	s.status = status
}

func TestWindowsEmblemToggleReachesTheClan(t *testing.T) {
	ws := world.NewState()
	sess := newRecallSession(t, 1)
	ws.AddPlayer(&world.PlayerInfo{
		CharID: 1, Name: "Ada", SessionID: sess.ID, Session: sess,
		Inv: world.NewInventory(),
	})
	stub := &emblemClanStub{}
	HandleWindows(sess, packet.NewReader([]byte{packet.C_OPCODE_WINDOWS, 0x2e, 1}), &Deps{
		World: ws, Clan: stub, Log: zap.NewNop(),
	})
	if stub.calls != 1 || stub.status != 1 {
		t.Fatalf("calls=%d status=%d", stub.calls, stub.status)
	}
}
