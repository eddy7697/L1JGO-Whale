package handler

import (
	"fmt"
	"strconv"

	"github.com/l1jgo/server/internal/net"
	"github.com/l1jgo/server/internal/net/packet"
	"github.com/l1jgo/server/internal/world"
	"go.uber.org/zap"
)

// Chat type constants matching Java C_Chat.
const (
	ChatNormal      = 0
	ChatShout       = 2
	ChatWorld       = 3
	ChatClan        = 4
	ChatParty       = 11
	ChatTrade       = 12
	ChatClanOfficer = 13 // Eddy 幹部頻道；封包仍以血盟 type 4 送出
	ChatPartyOnly   = 14
	ChatClanPrince  = 17 // Eddy 王族公告
	// ChatAlliance 定義在 alliance.go（= 15）
)

// HandleChatOptions decodes Eddy C_LoginToServerOK. Godot also sends
// {26,0,0} after receiving the player's first S_OwnCharPack.
func HandleChatOptions(sess *net.Session, r *packet.Reader, deps *Deps) {
	p := deps.World.GetBySession(sess.ID)
	if p == nil || r.Remaining() < 2 {
		return
	}
	option, button := r.ReadC(), r.ReadC()
	off := &p.ChatDisabled
	if option == 255 {
		// Two valid banks of combined world/whisper presets, separated by bit 5.
		switch button &^ 32 {
		case 90, 91, 94, 95:
			off.World = button&1 == 0
			off.Whisper = button&4 == 0
		}
		return
	}
	if button > 1 {
		return
	}
	switch option {
	case 0:
		off.World = button == 0
	case 2:
		off.Whisper = button == 0
	case 6:
		off.Trade = button == 0
	case 9:
		off.Clan = button == 1 // Java uses the opposite polarity for clan chat.
	case 10:
		off.Party = button == 0
	}
}

