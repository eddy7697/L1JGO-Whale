package main

import (
	"fmt"
	"path/filepath"
	"slices"

	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/world"
)

type worldObjectHolding struct {
	ObjectID   int32   `json:"object_id"`
	ItemID     int32   `json:"item_id"`
	Candidates []int32 `json:"candidates"`
	Ambiguous  bool    `json:"ambiguous"`
	Name       string  `json:"name"`
	Gfx        uint16  `json:"gfx"`
	Desc       uint16  `json:"desc_id"`
	Bless      byte    `json:"bless"`
	Count      int32   `json:"count"`
	Equipped   bool    `json:"equipped"`
}
type persistedWorldObject struct {
	ItemID               int32
	Count                int32
	Bless                byte
	Identified, Equipped bool
}
type worldPacketCatalog struct {
	useGroundDesc bool
	godot         bool
	items         *data.ItemTable
	byName        map[string][]int32
}

func loadWorldPacketCatalog(root string) (*worldPacketCatalog, error) {
	items, err := data.LoadItemTable(filepath.Join(root, "data/yaml/weapon_list.yaml"), filepath.Join(root, "data/yaml/armor_list.yaml"), filepath.Join(root, "data/yaml/etcitem_list.yaml"))
	if err != nil {
		return nil, err
	}
	c := &worldPacketCatalog{items: items, byName: map[string][]int32{}}
	for id := int32(1); id <= 300000; id++ {
		if it := items.Get(id); it != nil {
			c.byName[it.Name] = append(c.byName[it.Name], id)
		}
	}
	return c, nil
}

// The legacy wire format carries no template ID. Preserve exact object IDs and
// counts, validate every candidate independently against the original catalog,
// then reconcile the name-grouped event ledger. This does not merge DB rows.
func (c *worldPacketCatalog) grouped(counts map[int32]int64) (map[int32]int64, error) {
	out := map[int32]int64{}
	for id, n := range counts {
		it := c.items.Get(id)
		if it == nil || len(c.byName[it.Name]) == 0 {
			return nil, fmt.Errorf("unknown template%d", id)
		}
		out[c.byName[it.Name][0]] += n
	}
	return out, nil
}
func (c *worldPacketCatalog) candidates(o worldObjectHolding) []int32 {
	var result []int32
	for _, id := range c.byName[o.Name] {
		it := c.items.Get(id)
		if uint16(it.InvGfx) != o.Gfx {
			continue
		}
		desc := uint16(it.ItemDescID)
		fallback := world.ItemDescID(id)
		if desc == 0 {
			desc = fallback
		}
		if desc == 0 && fallback == 0 && c.useGroundDesc {
			desc, fallback = uint16(it.GrdGfx), uint16(it.GrdGfx)
		}
		if o.Desc != desc && o.Desc != fallback {
			continue
		}
		if o.Bless != 3 && o.Bless < 128 && byte(it.Bless) != o.Bless {
			continue
		}
		result = append(result, id)
	}
	return result
}
func (c *worldPacketCatalog) verifyObjects(actor int, objects []worldObjectHolding, actual map[int32]persistedWorldObject, totals map[int32]int64) error {
	if len(objects) != len(actual) {
		return fmt.Errorf("actor%d object count%d want%d", actor, len(objects), len(actual))
	}
	seen := map[int32]bool{}
	grouped := map[int32]int64{}
	for _, o := range objects {
		d, ok := actual[o.ObjectID]
		if !ok || seen[o.ObjectID] || o.Count <= 0 || o.Count != d.Count {
			return fmt.Errorf("actor%d object%d missing/duplicate/count mismatch", actor, o.ObjectID)
		}
		seen[o.ObjectID] = true
		allowed := c.candidates(o)
		if len(allowed) == 0 || !slices.Contains(allowed, d.ItemID) {
			return fmt.Errorf("actor%d object%d template%d incompatible with wire fields", actor, o.ObjectID, d.ItemID)
		}
		if !slices.Equal(allowed, o.Candidates) || o.Ambiguous != (len(allowed) > 1) {
			return fmt.Errorf("actor%d object%d invalid candidate set got%v want%v", actor, o.ObjectID, o.Candidates, allowed)
		}
		if !slices.Contains(allowed, o.ItemID) {
			return fmt.Errorf("actor%d object%d claimed template%d outside candidates", actor, o.ObjectID, o.ItemID)
		}
		effectiveBless := d.Bless
		// Eddy S_InvList and S_AddItem write the raw blessing separately
		// from the identification status. Only Login38 masks this value.
		if !c.godot && !d.Identified && d.Bless < 128 {
			effectiveBless = 3
		}
		if o.Bless != effectiveBless {
			return fmt.Errorf("actor%d object%d bless%d want%d", actor, o.ObjectID, o.Bless, effectiveBless)
		}
		if o.Equipped != d.Equipped {
			return fmt.Errorf("actor%d object%d equipped mismatch: observed=%t persisted=%t", actor, o.ObjectID, o.Equipped, d.Equipped)
		}
		grouped[c.byName[o.Name][0]] += int64(o.Count)
	}
	return sameWorldCounts(fmt.Sprintf("actor%d wire object totals", actor), grouped, totals)
}
