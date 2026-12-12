#!/usr/bin/env python3
"""Compare the static template dump to the checkout. No DB access or SQL execution."""

import argparse
import csv
from collections import Counter, defaultdict
from decimal import Decimal
from pathlib import Path
import re

import yaml

ROOT = Path(__file__).resolve().parents[1]
# SQL allowlist -> YAML file, YAML identity, explicit aliases (SQL name first).
ITEM = "safenchant=safe_enchant min_lvl=min_level max_lvl=max_level trade=tradeable"
SPAWN = "npc_templateid=npc_id locx=x locy=y group_id=mob_group_id"
TABLES = {
    "skills": ("skill_list", "skill_id", "sysmsgID_happen=sys_msg_happen sysmsgID_stop=sys_msg_stop sysmsgID_fail=sys_msg_fail"),
    "npc": ("npc_list", "npc_id", "lvl=level tamable=tameable passispeed=passive_speed"),
    "mobskill": ("mob_skill_list", "mob_id act_no", "mobname=name TriRnd=trigger_random TriHp=trigger_hp TriCompanionHp=trigger_companion_hp TriRange=trigger_range TriCount=trigger_count"),
    "shop": ("shop_list", "npc_id item_id", "order_id=order"),
    "droplist": ("drop_list", "mob_id item_id", "enchantlvl=enchant_level"),
    "drop_item": ("drop_item", "item_id", ""),
    "polymorphs": ("polymorph_list", "poly_id", "isSkillUse=can_use_skill"),
    "weapon": ("weapon_list", "item_id", ITEM + " canbedmg=can_be_damaged"),
    "weapon_skill": ("weapon_skill", "weapon_id", ""),
    "armor": ("armor_list", "item_id", ITEM),
    "armor_set": ("armor_set_list", "id", "note=name sets=items hit_modifier=hit dmg_modifier=dmg bow_hit_modifier=bow_hit bow_dmg_modifier=bow_dmg defense_water=def_water defense_wind=def_wind defense_fire=def_fire defense_earth=def_earth"),
    "etcitem": ("etcitem_list", "item_id", ITEM),
    "mapids": ("map_list", "map_id", "locationname=name"),
    "dungeon": ("portal_list", "src_map_id src_x src_y", "new_x=dst_x new_y=dst_y new_mapid=dst_map_id new_heading=dst_heading"),
    "spawnlist": ("spawn_list", "id", SPAWN),
    "spawnlist_npc": ("spawn_list", "id", SPAWN),
    "spawnlist_door": ("door_spawn", "id", SPAWN),
    "door_gfxs": ("door_gfx", "gfxid", ""),
}
GROUPS = {"mobskill": ("mob_id", "skills"), "shop": ("npc_id", "items"), "droplist": ("mob_id", "items")}
SOURCES = {"spawnlist": "mob", "spawnlist_npc": "npc"}
NUM = re.compile(r"-?[0-9]+(?:\.[0-9]+)?")
TEXT = {"name", "note"}
TICK = chr(96)


def read_templates(path):
    """The Eddy dump uses one INSERT per line with column order from CREATE."""
    schemas, rows = {}, defaultdict(list)
    active = None
    with (path.open("rb") if isinstance(path, Path) else path) as stream:
        for lineno, line in enumerate(stream, 1):
            if line.startswith(b"CREATE TABLE `"):
                name = line.split(b"`", 2)[1].decode("ascii")
                active = name if name in TABLES else None
                if active:
                    schemas[active] = []
            elif active and line.startswith(b")"):
                active = None
            elif active and line.startswith(b"  `"):
                schemas[active].append(line.split(b"`", 2)[1].decode("ascii"))
            elif line.startswith(b"INSERT INTO `"):
                _, name, tail = line.split(b"`", 2)
                table = name.decode("ascii")
                if table not in TABLES:
                    continue
                tail = tail.strip().removesuffix(b"/*")
                if not tail.startswith(b"VALUES (") or not tail.endswith(b");"):
                    raise ValueError(f"{table} INSERT format at line {lineno}")
                values = next(csv.reader([tail[8:-2].decode("utf-8")], quotechar="'",
                                         escapechar="\\", skipinitialspace=True, strict=True))
                if len(values) != len(schemas[table]):
                    raise ValueError(f"{table} field count at line {lineno}")
                rows[table].append(dict(zip(schemas[table], values)))
    if TABLES.keys() - rows.keys():
        raise ValueError(f"missing template tables: {TABLES.keys() - rows.keys()}")
    return rows


def read_yaml(filename):
    with (ROOT / "data/yaml" / (filename + ".yaml")).open("rb") as stream:
        # Keep strings intact, e.g. an unquoted NPC name or leading zero.
        obj = yaml.load(stream, Loader=getattr(yaml, "CBaseLoader", yaml.BaseLoader))
    if isinstance(obj, list):
        return obj
    rows, = obj.values()
    return rows


