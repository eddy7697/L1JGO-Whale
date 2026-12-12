"""Compare checked-out Eddy dispatch, Godot codecs and Go registration. Python 3.11+.

No connections or credentials. Only allowlisted scalar gameplay values can
enter the report. Numeric matches are not evidence of wire compatibility.
"""
import argparse
import re
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def read(p):
    return p.read_text(encoding="utf-8-sig")


def code(p):
    return re.sub(r"/\*.*?\*/|//[^\n]*", "", read(p), flags=re.S)


def index_constants(src, pattern):
    return {name: int(n) for name, n in re.findall(pattern, src)}


def packets(eddy, godot):
    java = eddy / "src/l1j/server/server"
    proto = godot / "cpp/libs/l1_proto380/include/l1/proto380"
    enum = code(proto / "opcodes.hpp")
    codecs = code(proto / "messages.hpp")
    constants = index_constants(code(java / "Opcodes.java"), r"int\s+(C_OPCODE_\w+)\s*=\s*(\d+)")
    cases = code(java / "PacketHandler.java")
    dispatch = {}
    for group, body in re.findall(r"((?:case\s+C_OPCODE_\w+:\s*)+)(.*?)break;", cases, re.S):
        handler = re.search(r"new\s+(C_\w+)\(", body)
        for key in re.findall(r"case\s+(C_OPCODE_\w+):", group):
            if constants[key] <= 255:
                dispatch[constants[key]] = handler[1] if handler else "無動作"
    if len(dispatch) < 75:
        raise ValueError("Check PacketHandler.java layout")
    go = index_constants(code(ROOT / "internal/net/packet/opcodes.go"),
                         r"(C_OPCODE_\w+)\s+byte\s*=\s*(\d+)")
    registrations = code(ROOT / "internal/handler/context.go")
    registered = {}
    for key, body in re.findall(r"reg\.Register\(packet\.(C_OPCODE_\w+),(.*?)\n\s*\},\s*\)", registrations, re.S):
        f = re.search(r"\b(Handle\w+|sendGameTime)\(", body)
        if go[key] in registered:
            raise ValueError(f"Duplicate registration {key}")
        registered[go[key]] = f[1] if f else key
    if len(registered) != registrations.count("reg.Register("):
        raise ValueError("Unparsed registry entry")
    lines = ["# Godot 封包入口對照", "",
             "依 Eddy 的 PacketHandler、Godot 的 messages.hpp 與 Go 的 context.go 比對。"
             "只計一個位元組可達的編號。編號相同仍可能有格式、子動作、狀態限制或玩法差異。", ""]
    # Evidence is per scenario, not per type. Keep unknown sub-actions visible.
    checks = {
        14: "雙端版本握手進入選角", 119: "雙端測試帳號登入", 137: "雙端進入地圖 4",
        6: "雙端收到 500 ms 冷卻，10 ms 技能可再送",
        26: "Go 有頻道開關測試，未比對所有預設組合",
        33: "雙端送出離隊，未核對解散後狀態", 34: "交談距離與例外須對照",
        84: "Go 七職測試，未跑雙端建角 UI",
        121: "雙端組隊接受與拒絕，聯盟 223 尚未處理",
        125: "進階變身選單命令有差異", 136: "雙端一般和組隊聊天，聯合血盟頻道有差異",
        161: "商店與倉庫有 Go 測試，未跑雙端交易",
        164: "四個物品 ID 類別衝突", 184: "雙端收到繁中密語",
        206: "指定角色查詢回覆有差異", 230: "雙端組隊邀請",
        240: "雙端重登保留排序，落盤時機不同",
        241: "雙端不同，無血盟查詢僅 Eddy 回傳 11",
    }
    for typ in ("C", "S"):
        part = re.search(r"enum class " + typ + r"\s*:[^{]+\{(.*?)\};", enum, re.S)[1]
        ids = index_constants(part, r"(\w+)\s*=\s*(\d+)")
        used = set(re.findall(r"kOpcode\s*=\s*op\(" + typ + r"::(\w+)\)", codecs))
        # Slash commands share templated encoders, e.g. CTrade = CBareCommand<C::Trade>.
        used.update(re.findall(r"using\s+\w+\s*=\s*\w+<" + typ + r"::(\w+)>\s*;", codecs))
        names = {ids[name]: name for name in sorted(used)}
        if len(names) < 25:
            raise ValueError("Check Godot message definitions")
        if typ == "C":
            both = sorted(names.keys() & dispatch.keys())
            absent = sorted(dispatch.keys() - registered.keys())
            lines.extend([
                "## 客戶端送往伺服器", "",
                f"Eddy 有 {len(dispatch)} 個分派編號。Go 未註冊的編號共 {len(absent)} 個"
                f"（{', '.join(map(str,absent)) or '無'}）。Godot 宣告且 Eddy 有分派的編號共 {len(both)} 個，"
                f"其中 {len(set(both) - registered.keys())} 個未在 Go 註冊。", "",
                "實測條件和版本見 [Godot 驗收紀錄](EDDY_GODOT.md)。未雙端驗證代表尚無本輪兩端相同劇本的結果。", "",
                "| 編號 | Godot 訊息宣告 | Eddy 分派 | Go 入口 | 本輪檢查範圍 |",
                "|---:|---|---|---|---|",
            ])
            for n in sorted(names.keys() | dispatch.keys()):
                evidence = checks.get(n, "未雙端驗證") if n in names else "—"
                lines.append(f"| {n} | {names.get(n,'—')} | {dispatch.get(n,'—')} | {registered.get(n,'**未註冊**')} | {evidence} |")
        else:
            s_ids = index_constants(code(ROOT / "internal/net/packet/opcodes.go"),
                                    r"(S_OPCODE_\w+)\s+byte\s*=\s*(\d+)")
            missing = sorted(names.keys() - set(s_ids.values()))
            lines.extend(["", "## 伺服器回覆", "",
                          f"Godot 宣告 {len(names)} 個 S 編號。以下列出 Go 常數表找不到同值者。"
                          "直接寫入數字或另處定義的封包仍須檢查發送點，不能據此判定功能缺少。", "",
                          *[f"- {n} {names[n]}" for n in missing]])
    return lines


