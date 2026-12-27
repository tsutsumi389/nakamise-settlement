// Package event は、精算のもとになる他のサービスのイベントを受ける。
package event

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	fulfillmentv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/fulfillment/v1"
	orderv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/order/v1"
	paymentv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/payment/v1"
	sellerv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/seller/v1"
	"github.com/tsutsumi389/nakamise-service-kit/event"

	"github.com/tsutsumi389/nakamise-settlement/internal/adapter/postgres"
	"github.com/tsutsumi389/nakamise-settlement/internal/adapter/postgres/sqlcgen"
	"github.com/tsutsumi389/nakamise-settlement/internal/usecase"
)

// Subscribe は、手数料率、売上、配達、取消、返金、送金の結果を受ける処理を登録する。
func Subscribe(s *event.Subscriber, store *postgres.Store) {
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *sellerv1.CommissionRateSet) error {
		return sqlcgen.New(tx).SetRate(ctx, sqlcgen.SetRateParams{ShopID: m.ShopID, EffectiveAt: e.GetEffectiveAt().AsTime(), RateBps: e.GetCommissionRateBps()})
	})
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *orderv1.OrderConfirmed) error {
		for _, so := range e.GetSellerOrders() {
			if err := sqlcgen.New(tx).ConfirmSellerOrder(ctx, sqlcgen.ConfirmSellerOrderParams{
				ID: so.GetId(), ShopID: so.GetShopId(), OrderNumber: e.GetOrderNumber(), TotalYen: so.GetTotalYen(),
				ConfirmedAt: pgtype.Timestamptz{Time: m.OccurredAt, Valid: true},
			}); err != nil {
				return err
			}
		}
		return nil
	})
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *fulfillmentv1.ShipmentDelivered) error {
		return sqlcgen.New(tx).DeliverSellerOrder(ctx, sqlcgen.DeliverSellerOrderParams{
			ID: e.GetSellerOrderId(), ShopID: m.ShopID, DeliveredAt: pgtype.Timestamptz{Time: m.OccurredAt, Valid: true},
		})
	})
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *orderv1.SellerOrderCanceled) error {
		return sqlcgen.New(tx).CancelSellerOrder(ctx, sqlcgen.CancelSellerOrderParams{ID: e.GetSellerOrderId(), ShopID: m.ShopID})
	})
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *orderv1.ReturnCompleted) error {
		// モールが負担したクーポンとポイントの分も、店舗の売上から引く。
		amount := e.GetRefundYen() + e.GetPoints() + e.GetMallDiscountYen()
		if amount == 0 { // 返品を受け入れなかった
			return nil
		}
		return sqlcgen.New(tx).AddRefund(ctx, sqlcgen.AddRefundParams{
			ReturnID: e.GetReturnId(), ShopID: m.ShopID, SellerOrderID: e.GetSellerOrderId(), AmountYen: amount, OccurredAt: m.OccurredAt,
		})
	})
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *paymentv1.PayoutSucceeded) error {
		return usecase.PayoutSucceeded(ctx, store.WithTx(tx), m.ShopID, e.GetSettlementId(), m.OccurredAt)
	})
	event.On(s, func(ctx context.Context, tx pgx.Tx, m event.Meta, e *paymentv1.PayoutFailed) error {
		return usecase.PayoutFailed(ctx, store.WithTx(tx), m.ShopID, e.GetSettlementId(), e.GetAttempt())
	})
}