def normalize(v, field):
    if field == "items":
        # Single-piece sets are still lists, even when SQL stores one number.
        parts = v if isinstance(v, list) else v.split(",")
        return ",".join(item.strip() for item in parts)
    if field in TEXT or field in {"nameid", "name_id", "family"}:
        return v
    if v.lower() in ("true", "false"):
        return int(v.lower() == "true")
    if NUM.fullmatch(v):
        return Decimal(v) if "." in v else int(v)
    return v


def short_name(key):
    return key.replace("_", "").lower()


def match(table, left, right):
    _, identity, aliases = TABLES[table]
    keys = identity.split()
    yaml_keys = set().union(*(row.keys() for row in right))
    lookup = {short_name(k): k for k in yaml_keys}
    rename = dict(kv.split("=") for kv in aliases.split())
    mapping = {}
    skipped = []
    for col in left[0]:
        target = rename.get(col, lookup.get(short_name(col)))
        if target in yaml_keys:
            mapping[col] = target
        else:
            skipped.append(col)
    if len(set(mapping.values())) != len(mapping) or set(keys) - set(mapping.values()):
        raise ValueError(f"{table} ambiguous or missing mapping")
    fields = [k for k in mapping.values() if k not in keys]
    fields.sort(key=lambda k: k in TEXT)
    width = sum(k not in TEXT for k in fields)
    defaults = {"grade": "-1", "family": "", "name": "", "note": "", "nameid": "", "name_id": ""}

    def index(rows, sql):
        groups = defaultdict(list)
        for record in rows:
            if sql:
                record = {target: record[col] for col, target in mapping.items()}
                if "tradeable" in record:
                    record["tradeable"] = str(int(record["tradeable"] == "0"))
                if "undead" in record:
                    record["undead"] = str(int(int(record["undead"]) != 0))
            key = tuple(int(record[k]) for k in keys)
            vals = tuple(normalize(record.get(k, defaults.get(k, "0")), k) for k in fields)
            groups[key].append(vals)
        return groups

    a, b = index(left, True), index(right, False)
    only_a, only_b = sorted(a.keys()-b.keys()), sorted(b.keys()-a.keys())
    different, labels, examples = 0, 0, []
    changes = Counter()
    for key in sorted(a.keys() & b.keys()):
        if Counter(a[key]) == Counter(b[key]):
            continue
        if Counter(r[:width] for r in a[key]) == Counter(r[:width] for r in b[key]):
            labels += 1
            continue
        different += 1
        if len(a[key]) != len(b[key]):
            changes["筆數"] += 1
        for i, k in enumerate(fields[:width]):
            if Counter(r[i] for r in a[key]) != Counter(r[i] for r in b[key]):
                changes[k] += 1
                if len(examples) < 1 and len(a[key]) == len(b[key]) == 1:
                    examples.append(f"{fmt(key)} {k} {a[key][0][i]} → {b[key][0][i]}")
    suffix = "、".join(f"{k} × {n}" for k, n in changes.most_common(3)) or "—"
    if only_a:
        examples.append(f"僅 Eddy {fmt(only_a[0])}")
    if only_b:
        examples.append(f"僅 Go {fmt(only_b[0])}")
    return (
        [table, "/".join(keys), len(a), len(b), len(only_a), len(only_b),
         len(a)-len(only_a)-different-labels, labels, different],
        [table, len(fields), suffix, "、".join(examples) or "—"],
        [table, "、".join(skipped) or "—"],
    )


def fmt(key):
    return "/".join(map(str, key))


def markdown(headers, rows):
    def render(row):
        return "| " + " | ".join(str(v).replace("|", "\\|") for v in row) + " |"
    return "\n".join([render(headers), render(["---"]*len(headers)), *map(render, rows)])


def migrated_header(info, java, go):
    version, count, last, checksum = info
    conflicts = sorted(k for k in java.keys() & go.keys() if java[k].keys() != go[k].keys())
    selected = [600001, 600002, 600003, 600100]
    selected += [k for k in conflicts if k not in selected][:5]

    def describe(rows, key):
        return "、".join(f"{kind}（{name}）" for kind, name in rows.get(key, {}).items()) or "無"

    sample = [[k, describe(java, k), describe(go, k)] for k in selected]
    return f"""# Eddy 套用遷移後的遊戲資料對照

在全新隔離的 MySQL {version} 容器匯入 {TICK}db/l1jtw_InnoDB.sql{TICK}，按檔名排序執行 {count} 份 SQL 遷移，最後一份為 {TICK}{last}{TICK}。只匯出下列遊戲模板表與本專案 {TICK}data/yaml{TICK} 比較。結果不含線上資料、啟動時動態變更及客戶端操作。原始匯入檔的比較另見 [靜態資料對照](EDDY_CONTENT_AUDIT.md)。

遷移檔名與內容摘要（SHA-256）為 {TICK}{checksum}{TICK}。

## 同一物品 ID 對應不同類別

對照 weapon、armor、etcitem，雙方都有且類別集合不同的 ID 共 {len(conflicts)} 個。套用道具功能前須核對既有物品及背包紀錄，避免將已持有的裝備解讀為另一種道具。下表列出指定道具及部分衝突。

{markdown(["物品 ID","Eddy","Go"],sample)}"""