// HandleChat processes C_CHAT (opcode 40) — multi-channel chat.
func HandleChat(sess *net.Session, r *packet.Reader, deps *Deps) {
	chatType := r.ReadC()
	text := r.ReadS()

	if text == "" {
		return
	}

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}

	if player.Silenced {
		return
	}
	if IsGMChatProhibited(player, deps) {
		SendServerMessage(sess, 242)
		return
	}

	if chatType == ChatNormal && HandleGMCommand(sess, player, text, deps) {
		return
	}
	if chatType == ChatNormal && text[0] == '$' {
		chatType, text = ChatTrade, text[1:]
	}

	// Login38-only floating damage toggle. Eddy sends this text as ordinary chat.
	if !sess.Godot && chatType == ChatNormal && (text == "dmg" || text == "DMG") {
		player.AttackView = !player.AttackView
		if player.AttackView {
			SendSystemMessage(sess, "傷害數字：開啟")
		} else {
			SendSystemMessage(sess, "傷害數字：關閉")
		}
		return
	}

	deps.Log.Debug("C_Chat",
		zap.String("player", player.Name),
		zap.Uint8("type", chatType),
		zap.String("text", text),
	)

	senderID := player.CharID
	if player.IsInvisible() {
		senderID = 0
	}
	switch chatType {
	case ChatNormal:
		// Normal chat: broadcast to nearby players via S_SAY (opcode 81)
		msg := fmt.Sprintf("%s: %s", player.Name, text)
		if !IsExcluded(player, player.Name) {
			sendNormalChat(sess, senderID, msg)
		}
		nearby := deps.World.GetNearbyPlayersInShow(player.X, player.Y, player.MapID, sess.ID, player.ShowID)
		for _, other := range nearby {
			if !IsExcluded(other, player.Name) {
				sendNormalChat(other.Session, senderID, msg)
			}
		}

	case ChatShout:
		// Shout: wider range chat via S_SAY (opcode 81) type 2
		msg := fmt.Sprintf("<%s> %s", player.Name, text)
		if !IsExcluded(player, player.Name) {
			sendShoutChat(sess, senderID, msg, player.X, player.Y)
		}
		nearby := deps.World.GetNearbyPlayersInShowRange(player.X, player.Y, player.MapID, sess.ID, player.ShowID, 50)
		for _, other := range nearby {
			if !IsExcluded(other, player.Name) {
				sendShoutChat(other.Session, senderID, msg, player.X, player.Y)
			}
		}

	case ChatWorld, ChatTrade:
		gm := player.IsGM()
		name := player.Name
		if !gm {
			cfg := &deps.Config.Gameplay
			switch {
			case int(player.Level) < cfg.GlobalChatLevel:
				SendServerMessageStr(sess, 195, strconv.Itoa(cfg.GlobalChatLevel))
				return
			case !GMWorldChatEnabled(deps):
				SendServerMessage(sess, 510)
				return
			case int(player.Food) < cfg.WorldChatMinFood || int(player.Food) < cfg.WorldChatFoodCost:
				SendServerMessage(sess, 462)
				return
			}
			player.Food -= int16(max(0, cfg.WorldChatFoodCost))
			player.Dirty = true
			sendFoodUpdate(sess, player.Food)
		} else if chatType == ChatWorld {
			name = "******"
		}
		// Session.encryptFrame copies before encryption. Encode once even for a full world.
		data := buildGlobalChat(chatType, fmt.Sprintf("[%s] %s", name, text))
		deps.World.AllPlayers(func(other *world.PlayerInfo) {
			if !gm && ((chatType == ChatWorld && other.ChatDisabled.World) ||
				(chatType == ChatTrade && other.ChatDisabled.Trade) || IsExcluded(other, player.Name)) {
				return
			}
			other.Session.Send(data)
		})

	case ChatClan:
		// Clan chat: send to all online clan members
		if player.ClanID == 0 {
			return
		}
		clan := deps.World.Clans.GetClan(player.ClanID)
		if clan == nil {
			return
		}
		data := buildGlobalChat(ChatClan, fmt.Sprintf("{%s} %s", player.Name, text))
		for charID := range clan.Members {
			member := deps.World.GetByCharID(charID)
			if member != nil && !member.ChatDisabled.Clan && !IsExcluded(member, player.Name) {
				member.Session.Send(data)
			}
		}

	case ChatParty:
		// Party chat: send to all party members
		party := deps.World.Parties.GetParty(player.CharID)
		if party == nil {
			return
		}
		data := buildGlobalChat(ChatParty, fmt.Sprintf("(%s) %s", player.Name, text))
		for _, memberID := range party.Members {
			member := deps.World.GetByCharID(memberID)
			if member != nil && !member.ChatDisabled.Party && !IsExcluded(member, player.Name) {
				member.Session.Send(data)
			}
		}
	case ChatPartyOnly:
		party := deps.World.ChatParties.GetParty(player.CharID)
		if party == nil {
			return
		}
		w := packet.NewWriterWithOpcode(packet.S_OPCODE_SAY)
		w.WriteC(ChatPartyOnly)
		w.WriteD(senderID)
		w.WriteS(fmt.Sprintf("(%s) %s", player.Name, text))
		data := w.Bytes()
		for _, id := range party.Members {
			member := deps.World.GetByCharID(id)
			if member != nil && !IsExcluded(member, player.Name) {
				member.Session.Send(data)
			}
		}

	case ChatClanOfficer:
		handleClanOfficerChat(player, text, deps)
	case ChatClanPrince:
		handleClanPrinceChat(player, text, deps)

	case ChatAlliance:
		// 聯盟聊天：發送給聯盟中所有血盟的線上成員
		handleAllianceChat(sess, player, text, deps)

	default:
		deps.Log.Debug("unhandled chat type", zap.Uint8("type", chatType))
	}
}

// clanChatOfficer 對應 Eddy C_Chat.isOfficer。
func clanChatOfficer(rank int16) bool {
	switch rank {
	case world.ClanRankGuardian, world.ClanRankPrince,
		world.ClanRankLeagueVicePrince, world.ClanRankLeaguePrince, world.ClanRankLeagueGuardian:
		return true
	default:
		return false
	}
}

func clanChatPrince(rank int16) bool {
	return rank == world.ClanRankPrince || rank == world.ClanRankLeaguePrince
}

func deliverClanChannel(player *world.PlayerInfo, deps *Deps, allow func(int16) bool, packet []byte) {
	if player.ClanID == 0 || deps == nil || deps.World == nil || !allow(player.ClanRank) {
		return
	}
	clan := deps.World.Clans.GetClan(player.ClanID)
	if clan == nil {
		return
	}
	for charID := range clan.Members {
		member := deps.World.GetByCharID(charID)
		if member == nil || member.ClanID != player.ClanID || IsExcluded(member, player.Name) {
			continue
		}
		if !allow(member.ClanRank) {
			continue
		}
		member.Session.Send(packet)
	}
}

// handleClanOfficerChat 對應 Eddy C_Chat type 13。
// S_ChatPacket 把這個頻道寫成血盟 type 4，文字是 {{名字}}。
func handleClanOfficerChat(player *world.PlayerInfo, text string, deps *Deps) {
	msg := fmt.Sprintf("{{%s}} %s", player.Name, text)
	deliverClanChannel(player, deps, clanChatOfficer, buildGlobalChat(ChatClan, msg))
}

