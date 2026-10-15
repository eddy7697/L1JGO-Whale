package handler

import (
	"testing"

	"github.com/l1jgo/server/internal/persist"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// 舊版 185/190/195 為可保存的 yiwei timed buff；新版覺醒為永久記憶體狀態（Java 不持久化）。
// 升級後 DB 殘留列不得還原，否則會套回舊 AC/抗性、被 AwakeSkillID() 誤判為覺醒卻無 6894 變身與 MP 消耗。
func TestRestoreBuffRowsSkipsLegacyAwakeRows(t *testing.T) {
	p := &world.PlayerInfo{CharID: 1, AC: -10, MR: 20, FireRes: 0, Str: 18}
	rows := []persist.BuffRow{
		{CharID: 1, SkillID: 185, RemainingTime: 300, DeltaAC: -3},
		{CharID: 1, SkillID: 190, RemainingTime: 300, DeltaMR: 0, DeltaFireRes: 0},
		{CharID: 1, SkillID: 195, RemainingTime: 300, DeltaStr: 0},
		{CharID: 1, SkillID: 109, RemainingTime: 120, DeltaStr: 5}, // 一般 buff 仍應還原
	}
	restoreBuffRows(p, rows, &Deps{Log: zap.NewNop()})

	if p.AwakeSkillID() != 0 || p.HasBuff(185) || p.HasBuff(190) || p.HasBuff(195) {
		t.Fatalf("舊版覺醒列不應還原為覺醒狀態，得 awake=%d", p.AwakeSkillID())
	}
	if p.AC != -10 {
		t.Fatalf("舊版 185 列的 AC 差值不應套用，得 %d", p.AC)
	}
	if !p.HasBuff(109) {
		t.Fatal("一般 buff 應照常還原")
	}
}