def audit(path, migrated=None):
    sql = read_templates(path)
    counts, details, skipped = [], [], []
    java, go = defaultdict(dict), defaultdict(dict)
    spawns = read_yaml("spawn_list")
    for table, (filename, _, _) in TABLES.items():
        left = sql[table]
        if table in SOURCES:
            left = [r for r in left if int(r["count"]) > 0]
            right = [r for r in spawns if r["source"] == SOURCES[table]]
        else:
            right = read_yaml(filename)
        if table in GROUPS:
            key, children = GROUPS[table]
            right = [{key: parent[key], **child} for parent in right for child in parent[children]]
        if migrated and table in {"weapon", "armor", "etcitem"}:
            for rows, index in ((left, java), (right, go)):
                for row in rows:
                    index[int(row["item_id"])][table] = row["name"]
        summary, detail, omitted = match(table, left, right)
        counts.append(summary)
        details.append(detail)
        if omitted[1] != "—":
            skipped.append(omitted)
    extra = len(read_yaml("spawn_extra_list"))
    header = f"""# Eddy 靜態遊戲資料對照

比較 Eddy 的 {TICK}db/l1jtw_InnoDB.sql{TICK} 與本專案 {TICK}data/yaml{TICK}。僅解析表列模板，沒有執行 SQL 或連線資料庫。**未套用 Eddy 後續 migrations**，例如變身白名單、名稱與 NPC 位置的調整。實際部署資料、程式覆寫及客戶端顯示仍須另外驗證。"""
    rebuild = f"以 Python 3.10 以上及 PyYAML 在專案根目錄執行 {TICK}python tools/audit_eddy_content.py{TICK} 可重建本檔。可用 {TICK}--sql{TICK} 指定另一份相同格式的靜態模板匯出檔。"
    if migrated:
        header = migrated_header(migrated, java, go)
        rebuild = f"以 Python 3.10 以上、PyYAML 及本機已有的 mysql:8.0 映像執行 {TICK}python -B tools/audit_eddy_migrated.py{TICK}。工具不對外連線，不掛載主機目錄，完成後刪除測試容器。"

    return f"""{header}

## 依識別鍵統計

同一鍵有多列時保留重複次數，忽略資料列排列順序。商店仍比較順序欄位。共同鍵分為比對欄位全同、只有名稱或註記不同、其他差異三類。其他差異包含筆數、數值、文字代碼與行為旗標。兩側鍵數不能直接推算玩家可使用的功能數。

{markdown(["Eddy 表","鍵","Eddy","Go","僅 Eddy","僅 Go","全同","僅名稱或註記","其他差異"], counts)}

## 其他差異明細

欄數不含識別鍵。列出最多三個差異欄及其鍵數，欄位之間可重疊。範例依鍵排序，箭頭由 Eddy 指向 Go。

{markdown(["表","比對欄數","常見差異欄","範例"], details)}

## 範圍及換算

- 生怪只取兩張來源表中數量大於零的列，分別對應 {TICK}mob{TICK} 和 {TICK}npc{TICK}。Go 另有 {extra} 列 {TICK}spawn_extra_list.yaml{TICK}，不計入兩表。
- 欄名比對忽略大小寫及底線，其他對照見腳本的 TABLES。交易旗標按 Eddy ItemTable 換算，trade 為 0 時可交易。不死系只比對是否為不死系，沒有驗證細分類。防具 grade 缺省按 Go 載入規則取 -1，其餘缺省數值與旗標取 0。地圖只比對模板，未比對地形檔。
- 下表列出未納入比對的 Eddy 欄位。Go 特有欄位也不計分。

{markdown(["表","未比對的 Eddy 欄位"], skipped)}

{rebuild}
"""


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--sql", type=Path, default=Path("E:/L1JTW-Eddy/db/l1jtw_InnoDB.sql"))
    report = audit(parser.parse_args().sql)
    (ROOT / "docs/EDDY_CONTENT_AUDIT.md").write_text(report, encoding="utf-8", newline="\n")
