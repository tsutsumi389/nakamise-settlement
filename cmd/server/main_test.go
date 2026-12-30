package main

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"
	"uuid"

	"connectrpc.com/connect"
	"github.com/jackc/pgx/v5"
	fulfillmentv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/fulfillment/v1"
	orderv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/order/v1"
	paymentv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/payment/v1"
	sellerv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/seller/v1"
	settlementv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/settlement/v1"
	"github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/settlement/v1/settlementv1connect"
	"github.com/tsutsumi389/nakamise-service-kit/app"
	"github.com/tsutsumi389/nakamise-service-kit/authn"
	"github.com/tsutsumi389/nakamise-service-kit/event"
	"github.com/tsutsumi389/nakamise-service-kit/postgres"
	"github.com/tsutsumi389/nakamise-service-kit/testkit"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/tsutsumi389/nakamise-settlement/db"
	settlepg "github.com/tsutsumi389/nakamise-settlement/internal/adapter/postgres"
	"github.com/tsutsumi389/nakamise-settlement/internal/usecase"
)

const window = 14 * 24 * time.Hour

type env struct {
	t     *testing.T
	app   *app.App
	url   string
	shop  settlementv1connect.SettlementServiceClient // 店舗 a の持ち主
	staff settlementv1connect.SettlementServiceClient // 経理の担当
	sent  int
}

func start(t *testing.T) *env {
	e := &env{t: t}
	e.app, e.url = testkit.Serve(t, db.Migrations(), func(a *app.App) error {
		return setup(a, window, &settlementv1.Operator{Name: "見本モール", RegistrationNumber: "T1234567890123"})
	})
	e.shop = e.as(authn.Principal{Subject: "seller-a", Kind: authn.KindSeller, ShopIDs: []string{"a"}})
	e.staff = e.as(authn.Principal{Subject: "staff", Kind: authn.KindStaff, Roles: []string{"accountant"}})
	return e
}

func (e *env) as(p authn.Principal) settlementv1connect.SettlementServiceClient {
	return settlementv1connect.NewSettlementServiceClient(http.DefaultClient, e.url, testkit.As(p))
}

// publish は、他のサービスのイベントを、起きた時刻を指定して届ける。
func (e *env) publish(shop string, at time.Time, m proto.Message) {
	e.t.Helper()
	e.sent++
	if err := postgres.InTx(e.t.Context(), e.app.DB, func(tx pgx.Tx) error {
		return event.NewOutbox("other").Add(e.t.Context(), tx, shop, at, m)
	}); err != nil {
		e.t.Fatal(err)
	}
}

// settle は、届けたイベントがすべて処理されるのを待つ。
func (e *env) settle() {
	e.t.Helper()
	testkit.Eventually(e.t, "イベントの処理", func() bool { return e.count(`SELECT count(*) FROM kit.inbox`) == e.sent })
}

