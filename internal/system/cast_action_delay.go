package system

import (
	"time"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/handler"
	"github.com/l1jgo/server/internal/world"
)

// Eddy CastActionDelay.FALLBACK_MS: 30 ticks × 1000/24.
const castActionFallbackMs = 1250

// castActionScale multiplies a base action length by the current haste rates.
// Brave 4 (move-only) and 6 (attack-only) do not change spell actions.
// The caller remaps brave 6 to 1 before scaling a bow attack.
func castActionScale(baseMs, moveSpeed, braveSpeed int, thirdSpeed bool) int {
	ms := int64(baseMs)
	if ms < 0 {
		ms = 0
	}
	switch moveSpeed {
	case 1:
		ms = ms * 3 / 4
	case 2:
		ms = ms * 4 / 3
	}
	switch braveSpeed {
	case 1:
		ms = ms * 3 / 4
	case 3:
		ms = ms * 7 / 8
	case 5:
		ms = ms * 3 / 8
	}
	if thirdSpeed {
		ms = ms * 7 / 8
	}
	return int(ms)
}

// castPlayedAction matches the motion the client actually plays.
// Shadow polymorphs replace a directional cast with a buff cast or a weapon swing.
func castPlayedAction(gfx, act, attackAct int) int {
	if act != data.ActSkillAttack {
		return act
	}
	switch gfx {
	case 5727, 5730:
		return data.ActSkillBuff
	case 5733, 5736, 4013:
		return attackAct
	default:
		return act
	}
}

func castActionLockMs(reuseDelay, actionMs int) int {
	if reuseDelay > actionMs {
		return reuseDelay
	}
	return actionMs
}

func playerAppearanceGfx(player *world.PlayerInfo) int {
	if player == nil {
		return 0
	}
	if player.TempCharGfx > 0 {
		return int(player.TempCharGfx)
	}
	return int(player.ClassID)
}

func castActionBaseMs(spr *data.SprTable, gfx, classGfx, act int) int {
	if spr != nil {
		if ms := spr.GetActionMs(gfx, act); ms > 0 {
			return ms
		}
		if ms := spr.GetActionMs(classGfx, act); ms > 0 {
			return ms
		}
	}
	return castActionFallbackMs
}

// castActionMilliseconds is Eddy CastActionDelay.actionMs.
func castActionMilliseconds(player *world.PlayerInfo, spr *data.SprTable, actID int) int {
	if player == nil {
		return castActionFallbackMs
	}
	gfx := playerAppearanceGfx(player)
	attackAct := int(player.CurrentWeapon) + 1
	actID = castPlayedAction(gfx, actID, attackAct)
	base := castActionBaseMs(spr, gfx, int(player.ClassID), actID)
	brave := int(player.BraveSpeed)
	if actID == data.ActBowAttack && brave == 6 {
		brave = 1
	}
	return castActionScale(base, int(player.MoveSpeed), brave, player.HasBuff(handler.SkillStatusThirdSpeed))
}

// castActionSent reports whether this player cast plays a caster motion.
// Skills that only play an effect, or that have no cast graphic, stay on reuseDelay.
func castActionSent(skill *data.SkillInfo) bool {
	if skill == nil || skill.CastGfx == 0 {
		return false
	}
	switch skill.SkillID {
	case 5, 36, 69, 87, 131, 203:
		return false
	default:
		return true
	}
}

func (s *SkillSystem) spellActionDelayEnabled() bool {
	return s != nil && s.deps != nil && s.deps.Config != nil && s.deps.Config.Gameplay.SpellActionDelay
}

func skillCastLockMs(player *world.PlayerInfo, skill *data.SkillInfo, spr *data.SprTable, enabled bool) int {
	if skill == nil {
		return 0
	}
	delay := skill.ReuseDelay
	if enabled && castActionSent(skill) {
		act := skill.ActionID
		delay = castActionLockMs(delay, castActionMilliseconds(player, spr, act))
	}
	if delay < 0 {
		return 0
	}
	return delay
}

// lockNormalAttackAfterTripleArrow blocks client attacks for three bow swings.
// Spell casts and movement are left to their own timers.
func lockNormalAttackAfterTripleArrow(player *world.PlayerInfo, spr *data.SprTable, now time.Time) {
	if player == nil {
		return
	}
	interval := castActionMilliseconds(player, spr, data.ActBowAttack)
	player.NormalAttackUntil = now.Add(time.Duration(3*interval) * time.Millisecond)
}
