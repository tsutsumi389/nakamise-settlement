// Package domain は、手数料と支払額の決まりを持つ。
package domain

import "time"

// UnknownRate は、手数料率のイベントがまだ届いていないことを表す。
const UnknownRate = -1

// Order は、売上か返金をまだ締めていない店舗別注文。
type Order struct {
	ID          string
	Number      string
	Total       int64 // 送料を含む
	RateBps     int32 // 注文が成立したときの手数料率
	ConfirmedAt time.Time
	DeliveredAt time.Time // 配達が済んでいなければゼロ値
	Settled     bool      // 売上は締めてある
	Refunded    int64     // 締めてある返金の合計
	Refunds     []Refund  // まだ締めていない返金。古い順
}

// Refund は、返品による返金。
type Refund struct {
	ReturnID string
	Amount   int64
	At       time.Time
}

// LineKind は、明細の種類。
type LineKind string

const (
	LineSale   LineKind = "sale"
	LineRefund LineKind = "refund"
)

// Line は、支払明細の1行。返金では Amount と Commission が負の数になる。
type Line struct {
	Kind          LineKind
	SellerOrderID string
	ReturnID      string // 売上では空
	OrderNumber   string
	Amount        int64
	Commission    int64
	RateBps       int32
	At            time.Time
}

// ready は、cutoff で締めてよいかを返す。返品を受け付ける期間が過ぎるまでは締めない。
// 売上を締めた後の返金は、すぐ次の締めに入れる。
func (o Order) ready(cutoff time.Time, returnWindow time.Duration) bool {
	return o.Settled || (!o.DeliveredAt.IsZero() && !o.DeliveredAt.Add(returnWindow).After(cutoff))
}

// commission は、税込みの売上に対する税込みの手数料。1円に満たない分は切り捨てる。
func (o Order) commission(sales int64) int64 { return sales * int64(o.RateBps) / 10000 }

// lines は、まだ締めていない売上と返金を明細にする。
// 返金では、残った売上から計算し直した手数料との差を戻す。何回に分けて返しても、全部返せば手数料は残らない。
func (o Order) lines() []Line {
	var res []Line
	if !o.Settled {
		res = append(res, Line{Kind: LineSale, SellerOrderID: o.ID, OrderNumber: o.Number, Amount: o.Total, Commission: o.commission(o.Total), RateBps: o.RateBps, At: o.ConfirmedAt})
	}
	left := o.Total - o.Refunded
	for _, r := range o.Refunds {
		before := o.commission(left)
		left -= r.Amount
		res = append(res, Line{
			Kind: LineRefund, SellerOrderID: o.ID, ReturnID: r.ReturnID, OrderNumber: o.Number,
			Amount: -r.Amount, Commission: o.commission(left) - before, RateBps: o.RateBps, At: r.At,
		})
	}
	return res
}