// handleClanPrinceChat 對應 Eddy C_Chat type 17。只有君主與聯盟君主可發，全盟可收。
func handleClanPrinceChat(player *world.PlayerInfo, text string, deps *Deps) {
	if !clanChatPrince(player.ClanRank) {
		return
	}
	msg := fmt.Sprintf("{%s}%s", player.Name, text)
	deliverClanChannel(player, deps, func(int16) bool { return true }, buildGlobalChat(ChatClanPrince, msg))
}

// HandleSay processes C_SAY (opcode 136).
// Java maps both C_SAY(136) and C_CHAT(40) to the same handler (C_Chat).
// Packet format is identical: [chatType:1byte][text:string].
func HandleSay(sess *net.Session, r *packet.Reader, deps *Deps) {
	// Same format as C_CHAT — read chatType first, then text
	HandleChat(sess, r, deps)
}

// HandleWhisper processes C_TELL (opcode 184) — private whisper.
func HandleWhisper(sess *net.Session, r *packet.Reader, deps *Deps) {
	targetName := r.ReadS()
	text := r.ReadS()

	if targetName == "" || text == "" {
		return
	}

	player := deps.World.GetBySession(sess.ID)
	if player == nil {
		return
	}
	if IsGMChatProhibited(player, deps) {
		SendServerMessage(sess, 242)
		return
	}

	if minLevel := deps.Config.Gameplay.WhisperChatLevel; int(player.Level) < minLevel {
		SendServerMessageStr(sess, 404, strconv.Itoa(minLevel))
		return
	}
	target := deps.World.GetByName(targetName)
	if target == nil {
		SendServerMessageStr(sess, 73, targetName)
		return
	}
	if target == player {
		return
	}

	// Exclude check: target has blocked sender
	if IsExcluded(target, player.Name) {
		SendServerMessageStr(sess, 117, target.Name) // "%0 斷絕你的密語。"
		return
	}

	if target.ChatDisabled.Whisper {
		SendServerMessageStr(sess, 205, target.Name)
		return
	}
	// Send to receiver: S_TELL (opcode 73)
	sendWhisperReceive(target.Session, player.Name, text)

	// Send confirmation to sender: S_MESSAGE (opcode 243) type 9
	outMsg := fmt.Sprintf("-> (%s) %s", targetName, text)
	sendGlobalChat(sess, 9, outMsg)
}

// --- Chat packet builders ---

// sendNormalChat sends S_SAY (opcode 81) type 0 — normal chat.
func sendNormalChat(sess *net.Session, senderID int32, msg string) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_SAY)
	w.WriteC(ChatNormal)
	w.WriteD(senderID)
	w.WriteS(msg)
	sess.Send(w.Bytes())
}

// SendNormalChat 發送 S_ServerMessage(String) 相同格式的 normal chat 文字。
func SendNormalChat(sess *net.Session, senderID int32, msg string) {
	sendNormalChat(sess, senderID, msg)
}

// sendShoutChat sends S_SAY (opcode 81) type 2 — shout.
func sendShoutChat(sess *net.Session, senderID int32, msg string, x, y int32) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_SAY)
	w.WriteC(ChatShout)
	w.WriteD(senderID)
	w.WriteS(msg)
	w.WriteH(uint16(x))
	w.WriteH(uint16(y))
	sess.Send(w.Bytes())
}

// sendGlobalChat sends S_MESSAGE (opcode 243) — global/clan/trade/whisper-confirm.
func sendGlobalChat(sess *net.Session, chatType byte, msg string) {
	sess.Send(buildGlobalChat(chatType, msg))
}

func buildGlobalChat(chatType byte, msg string) []byte {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_MESSAGE)
	w.WriteC(chatType)
	w.WriteS(msg)
	return w.Bytes()
}

// SendGlobalChat 匯出 sendGlobalChat — 供 system 套件發送全域聊天訊息。
func SendGlobalChat(sess *net.Session, chatType byte, msg string) {
	sendGlobalChat(sess, chatType, msg)
}

// sendWhisperReceive sends S_TELL (opcode 73) — incoming whisper.
func sendWhisperReceive(sess *net.Session, senderName, text string) {
	w := packet.NewWriterWithOpcode(packet.S_OPCODE_TELL)
	w.WriteS(senderName)
	w.WriteS(text)
	sess.Send(w.Bytes())
}