def properties(path):
    result = {}
    for line in read(path).splitlines():
        m = re.match(r"^\s*(\w+)\s*=\s*(.*?)\s*$", line)
        if m:
            result[m[1]] = m[2]
    return result


def settings(eddy, profile):
    config = code(eddy / "src/l1j/server/Config.java")
    names = {"rate": "rates", "alt": "altsettings", "char": "charsettings",
             "fight": "fights", "record": "record", "server": "server"}
    keys = {}
    for group in names:
        keys[group] = properties(eddy / ("config/" + names[group] + ".properties"))
    env = {}
    # Do not report arbitrary env values. Do not load .env into this process.
    if (eddy / ".env").is_file():
        env = properties(eddy / ".env")
    base = tomllib.loads(read(ROOT/"config/server.toml"))
    toml = tomllib.loads(read(profile))
    supported = set(re.findall(r'"(\w+)":\s*(?:number|rate|flag|duration)\(', code(ROOT / "internal/config/eddy.go")))
    supported.update(f"Lv{i}Exp" for i in range(50, 100))
    supported.update(name+"Max"+unit for name in ("Prince","Knight","Elf","Wizard","Darkelf","DragonKnight","Illusionist")
                     for unit in ("HP","MP"))
    rows = ["# Eddy 參數對照", "",
            "讀取 Config.java 的環境變數映射及六份 properties。只列出遊戲參數的數字、布林或時長。"
            "本機 .env 優先於 properties，未查詢執行中 JVM。Go 兩欄依序為 server.toml 和 " + profile.name + " 的明列值，"
            "強化欄已換算為百分數。讀入鍵名不代表遊戲行為相同。", "",
            "| 參數 | properties | 含本機 .env | Go 預設範本 | Godot 比對範本 |",
            "|---|---:|---:|---:|---:|"]
    java_env = {key: var for var, key in re.findall(r'getEnvOrProperty\w*\(\s*\w+Settings,\s*"(L1J_\w+)",\s*"(\w+)"',config)}
    comparison = {
        "RateXp":"rates.exp_rate", "RateLawful":"rates.lawful_rate", "RateKarma":"rates.karma_rate",
        "RateDropAdena":"rates.gold_rate", "RateDropItems":"rates.drop_rate", "RateWeightLimit":"gameplay.rate_weight_limit",
        "RateShopSellingPrice":"rates.shop_selling_price", "RateShopPurchasingPrice":"rates.shop_purchasing_price",
        "EnchantChanceWeapon":"enchant.weapon_chance", "EnchantChanceArmor":"enchant.armor_chance",
        "AttrEnchantChance":"enchant.attr_chance", "GlobalChatLevel":"gameplay.global_chat_level",
        "WhisperChatLevel":"gameplay.whisper_chat_level", "AutoLoot":"gameplay.auto_loot",
        "LootingRange":"gameplay.looting_range", "ElixirStatCap":"gameplay.elixir_stat_cap",
        "ElixirMaxUses":"gameplay.elixir_max_uses", "ChangeTitleByOneself":"character.change_title_by_oneself",
        "DefaultCharacterSlot":"character.default_slots", "MaxPersonalWarehouseItem":"gameplay.max_personal_warehouse_item",
        "GodotBuffIconPacket":"godot.buff_icon_packet","GodotSkillDelayPacket":"godot.skill_delay_packet",
        "GodotItemDescNoGfxFallback":"godot.item_desc_no_gfx_fallback","GodotShopBlessPrefix":"godot.shop_bless_prefix",
        "MaximumOnlineUsers":"server.max_online_users", "AutoCreateAccounts":"character.auto_create_accounts",
        "DeleteCharacterAfter7Days":"character.delete_7_days", "HouseTaxInterval":"gameplay.house_tax_interval_days",
        "WarTime":"gameplay.war_time", "WarInterval":"gameplay.war_interval",
        "NonPvP":"gameplay.non_pvp", "NoviceProtectionIsActive":"gameplay.novice_protection_is_active",
        "MaxHpMpValue":"gameplay.max_hp_mp_value", "EnableHpMp32bit":"gameplay.enable_hp_mp_32bit",
        "MaxPersonalInventoryItem":"gameplay.max_personal_inventory_item",
        "MaxClanWarehouseItem":"gameplay.max_clan_warehouse_item", "MaxPT":"gameplay.max_pt",
        "MaxChatPT":"gameplay.max_chat_pt", "MaxClanMember":"gameplay.max_clan_member",
    }

    def scalar(value):
        v = str(value).lower()
        return v if re.fullmatch(r"(?:true|false|-?\d+(?:\.\d+)?[dhms]?)",v) else "—"

    for k, path in comparison.items():
        cfg = next((v[k] for v in keys.values() if k in v), "")
        value = env.get(java_env.get(k)) or cfg
        section, field = path.split(".")
        original = base.get(section,{}).get(field)
        if section=="enchant" and original is not None:
            original *= 100
        go = toml.get(section,{}).get(field)
        if section=="enchant" and go is not None:
            go = go*100
        rows.append(f"| {k} | {scalar(cfg)} | {scalar(value)} | {scalar(original)} | {scalar(go)} |")
    for k in keys["char"]:
        match = re.fullmatch(r"(Prince|Knight|Elf|Wizard|Darkelf|DragonKnight|Illusionist)Max(HP|MP)", k)
        if match:
            index = ("Prince","Knight","Elf","Wizard","Darkelf","DragonKnight","Illusionist").index(match[1])
            section, field = "character", "max_" + match[2].lower()
        elif re.fullmatch(r"Lv[5-9][0-9]Exp", k):
            section, field, index = "rates", "high_level_exp_divisors", int(k[2:4]) - 50
        else:
            continue
        cfg = keys["char"][k]
        value = env.get(java_env.get(k)) or cfg
        def item(profile):
            array = profile.get(section, {}).get(field, [])
            return scalar(array[index]) if index < len(array) else "—"
        rows.append(f"| {k} | {scalar(cfg)} | {scalar(value)} | {item(base)} | {item(toml)} |")
    rows.extend(["", "## 設定轉接範圍", "",
                 "按六份檔案中的有效賦值鍵名盤點。未轉接的鍵可能有其他 Go 設定、固定值、與 Java 執行環境相關，"
                 "或尚未實作。這裡不把鍵數當成完成率。未列 log.properties 與資料庫連線池 XML。", "",
                 "| 設定檔 | 鍵數 | 可由轉接器讀入 | 未轉接鍵名 |", "|---|---:|---:|---|"])
    for group, values in keys.items():
        missing = sorted(values.keys()-supported)
        rows.append(f"| {names[group]} | {len(values)} | {len(values)-len(missing)} | {'、'.join(missing) or '—'} |")
    return rows


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--eddy", type=Path, required=True)
    parser.add_argument("--godot", type=Path, required=True)
    parser.add_argument("--profile", type=Path, default=ROOT/"config/server.godot.toml")
    parser.add_argument("--output", type=Path, default=ROOT/"docs")
    args = parser.parse_args()
    reports = {"EDDY_PACKET_AUDIT":packets(args.eddy,args.godot),
               "EDDY_SETTING_AUDIT":settings(args.eddy,args.profile)}
    args.output.mkdir(exist_ok=True,parents=True)
    for name,lines in reports.items():
        (args.output/(name+".md")).write_text("\n".join(lines)+"\n",encoding="utf-8",newline="\n")


if __name__ == "__main__":
    main()
