package handler

import (
	"testing"

	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// Java 沒有 .undopoly；GM 路徑的 L1PolyMorph.undoPoly 直接呼叫沒有覺醒檢查。
// 實際 GM 路由必須走 GMUndoPoly（繞過覺醒 1384 守衛），不可走一般 UndoPoly。
func TestGMUndoPolyRoutesToGMUndoPolyForSelfAndTarget(t *testing.T) {
	for _, tc := range []struct {
		name string
		cmd  string
	}{
		{"self", ".undopoly"},
		{"target", ".undopoly Target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			poly := &capturePolymorphManager{}
			gmSess := newHandlerTestSession(t, 1)
			ws := world.NewState()
			gm := &world.PlayerInfo{CharID: 11, Name: "GM", AccessLevel: 200, SessionID: 1, Session: gmSess, TempCharGfx: world.AwakePolyID}
			target := &world.PlayerInfo{CharID: 12, Name: "Target", SessionID: 2, Session: newHandlerTestSession(t, 2), TempCharGfx: world.AwakePolyID}
			ws.AddPlayer(gm)
			ws.AddPlayer(target)
			deps := &Deps{World: ws, Polymorph: poly, Log: zap.NewNop()}

			if !HandleGMCommand(gmSess, gm, tc.cmd, deps) {
				t.Fatal("GM 指令應被路由")
			}
			if poly.gmUndoCalls != 1 || poly.undoCalls != 0 || poly.awakeUndoCalls != 0 {
				t.Fatalf(".undopoly 應只呼叫 GMUndoPoly：gm=%d undo=%d awake=%d", poly.gmUndoCalls, poly.undoCalls, poly.awakeUndoCalls)
			}
		})
	}
}

func TestGMUndoPolySkipsPlayerWithoutPolymorph(t *testing.T) {
	poly := &capturePolymorphManager{}
	gmSess := newHandlerTestSession(t, 1)
	ws := world.NewState()
	gm := &world.PlayerInfo{CharID: 11, Name: "GM", AccessLevel: 200, SessionID: 1, Session: gmSess}
	ws.AddPlayer(gm)
	HandleGMCommand(gmSess, gm, ".undopoly", &Deps{World: ws, Polymorph: poly, Log: zap.NewNop()})
	if poly.gmUndoCalls != 0 || poly.undoCalls != 0 {
		t.Fatalf("未變身不應呼叫解除：gm=%d undo=%d", poly.gmUndoCalls, poly.undoCalls)
	}
}

// .polygfx 覆蓋既有變身時同樣走 GM 路徑。
func TestGMPolyGfxRevertsExistingPolyThroughGMUndoPoly(t *testing.T) {
	poly := &capturePolymorphManager{}
	gmSess := newHandlerTestSession(t, 1)
	ws := world.NewState()
	gm := &world.PlayerInfo{CharID: 11, Name: "GM", AccessLevel: 200, SessionID: 1, Session: gmSess, TempCharGfx: world.AwakePolyID}
	ws.AddPlayer(gm)
	HandleGMCommand(gmSess, gm, ".polygfx 6400", &Deps{World: ws, Polymorph: poly, Log: zap.NewNop()})
	if poly.gmUndoCalls != 1 || poly.undoCalls != 0 {
		t.Fatalf(".polygfx 應走 GMUndoPoly：gm=%d undo=%d", poly.gmUndoCalls, poly.undoCalls)
	}
	if gm.TempCharGfx != 6400 {
		t.Fatalf("外觀應改為 6400，得 %d", gm.TempCharGfx)
	}
}
