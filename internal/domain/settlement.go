package domain

import (
	"errors"
	"time"
)

var (
	ErrRateUnknown    = errors.New("手数料率がまだ届いていない注文があります。少し待ってから、もう一度試してください")
	ErrNotFound       = errors.New("支払明細が見つかりません")
	ErrNothingToPay   = errors.New("この締めには、支払う額がありません")
	ErrPayoutNotAsked = errors.New("先に支払いを認めてください")
	ErrNotFailed      = errors.New("送金を断られた支払いだけを、やり直せます")
)

// Status は締めの状態。
type Status string

const (
	StatusClosed      Status = "closed"
	StatusPaying      Status = "paying"
	StatusPaid        Status = "paid"
	StatusFailed      Status = "failed"
	StatusCarriedOver Status = "carried_over"
)

// commissionTaxRate は、手数料にかかる消費税の率。1万分の1単位。
const commissionTaxRate = 1000

// Settlement は、1店舗の1回の締め。
type Settlement struct {
	ID            string
	ShopID        string
	Status        Status
	CutoffAt      time.Time
	Sales         int64
	Refund        int64 // 正の数
	Commission    int64 // 税込み
	CommissionTax int64 // Commission に含まれる消費税
	CarriedIn     int64 // 0 か負の数
	Payout        int64
	CarriedOut    int64 // 0 か負の数
	Attempt       int32 // 送金を頼んだ回数
	PaidAt        time.Time
	Lines         []Line
}

// Close は、cutoff までに対象になった分を締める。対象がなければ nil を返す。
// 支払額が負になるときは支払わず、次回に繰り越す。
func Close(id, shopID string, cutoff time.Time, returnWindow time.Duration, carried int64, orders []Order) (*Settlement, error) {
	s := &Settlement{ID: id, ShopID: shopID, CutoffAt: cutoff, CarriedIn: carried}
	for _, o := range orders {
		if !o.ready(cutoff, returnWindow) {
			continue
		}
		if o.RateBps == UnknownRate {
			return nil, ErrRateUnknown
		}
		s.Lines = append(s.Lines, o.lines()...)
	}
	if len(s.Lines) == 0 {
		return nil, nil
	}
	for _, l := range s.Lines {
		if l.Kind == LineSale {
			s.Sales += l.Amount
		} else {
			s.Refund -= l.Amount
		}
		s.Commission += l.Commission
	}
	s.CommissionTax = s.Commission * commissionTaxRate / (10000 + commissionTaxRate)
	s.Status = StatusClosed
	if s.Payout = s.Sales - s.Refund - s.Commission + carried; s.Payout <= 0 {
		s.Status, s.Payout, s.CarriedOut = StatusCarriedOver, 0, s.Payout
	}
	return s, nil
}

// Approve は支払いを認める。認めてあれば changed は false。
func (s *Settlement) Approve() (changed bool, err error) {
	switch s.Status {
	case StatusClosed:
		s.Status, s.Attempt = StatusPaying, 1
		return true, nil
	case StatusCarriedOver:
		return false, ErrNothingToPay
	}
	return false, nil
}

// Retry は、断られた送金をもう一度頼む。頼んだ後なら changed は false。
func (s *Settlement) Retry() (changed bool, err error) {
	switch s.Status {
	case StatusFailed:
		s.Status = StatusPaying
		s.Attempt++
		return true, nil
	case StatusPaying:
		return false, nil
	case StatusClosed:
		return false, ErrPayoutNotAsked
	}
	return false, ErrNotFailed
}

// PayoutSucceeded は、送金が済んだことを写す。
func (s *Settlement) PayoutSucceeded(at time.Time) {
	s.Status, s.PaidAt = StatusPaid, at
}

// PayoutFailed は、attempt 回目の送金が断られたことを写す。やり直した後に届いた、前の回の知らせは無視する。
func (s *Settlement) PayoutFailed(attempt int32) {
	if s.Status == StatusPaying && s.Attempt == attempt {
		s.Status = StatusFailed
	}
}

// Balance は、まだ支払っていない額。どれも手数料を引いた後。
type Balance struct {
	Waiting int64 // 配達か、返品を受け付ける期間の終わりを待っている
	Ready   int64 // 次に締めると対象になる。繰り越しを含み、負の数にもなる
	Unpaid  int64 // 締めたが、支払っていない
}

// NewBalance は now の時点の額を計算する。
func NewBalance(now time.Time, returnWindow time.Duration, carried, unpaid int64, orders []Order) (Balance, error) {
	b := Balance{Ready: carried, Unpaid: unpaid}
	for _, o := range orders {
		if o.RateBps == UnknownRate {
			return b, ErrRateUnknown
		}
		to := &b.Waiting
		if o.ready(now, returnWindow) {
			to = &b.Ready
		}
		for _, l := range o.lines() {
			*to += l.Amount - l.Commission
		}
	}
	return b, nil
}

var jst = time.FixedZone("JST", 9*60*60)

// closeDelay は、月が替わってから締めるまで待つ長さ。月末のイベントが届くのを待つ。
const closeDelay = time.Hour

// MonthlyCutoff は、now までに締めておくべき、最も新しい月の区切り（日本時間の1日0時）を返す。
func MonthlyCutoff(now time.Time) time.Time {
	t := now.Add(-closeDelay).In(jst)
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, jst)
}
