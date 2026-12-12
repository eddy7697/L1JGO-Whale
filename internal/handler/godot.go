package handler

import (
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
)

// Eddy's ServerBasePacket.getBytes pads to four bytes. Login38 uses
// Writer.Bytes' eight-byte padding. Call only for packets using getBytes.
func sendAlignedPacket(sess *net.Session, w *packet.Writer) {
	if !sess.Godot {
		sess.Send(w.Bytes())
		return
	}
	for w.Len()%4 != 0 {
		w.WriteC(0)
	}
	sess.Send(w.RawBytes())
}

// Eddy L1Item.getInvDescId. Catalyst IDs have protocol significance even
// when the same material has a nonzero description in the item table.
func inventoryDescription(id int32, info *data.ItemInfo, noFallback bool) uint16 {
	if material := world.ItemDescID(id); material != 0 {
		return material
	}
	if info == nil {
		return 0
	}
	if info.ItemDescID > 0 {
		return uint16(info.ItemDescID)
	}
	if noFallback {
		return 0
	}
	return uint16(info.GrdGfx)
}

// SendGodotBuffIcon mirrors Eddy L1BuffUtil.gfxBuffIconOf. Duration is a
// signed short on the client, and zero explicitly clears the effect.
func SendGodotBuffIcon(sess *net.Session, skillID int32, seconds int, deps *Deps) {
	if sess == nil || deps == nil || deps.Config == nil || !deps.Config.Godot.BuffIconPacket {
		return
	}
	var gfx int32
	switch skillID {
	case 103:
		gfx = 9218
	case 98, 102, 104, 105, 106, 107, 111:
		if deps.Skills != nil {
			if skill := deps.Skills.Get(skillID); skill != nil {
				gfx = skill.CastGfx
			}
		}
	}
	if gfx <= 0 {
		return
	}
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(0x9a)
	w.WriteH(uint16(max(0, min(seconds, 32767))))
	w.WriteD(gfx)
	sess.Send(w.Bytes())
}

func SendGodotSkillDelay(sess *net.Session, skillID int32, delayMS int) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_EVENT)
	w.WriteC(243)
	w.WriteH(uint16(skillID))
	w.WriteD(int32(delayMS))
	sess.Send(w.Bytes())
}
