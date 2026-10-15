package main

import (
	"fmt"
	"sort"

	"github.com/l1jgo/server/internal/data"
)

// worldItemIndex 以封包可見欄位（名稱、inv_gfx、itemdesc_id、bless）辨識物品 ID。
// 伺服器封包不含 itemID；同名物品（例如 20034 歐西斯頭盔 bless=1 與 220034 bless=2）
// 只能靠 bless 區分，但未鑑定物品的 bless 一律為 3，此時無法唯一辨識，
// 必須在 holdings 以 object_id 列出候選 ID 交由 DB 核對，不能擅自合併。
type worldItemIndex struct {
	byKey map[itemKey][]itemCandidate
}

type itemKey struct {
	Name string
	Gfx  uint16
	Desc uint16
}

type itemCandidate struct {
	ID    int32
	Bless byte
}

// itemResolution 單一背包物件的辨識結果。
type itemResolution struct {
	ItemID     int32   // 唯一辨識結果；無法唯一時為最小候選 ID（與 names.lookup 一致，供彙總分組）
	Candidates []int32 // 所有符合名稱／gfx／desc 的候選（含 bless 過濾後仍多於一個者）
	Ambiguous  bool
}

func buildWorldItemIndex(table *data.ItemTable) *worldItemIndex {
	idx := &worldItemIndex{byKey: map[itemKey][]itemCandidate{}}
	for id := int32(1); id <= 300000; id++ {
		info := table.Get(id)
		if info == nil || info.Name == "" {
			continue
		}
		k := itemKey{Name: info.Name, Gfx: uint16(info.InvGfx), Desc: uint16(info.ItemDescID)}
		idx.byKey[k] = append(idx.byKey[k], itemCandidate{ID: id, Bless: byte(info.Bless)})
	}
	for k := range idx.byKey {
		list := idx.byKey[k]
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		idx.byKey[k] = list
	}
	return idx
}

// resolve 依封包欄位辨識。bless 3（未鑑定）或 >=128（封印）不能用來過濾。
func (idx *worldItemIndex) resolve(st invStack) itemResolution {
	if idx == nil {
		return itemResolution{ItemID: st.ItemID}
	}
	list := idx.byKey[itemKey{Name: st.Name, Gfx: st.InvGfx, Desc: st.DescID}]
	if len(list) == 0 {
		// gfx／desc 不符（例如名稱表已變）：退回名稱對應
		return itemResolution{ItemID: st.ItemID, Ambiguous: st.ItemID == 0}
	}
	filtered := list
	if st.Bless != 3 && st.Bless < 128 {
		filtered = nil
		for _, c := range list {
			if c.Bless == st.Bless {
				filtered = append(filtered, c)
			}
		}
		if len(filtered) == 0 {
			filtered = list
		}
	}
	res := itemResolution{ItemID: filtered[0].ID}
	for _, c := range filtered {
		res.Candidates = append(res.Candidates, c.ID)
	}
	if len(filtered) > 1 {
		res.Ambiguous = true
		// 與 names.lookup 的最小 ID 分組一致
		res.ItemID = list[0].ID
	}
	return res
}

// objectHolding 單一背包物件的完整辨識資訊（供 DB 逐物件核對）。
type objectHolding struct {
	ObjectID   int32   `json:"object_id"`
	ItemID     int32   `json:"item_id"`
	Candidates []int32 `json:"candidates,omitempty"`
	Ambiguous  bool    `json:"ambiguous,omitempty"`
	Name       string  `json:"name"`
	Gfx        uint16  `json:"gfx"`
	Desc       uint16  `json:"desc_id"`
	Bless      byte    `json:"bless"`
	Count      int32   `json:"count"`
	Equipped   bool    `json:"equipped,omitempty"`
}

func (idx *worldItemIndex) describe(c *worldClient) (objects []objectHolding, ambiguous map[string][]int32) {
	ambiguous = map[string][]int32{}
	for _, st := range c.inventorySnapshot() {
		res := idx.resolve(st)
		objects = append(objects, objectHolding{
			ObjectID: st.ObjectID, ItemID: res.ItemID, Candidates: res.Candidates, Ambiguous: res.Ambiguous,
			Name: st.Name, Gfx: st.InvGfx, Desc: st.DescID, Bless: st.Bless, Count: st.Count, Equipped: c.isEquipped(st.ObjectID),
		})
		if res.Ambiguous {
			ambiguous[fmt.Sprint(res.ItemID)] = res.Candidates
		}
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].ObjectID < objects[j].ObjectID })
	return objects, ambiguous
}
