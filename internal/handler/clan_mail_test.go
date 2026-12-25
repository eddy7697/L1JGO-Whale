package handler

import (
	"bytes"
	"testing"

	l1net "github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

type recordingMail struct {
	opened    []int16
	readID    int32
	readType  int16
	clanName  string
	clanText  []byte
	clanCalls int
}

func (m *recordingMail) OpenMailbox(_ *l1net.Session, _ *world.PlayerInfo, mailType int16) {
	m.opened = append(m.opened, mailType)
}

func (m *recordingMail) ReadMail(_ *l1net.Session, _ *world.PlayerInfo, mailID int32, mailType int16) {
	m.readID = mailID
	m.readType = mailType
}

func (m *recordingMail) SendMail(*l1net.Session, *world.PlayerInfo, string, []byte) {}

func (m *recordingMail) SendClanMail(_ *l1net.Session, _ *world.PlayerInfo, clanName string, rawText []byte) {
	m.clanCalls++
	m.clanName = clanName
	m.clanText = append([]byte(nil), rawText...)
}

func (m *recordingMail) DeleteMail(*l1net.Session, *world.PlayerInfo, int32, byte) {}

func (m *recordingMail) MoveToStorage(*l1net.Session, *world.PlayerInfo, int32, byte) {}

func (m *recordingMail) BulkDelete(*l1net.Session, *world.PlayerInfo, byte, []int32) {}

func TestHandleMailOpensAndReadsClanMail(t *testing.T) {
	ws := world.NewState()
	sess := newRecallSession(t, 1)
	ws.AddPlayer(&world.PlayerInfo{
		CharID: 1, Name: "Ada", SessionID: sess.ID, Session: sess,
		Inv: world.NewInventory(),
	})
	rec := &recordingMail{}
	deps := &Deps{World: ws, Mail: rec, Log: zap.NewNop()}

	HandleMail(sess, packet.NewReader([]byte{packet.C_OPCODE_MAIL, 0x00}), deps)
	HandleMail(sess, packet.NewReader([]byte{packet.C_OPCODE_MAIL, 0x01}), deps)
	read := []byte{packet.C_OPCODE_MAIL, 0x11, 42, 0, 0, 0}
	HandleMail(sess, packet.NewReader(read), deps)

	if len(rec.opened) != 2 || rec.opened[0] != MailTypeNormal || rec.opened[1] != MailTypeClan {
		t.Fatalf("opened = %v", rec.opened)
	}
	if rec.readID != 42 || rec.readType != MailTypeClan {
		t.Fatalf("read id=%d type=%d", rec.readID, rec.readType)
	}
}

func TestHandleMailSendClanMailParsesTheClanName(t *testing.T) {
	ws := world.NewState()
	sess := newRecallSession(t, 1)
	ws.AddPlayer(&world.PlayerInfo{
		CharID: 1, Name: "Ada", SessionID: sess.ID, Session: sess,
		Inv: world.NewInventory(),
	})
	rec := &recordingMail{}
	deps := &Deps{World: ws, Mail: rec, Log: zap.NewNop()}

	body := []byte{packet.C_OPCODE_MAIL, 0x21, 0, 0}
	body = append(body, "Wolves"...)
	body = append(body, 0)
	text := []byte("hi\x00\x00yo\x00\x00")
	body = append(body, text...)
	HandleMail(sess, packet.NewReader(body), deps)

	if rec.clanCalls != 1 || rec.clanName != "Wolves" || !bytes.Equal(rec.clanText, text) {
		t.Fatalf("calls=%d name=%q text=%q", rec.clanCalls, rec.clanName, rec.clanText)
	}
}