func (e *env) count(q string, args ...any) (n int) {
	e.t.Helper()
	if err := e.app.DB.QueryRow(e.t.Context(), q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) rate(shop string, at time.Time, bps int32) {
	e.publish(shop, at, &sellerv1.CommissionRateSet{CommissionRateBps: bps, EffectiveAt: timestamppb.New(at)})
}

func newID() string { return uuid.NewV7().String() }

// buy は店舗 a と b の注文を成立させ、a の店舗別注文のIDを返す。
func (e *env) buy(at time.Time, yen int64) string {
	id := newID()
	e.publish("", at, &orderv1.OrderConfirmed{OrderId: newID(), OrderNumber: "N-1", SellerOrders: []*orderv1.SellerOrder{
		{Id: id, ShopId: "a", TotalYen: yen}, {Id: newID(), ShopId: "b", TotalYen: 1},
	}})
	return id
}

func (e *env) deliver(id string, at time.Time) {
	e.publish("a", at, &fulfillmentv1.ShipmentDelivered{SellerOrderId: id})
}

func (e *env) closeNow() int32 {
	e.t.Helper()
	r, err := e.staff.CloseSettlements(e.t.Context(), connect.NewRequest(&settlementv1.CloseSettlementsRequest{}))
	if err != nil {
		e.t.Fatal(err)
	}
	return r.Msg.GetClosed()
}

func (e *env) list() []*settlementv1.Settlement {
	e.t.Helper()
	r, err := e.shop.ListSettlements(e.t.Context(), connect.NewRequest(&settlementv1.ListSettlementsRequest{ShopId: "a"}))
	if err != nil {
		e.t.Fatal(err)
	}
	return r.Msg.GetSettlements()
}

func (e *env) balance(waiting, ready, unpaid int64) {
	e.t.Helper()
	r, err := e.shop.GetBalance(e.t.Context(), connect.NewRequest(&settlementv1.GetBalanceRequest{ShopId: "a"}))
	if err != nil {
		e.t.Fatal(err)
	}
	if b := r.Msg; b.GetWaitingYen() != waiting || b.GetReadyYen() != ready || b.GetUnpaidYen() != unpaid {
		e.t.Fatalf("got %v, want %d %d %d", b, waiting, ready, unpaid)
	}
}

func (e *env) approve(id string) (*settlementv1.Settlement, error) {
	r, err := e.staff.ApproveSettlement(e.t.Context(), connect.NewRequest(&settlementv1.ApproveSettlementRequest{ShopId: "a", SettlementId: id}))
	if err != nil {
		return nil, err
	}
	return r.Msg.GetSettlement(), nil
}

func (e *env) requests() int {
	return e.count(`SELECT count(*) FROM kit.outbox WHERE subject LIKE '%PayoutRequested'`)
}

func wantCode(t *testing.T, what string, err error, want connect.Code) {
	t.Helper()
	if err == nil || connect.CodeOf(err) != want {
		t.Fatalf("%s: got %v, want %v", what, err, want)
	}
}

const (
	closed  = settlementv1.SettlementStatus_SETTLEMENT_STATUS_CLOSED
	paying  = settlementv1.SettlementStatus_SETTLEMENT_STATUS_PAYING
	paid    = settlementv1.SettlementStatus_SETTLEMENT_STATUS_PAID
	failed  = settlementv1.SettlementStatus_SETTLEMENT_STATUS_FAILED
	carried = settlementv1.SettlementStatus_SETTLEMENT_STATUS_CARRIED_OVER
)

// 注文したときの手数料率で締め、認めた額を1回だけ送金する。締めた後の返金は次回に引く。
func TestSettleAndPay(t *testing.T) {
	e := start(t)
	ctx, now := t.Context(), time.Now()
	ago := func(days int) time.Time { return now.Add(-time.Duration(days) * 24 * time.Hour) }
	e.rate("a", ago(60), 1000)
	e.rate("b", ago(60), 1000)
	first := e.buy(ago(40), 10000)
	e.rate("a", ago(35), 2000)
	second := e.buy(ago(30), 5000)
	e.deliver(first, ago(20))
	e.deliver(second, ago(3)) // 返品を受け付けている
	canceled := e.buy(ago(30), 700)
	e.publish("a", ago(29), &orderv1.SellerOrderCanceled{SellerOrderId: canceled, RefundYen: 700})
	e.settle()
	e.balance(4000, 9000, 0)

	if n := e.closeNow(); n != 1 {
		t.Fatalf("締めた店舗が %d 件です", n)
	}
	if n := e.closeNow(); n != 0 {
		t.Fatalf("同じ分をもう一度締めました: %d", n)
	}
	s := e.list()[0]
	if s.GetStatus() != closed || s.GetSalesYen() != 10000 || s.GetCommissionYen() != 1000 || s.GetCommissionTaxYen() != 90 || s.GetPayoutYen() != 9000 {
		t.Fatalf("got %v", s)
	}
	e.balance(4000, 0, 9000)
	detail, err := e.shop.GetSettlement(ctx, connect.NewRequest(&settlementv1.GetSettlementRequest{ShopId: "a", SettlementId: s.GetId()}))
	if err != nil || len(detail.Msg.GetLines()) != 1 || detail.Msg.GetLines()[0].GetSellerOrderId() != first || detail.Msg.GetOperator().GetName() != "見本モール" {
		t.Fatalf("got %v %v", detail, err)
	}

	var wg sync.WaitGroup
	for range 4 { // 同時に認めても、送金の依頼は1回
		wg.Go(func() { _, _ = e.approve(s.GetId()) })
	}
	wg.Wait()
	if got, err := e.approve(s.GetId()); err != nil || got.GetStatus() != paying || e.requests() != 1 {
		t.Fatalf("got %v %v", got, err)
	}
	e.publish("a", time.Now(), &paymentv1.PayoutFailed{SettlementId: s.GetId(), Attempt: 1})
	testkit.Eventually(t, "断られた送金", func() bool { return e.list()[0].GetStatus() == failed })
	for range 2 {
		if _, err := e.staff.RetryPayout(ctx, connect.NewRequest(&settlementv1.RetryPayoutRequest{ShopId: "a", SettlementId: s.GetId()})); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.requests(); n != 2 {
		t.Fatalf("送金の依頼が %d 回です", n)
	}
	e.publish("a", time.Now(), &paymentv1.PayoutSucceeded{SettlementId: s.GetId(), Attempt: 2})
	testkit.Eventually(t, "支払い", func() bool { return e.list()[0].GetStatus() == paid && e.list()[0].GetPaidAt() != nil })
	e.balance(4000, 0, 0)

	// 締めた後に返金した。手数料は、注文したときの率で戻す。
	for range 2 {
		e.publish("a", time.Now(), &orderv1.ReturnCompleted{ReturnId: "0198f000-0000-7000-8000-000000000001", SellerOrderId: first, RefundYen: 10000})
	}
	e.publish("a", time.Now(), &orderv1.ReturnCompleted{ReturnId: newID(), SellerOrderId: first}) // 受け入れなかった返品
	e.settle()
	e.balance(4000, -9000, 0)
	if e.closeNow() != 1 {
		t.Fatal("返金を締められません")
	}
	s = e.list()[0]
	if s.GetStatus() != carried || s.GetPayoutYen() != 0 || s.GetCarriedOutYen() != -9000 || s.GetCommissionYen() != -1000 {
		t.Fatalf("got %v", s)
	}
	_, err = e.approve(s.GetId())
	wantCode(t, "支払う額のない締め", err, connect.CodeFailedPrecondition)

	// 次の売上から、繰り越した分を引く。
	third := e.buy(ago(30), 20000)
	e.deliver(third, ago(15))
	e.settle()
	e.closeNow()
	if s = e.list()[0]; s.GetStatus() != closed || s.GetCarriedInYen() != -9000 || s.GetPayoutYen() != 7000 {
		t.Fatalf("got %v", s)
	}
	if n := e.count(`SELECT count(*) FROM kit.outbox WHERE subject LIKE '%SettlementClosed'`); n != 3 {
		t.Fatalf("締めの知らせが %d 件です", n)
	}
}

// どの順番で届いても、同じ額になる。
func TestEventsOutOfOrder(t *testing.T) {
	e := start(t)
	at := time.Now().Add(-30 * 24 * time.Hour)
	confirm := func(id string, yen int64) proto.Message {
		return &orderv1.OrderConfirmed{OrderNumber: "N", SellerOrders: []*orderv1.SellerOrder{{Id: id, ShopId: "a", TotalYen: yen}}}
	}
	sold, canceled := newID(), newID()
	e.publish("a", at, &orderv1.ReturnCompleted{ReturnId: newID(), SellerOrderId: sold, RefundYen: 150, Points: 100, MallDiscountYen: 50})
	e.deliver(sold, at)
	e.publish("a", at, &orderv1.SellerOrderCanceled{SellerOrderId: canceled})
	e.settle()
	if n := e.closeNow(); n != 0 {
		t.Fatalf("注文が届く前に締めました: %d", n)
	}
	e.publish("", at, confirm(sold, 1000))
	e.publish("", at, confirm(canceled, 500))
	e.settle()
	_, err := e.staff.CloseSettlements(t.Context(), connect.NewRequest(&settlementv1.CloseSettlementsRequest{}))
	wantCode(t, "手数料率が届く前", err, connect.CodeFailedPrecondition)
	e.rate("a", at.Add(-time.Hour), 1000)
	e.settle()
	e.closeNow()
	if s := e.list(); len(s) != 1 || s[0].GetSalesYen() != 1000 || s[0].GetRefundYen() != 300 || s[0].GetPayoutYen() != 630 {
		t.Fatalf("got %v", s)
	}
}

// 毎月の締めは、その月の区切りまでの分だけを、1回だけ締める。
func TestMonthlyClose(t *testing.T) {
	e := start(t)
	cutoff := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	e.rate("a", cutoff.Add(-90*24*time.Hour), 0)
	for i, delivered := range []time.Time{cutoff.Add(-window), cutoff.Add(-window + time.Second)} {
		id := e.buy(cutoff.Add(-60*24*time.Hour), int64(100+i))
		e.deliver(id, delivered)
		if i == 0 {
			e.publish("a", cutoff.Add(-time.Second), &orderv1.ReturnCompleted{ReturnId: newID(), SellerOrderId: id, RefundYen: 10})
			e.publish("a", cutoff, &orderv1.ReturnCompleted{ReturnId: newID(), SellerOrderId: id, RefundYen: 20})
		}
	}
	e.settle()
	u := usecase.Close{Store: settlepg.NewStore(e.app.DB, event.NewOutbox("settlement")), ReturnWindow: window, Log: e.app.Log}
	var total sync.Map
	var wg sync.WaitGroup
	for i := range 4 { // 複数台で同時に動いても1回
		wg.Go(func() {
			n, _ := u.At(context.Background(), cutoff)
			total.Store(i, n)
		})
	}
	wg.Wait()
	sum := 0
	total.Range(func(_, n any) bool { sum += n.(int); return true })
	if s := e.list(); sum != 1 || len(s) != 1 || s[0].GetSalesYen() != 100 || s[0].GetRefundYen() != 10 {
		t.Fatalf("got %d %v", sum, s)
	}
}

func TestAccess(t *testing.T) {
	e := start(t)
	ctx := t.Context()
	at := time.Now().Add(-30 * 24 * time.Hour)
	e.rate("a", at, 1000)
	for range 3 {
		e.deliver(e.buy(at, 1000), at)
		e.settle()
		e.closeNow()
	}
	id := e.list()[0].GetId()
	other := e.as(authn.Principal{Subject: "b", Kind: authn.KindSeller, ShopIDs: []string{"b"}})
	support := e.as(authn.Principal{Subject: "s", Kind: authn.KindStaff, Roles: []string{"shop_reviewer"}})

	_, err := other.GetSettlement(ctx, connect.NewRequest(&settlementv1.GetSettlementRequest{ShopId: "a", SettlementId: id}))
	wantCode(t, "他の店舗の明細", err, connect.CodePermissionDenied)
	_, err = other.GetSettlement(ctx, connect.NewRequest(&settlementv1.GetSettlementRequest{ShopId: "b", SettlementId: id}))
	wantCode(t, "店舗を偽った明細", err, connect.CodeNotFound)
	_, err = other.GetBalance(ctx, connect.NewRequest(&settlementv1.GetBalanceRequest{ShopId: "a"}))
	wantCode(t, "他の店舗の残高", err, connect.CodePermissionDenied)
	_, err = e.shop.ListSettlements(ctx, connect.NewRequest(&settlementv1.ListSettlementsRequest{}))
	wantCode(t, "店舗がすべての締めを見る", err, connect.CodePermissionDenied)
	// 店舗の売上と手数料は、お金を扱わない運営にも、他のサービスにも見せない。
	for name, c := range map[string]settlementv1connect.SettlementServiceClient{"役割のない運営": support, "他のサービス": e.as(authn.Principal{Subject: "search", Kind: authn.KindService})} {
		_, err = c.ListSettlements(ctx, connect.NewRequest(&settlementv1.ListSettlementsRequest{}))
		wantCode(t, name+"の一覧", err, connect.CodePermissionDenied)
		_, err = c.GetSettlement(ctx, connect.NewRequest(&settlementv1.GetSettlementRequest{ShopId: "a", SettlementId: id}))
		wantCode(t, name+"の明細", err, connect.CodePermissionDenied)
		_, err = c.GetBalance(ctx, connect.NewRequest(&settlementv1.GetBalanceRequest{ShopId: "a"}))
		wantCode(t, name+"の残高", err, connect.CodePermissionDenied)
	}
	for name, c := range map[string]settlementv1connect.SettlementServiceClient{"店舗": e.shop, "役割のない運営": support} {
		_, err = c.CloseSettlements(ctx, connect.NewRequest(&settlementv1.CloseSettlementsRequest{}))
		wantCode(t, name+"の締め", err, connect.CodePermissionDenied)
		_, err = c.ApproveSettlement(ctx, connect.NewRequest(&settlementv1.ApproveSettlementRequest{ShopId: "a", SettlementId: id}))
		wantCode(t, name+"の承認", err, connect.CodePermissionDenied)
		_, err = c.RetryPayout(ctx, connect.NewRequest(&settlementv1.RetryPayoutRequest{ShopId: "a", SettlementId: id}))
		wantCode(t, name+"のやり直し", err, connect.CodePermissionDenied)
	}

	var got []string
	token := ""
	for {
		r, err := e.staff.ListSettlements(ctx, connect.NewRequest(&settlementv1.ListSettlementsRequest{Status: closed, PageSize: 2, PageToken: token}))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range r.Msg.GetSettlements() {
			got = append(got, s.GetId())
		}
		if token = r.Msg.GetNextPageToken(); token == "" {
			break
		}
	}
	if len(got) != 3 || got[0] != id || !slices.IsSortedFunc(got, func(a, b string) int { return -compare(a, b) }) {
		t.Fatalf("got %v", got)
	}
}

func compare(a, b string) int {
	if a < b {
		return -1
	}
	return 1
}
