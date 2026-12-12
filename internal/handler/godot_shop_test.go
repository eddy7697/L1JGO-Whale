package handler

import (
	"math"
	"testing"

	"github.com/l1jgo/server/internal/config"
	"github.com/l1jgo/server/internal/data"
	"github.com/l1jgo/server/internal/net/packet"
)

type shopTestCastle struct{ CastleManager }

func (shopTestCastle) GetTaxRate(int32) int32 { return 10 }

func TestGodotShopBlessPrefixAndTaxedPrice(t *testing.T) {
	dir := t.TempDir()
	items, err := data.LoadItemTable(
		writeHandlerTestYAML(t, dir, "weapon.yaml", "weapons: []"),
		writeHandlerTestYAML(t, dir, "armor.yaml", "armors: []"),
		writeHandlerTestYAML(t, dir, "etc.yaml", `items:
  - {item_id: 1, name: potion, bless: 0}
  - {item_id: 2, name: potion, bless: 1}
  - {item_id: 3, name: potion, bless: 2}
`))
	if err != nil {
		t.Fatal(err)
	}
	shops, err := data.LoadShopTableWithRates(writeHandlerTestYAML(t, dir, "shop.yaml", `shops:
  - npc_id: 70010
    items:
      - {item_id: 1, selling_price: 25, pack_count: 3, purchasing_price: 11}
      - {item_id: 2, selling_price: 25, pack_count: 1, purchasing_price: -1}
      - {item_id: 3, selling_price: 25, pack_count: 1, purchasing_price: -1}
`), 1.5, 2)
	if err != nil {
		t.Fatal(err)
	}
	shop := shops.Get(70010)
	if len(shop.PurchasingItems) != 1 || shop.PurchasingItems[0].PurchasingPrice != 7 {
		t.Fatalf("shop should assess 11 × 2 / 3 per unit: %+v", shop.PurchasingItems)
	}
	for _, enabled := range []bool{true, false} {
		sess := newHandlerTestSession(t, 1)
		deps := &Deps{Items: items, Shops: shops, Config: &config.Config{}, Castle: shopTestCastle{}}
		deps.Config.Godot.ShopBlessPrefix = enabled
		handleShopBuy(sess, 70010, 123, deps)
		packets := drainHandlerTestPackets(sess)
		if len(packets) != 1 {
			t.Fatalf("unexpected packet count %d", len(packets))
		}
		r := packet.NewReader(packets[0])
		if r.Opcode() != packet.S_OPCODE_SELL_LIST || r.ReadD() != 123 || r.ReadH() != 3 {
			t.Fatal("shop header")
		}
		want := []string{"potion (3)", "potion", "potion"}
		if enabled {
			want = []string{"$227 potion (3)", "potion", "$228 potion"}
		}
		for i, name := range want {
			if r.ReadD() != int32(i) {
				t.Fatal("order")
			}
			r.ReadH()
			// 25 × 1.5 → 37，37 + floor(37 × (15+10+2)%) → 46
			if price := r.ReadD(); price != 46 {
				t.Fatalf("unit price %d", price)
			}
			if got := r.ReadS(); got != name {
				t.Fatalf("enabled=%v name=%q want %q", enabled, got, name)
			}
			r.ReadBytes(int(r.ReadC()))
		}
		if r.ReadH() != 7 {
			t.Fatal("missing adena currency")
		}
	}
}

func TestShopTaxByNpcTemplate(t *testing.T) {
	for _, tc := range []struct{ npc, castle, price int32 }{{70008, 0, 115}, {70010, 4, 127}, {70018, 1, 127}, {70057, 7, 125}, {70093, 8, 125}} {
		tax := ShopTaxFor(shopTestCastle{}, tc.npc)
		if got, ok := tax.UnitPrice(100); !ok || got != tc.price || tax.CastleID != tc.castle {
			t.Fatalf("npc %d: %+v price=%d", tc.npc, tax, got)
		}
		if _, ok := tax.UnitPrice(math.MaxInt32); ok {
			t.Fatal("overflow")
		}
	}
}
