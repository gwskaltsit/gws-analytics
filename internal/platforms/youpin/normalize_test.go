package youpin

import (
	"encoding/json"
	"testing"
)

// youpin returns prices in fen (1/100 of a yuan), time as unix ms, numbers as either string or number.
const sampleBuy = `{"data":{"orderList":[
  {"orderDetailNo":"OD1","orderNo":"O1","finishOrderTime":1700000000000,"counterParty":"seller_a",
   "productDetailList":[{"commodityHashName":"AK-47 | Redline","price":"10000","assertId":"77","abrade":"0.1234"}]}
]}}`

const sampleSell = `{"data":{"orderList":[
  {"orderDetailNo":"OD9","finishOrderTime":1700000500000,"revocableOfferDeadline":1700000600000,"counterParty":"buyer_b",
   "productDetailList":[{"commodityHashName":"M4A1-S | Hot Rod","price":10000,"assertId":"88"}]}
]}}`

func mustResp(t *testing.T, s string) HistoryResponse {
	t.Helper()
	var r HistoryResponse
	if err := json.Unmarshal([]byte(s), &r); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return r
}

func TestNormalizePurchases(t *testing.T) {
	res := NormalizePurchases(mustResp(t, sampleBuy), 0.14, "acc")
	if len(res.Purchases) != 1 {
		t.Fatalf("got %d purchases, want 1", len(res.Purchases))
	}
	p := res.Purchases[0]
	if p.ID != "YP-P-OD1:77" { // tail = orderDetailNo:assetId, prefix YP-P- (mirrors the extension)
		t.Errorf("ID = %q, want YP-P-OD1:77", p.ID)
	}
	if p.Price != 1400 { // 10000 fen × 0.14 = 1400 USD cents, no fee deducted
		t.Errorf("Price = %d, want 1400", p.Price)
	}
	if p.Source != "YP" || p.SellerName != "seller_a" || p.ItemName != "AK-47 | Redline" {
		t.Errorf("unexpected fields: %+v", p)
	}
	if p.FloatValue == nil || *p.FloatValue != 0.1234 {
		t.Errorf("FloatValue = %v, want 0.1234", p.FloatValue)
	}
	if p.CreatedAt.UTC().Year() != 2023 {
		t.Errorf("CreatedAt = %v, want 2023 (unix ms)", p.CreatedAt)
	}
}

func TestNormalizeSales(t *testing.T) {
	res := NormalizeSales(mustResp(t, sampleSell), 0.14, "acc")
	if len(res.Sales) != 1 {
		t.Fatalf("got %d sales, want 1", len(res.Sales))
	}
	s := res.Sales[0]
	if s.ID != "YP-S-OD9:88" {
		t.Errorf("ID = %q, want YP-S-OD9:88", s.ID)
	}
	if s.Price != 1386 { // 10000 × 0.99 (fee) = 9900 fen × 0.14 = 1386
		t.Errorf("Price = %d, want 1386", s.Price)
	}
	if s.BuyerName != "buyer_b" {
		t.Errorf("BuyerName = %q, want buyer_b", s.BuyerName)
	}
	// revocableOfferDeadline (1700000600000) takes priority over finishOrderTime.
	if got := s.CreatedAt.UnixMilli(); got != 1700000600000 {
		t.Errorf("CreatedAt ms = %d, want 1700000600000 (revocableOfferDeadline)", got)
	}
}

// Item price 0 → even share of payAmount across the items.
func TestPriceFallback(t *testing.T) {
	const s = `{"data":{"orderList":[
	  {"orderDetailNo":"OD2","payAmount":"20000","finishOrderTime":1700000000000,
	   "productDetailList":[
	     {"commodityHashName":"A","price":"0","assertId":"1"},
	     {"commodityHashName":"B","price":"0","assertId":"2"}]}
	]}}`
	res := NormalizePurchases(mustResp(t, s), 0.1, "acc")
	if len(res.Purchases) != 2 {
		t.Fatalf("got %d, want 2", len(res.Purchases))
	}
	// 20000 fen / 2 = 10000 fen each × 0.1 = 1000 cents
	for _, p := range res.Purchases {
		if p.Price != 1000 {
			t.Errorf("%s Price = %d, want 1000", p.ID, p.Price)
		}
	}
}
