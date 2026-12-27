package domain

import (
	"errors"
	"testing"
	"time"
)

const window = 14 * 24 * time.Hour

var now = time.Date(2027, 1, 1, 0, 0, 0, 0, jst)

func order(id string, total int64, rate int32, delivered time.Duration, refunds ...int64) Order {
	o := Order{ID: id, Total: total, RateBps: rate, ConfirmedAt: now.Add(-40 * 24 * time.Hour), DeliveredAt: now.Add(-delivered)}
	for _, n := range refunds {
		o.Refunds = append(o.Refunds, Refund{ReturnID: "r", Amount: n})
	}
	return o
}

func settled(o Order, refunded int64) Order {
	o.Settled, o.Refunded = true, refunded
	return o
}

func TestClose(t *testing.T) {
	for name, c := range map[string]struct {
		carried int64
		orders  []Order
		want    Settlement // Status が空なら、締めるものがない
	}{
		"売上だけ": {0, []Order{order("a", 3999, 1000, window)},
			Settlement{Status: StatusClosed, Sales: 3999, Commission: 399, CommissionTax: 36, Payout: 3600}},
		"返品の期間の途中":  {0, []Order{order("a", 3999, 1000, window-time.Second)}, Settlement{}},
		"配達の前":      {0, []Order{{ID: "a", Total: 100}}, Settlement{}},
		"対象のない繰り越し": {-500, nil, Settlement{}},
		"一部を返した": {0, []Order{order("a", 3999, 1000, window, 1000, 999)},
			Settlement{Status: StatusClosed, Sales: 3999, Refund: 1999, Commission: 200, CommissionTax: 18, Payout: 1800}},
		"全部を返した": {0, []Order{order("a", 3999, 1234, window, 1000, 2999)},
			Settlement{Status: StatusCarriedOver, Sales: 3999, Refund: 3999}},
		"締めた後の返金は繰り越す": {-100, []Order{settled(order("a", 3999, 1000, window, 2999), 1000)},
			Settlement{Status: StatusCarriedOver, Refund: 2999, Commission: -299, CommissionTax: -27, CarriedIn: -100, CarriedOut: -2800}},
		"繰り越しを引く": {-2800, []Order{order("a", 10000, 1000, window)},
			Settlement{Status: StatusClosed, Sales: 10000, Commission: 1000, CommissionTax: 90, CarriedIn: -2800, Payout: 6200}},
	} {
		got, err := Close("s", "a", now, window, c.carried, c.orders)
		if err != nil {
			t.Fatal(name, err)
		}
		if got == nil {
			if c.want.Status != "" {
				t.Errorf("%s: 締められませんでした", name)
			}
			continue
		}
		var amount, commission int64
		for _, l := range got.Lines {
			amount += l.Amount
			commission += l.Commission
		}
		if amount != got.Sales-got.Refund || commission != got.Commission {
			t.Errorf("%s: 明細の合計が合いません: %+v", name, got)
		}
		want := c.want
		want.ID, want.ShopID, want.CutoffAt = "s", "a", now
		got.Lines = nil
		if want.Lines = nil; !equal(*got, want) {
			t.Errorf("%s:\n got %+v\nwant %+v", name, *got, want)
		}
	}
	if _, err := Close("s", "a", now, window, 0, []Order{order("a", 1, UnknownRate, window)}); !errors.Is(err, ErrRateUnknown) {
		t.Errorf("手数料率が分からないのに締めました: %v", err)
	}
}

func equal(a, b Settlement) bool {
	a.Lines, b.Lines = nil, nil
	return a.ID == b.ID && a.ShopID == b.ShopID && a.Status == b.Status && a.CutoffAt.Equal(b.CutoffAt) && a.Sales == b.Sales && a.Refund == b.Refund &&
		a.Commission == b.Commission && a.CommissionTax == b.CommissionTax && a.CarriedIn == b.CarriedIn && a.Payout == b.Payout && a.CarriedOut == b.CarriedOut
}

func TestBalance(t *testing.T) {
	b, err := NewBalance(now, window, -100, 700, []Order{
		order("a", 1000, 1000, window), order("b", 2000, 1000, time.Hour, 500), settled(order("c", 1000, 1000, window, 1000), 0),
	})
	if err != nil || b != (Balance{Waiting: 1350, Ready: -100, Unpaid: 700}) {
		t.Fatalf("got %+v %v", b, err)
	}
}

func TestPayoutProgress(t *testing.T) {
	s := &Settlement{Status: StatusClosed}
	if _, err := s.Retry(); !errors.Is(err, ErrPayoutNotAsked) {
		t.Fatalf("got %v", err)
	}
	for _, want := range []bool{true, false} {
		if changed, err := s.Approve(); changed != want || err != nil || s.Attempt != 1 {
			t.Fatalf("got %v %v %+v", changed, err, s)
		}
	}
	s.PayoutFailed(1)
	if changed, err := s.Retry(); !changed || err != nil || s.Attempt != 2 || s.Status != StatusPaying {
		t.Fatalf("got %v %v %+v", changed, err, s)
	}
	if s.PayoutFailed(1); s.Status != StatusPaying {
		t.Fatal("前の回の知らせで失敗になりました")
	}
	s.PayoutSucceeded(now)
	if s.PayoutFailed(2); s.Status != StatusPaid {
		t.Fatal("支払った後に失敗になりました")
	}
	if _, err := s.Retry(); !errors.Is(err, ErrNotFailed) {
		t.Fatalf("got %v", err)
	}
	if _, err := (&Settlement{Status: StatusCarriedOver}).Approve(); !errors.Is(err, ErrNothingToPay) {
		t.Fatalf("got %v", err)
	}
}

func TestMonthlyCutoff(t *testing.T) {
	for at, want := range map[string]string{
		"2027-01-31T15:59:59Z": "2027-01-01T00:00:00+09:00", // 日本時間の2月1日 0:59
		"2027-01-31T16:00:00Z": "2027-02-01T00:00:00+09:00",
		"2027-01-15T00:00:00Z": "2027-01-01T00:00:00+09:00",
	} {
		n, _ := time.Parse(time.RFC3339, at)
		if got := MonthlyCutoff(n).Format(time.RFC3339); got != want {
			t.Errorf("%s: got %s, want %s", at, got, want)
		}
	}
}
