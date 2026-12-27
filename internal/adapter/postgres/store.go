// Package postgres は売上と締めを PostgreSQL に保存する。
package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	settlementv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/settlement/v1"
	"github.com/tsutsumi389/nakamise-service-kit/audit"
	"github.com/tsutsumi389/nakamise-service-kit/event"
	kitpg "github.com/tsutsumi389/nakamise-service-kit/postgres"

	"github.com/tsutsumi389/nakamise-settlement/internal/adapter/postgres/sqlcgen"
	"github.com/tsutsumi389/nakamise-settlement/internal/domain"
	"github.com/tsutsumi389/nakamise-settlement/internal/usecase"
)

// Store は usecase.Store の実装。
type Store struct {
	pool   *pgxpool.Pool
	outbox *event.Outbox
}

func NewStore(pool *pgxpool.Pool, outbox *event.Outbox) *Store {
	return &Store{pool: pool, outbox: outbox}
}

func (s *Store) InTx(ctx context.Context, fn func(usecase.Tx) error) error {
	return kitpg.InTx(ctx, s.pool, func(tx pgx.Tx) error { return fn(s.WithTx(tx)) })
}

// WithTx は、すでに始まっているトランザクションの中で使う usecase.Tx を返す。
func (s *Store) WithTx(tx pgx.Tx) usecase.Tx {
	return &txStore{tx: tx, q: sqlcgen.New(tx), outbox: s.outbox}
}

func (s *Store) ShopsToClose(ctx context.Context, cutoff time.Time, returnWindow time.Duration) ([]string, error) {
	return sqlcgen.New(s.pool).ListShopsToClose(ctx, sqlcgen.ListShopsToCloseParams{DeliveredBy: nullable(cutoff.Add(-returnWindow)), Cutoff: cutoff})
}

func (s *Store) Open(ctx context.Context, shopID string, cutoff time.Time) (o usecase.Open, err error) {
	// 注文と返金を同じ時点で読む。
	err = pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		q := sqlcgen.New(tx)
		if o.Carried, err = q.GetCarried(ctx, shopID); err != nil {
			return err
		}
		o.Orders, err = openOrders(ctx, q, shopID, cutoff)
		return err
	})
	return o, err
}

func (s *Store) Unpaid(ctx context.Context, shopID string) (int64, error) {
	return sqlcgen.New(s.pool).SumUnpaid(ctx, shopID)
}

func (s *Store) GetSettlement(ctx context.Context, shopID, id string) (*domain.Settlement, error) {
	q := sqlcgen.New(s.pool)
	res, err := settlement(q.GetSettlement(ctx, sqlcgen.GetSettlementParams{ShopID: shopID, ID: id}))
	if err != nil {
		return nil, err
	}
	rows, err := q.ListLines(ctx, sqlcgen.ListLinesParams{ShopID: shopID, SettlementID: id})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		res.Lines = append(res.Lines, domain.Line{
			Kind: domain.LineKind(r.Kind), SellerOrderID: r.SellerOrderID, ReturnID: r.ReturnID, OrderNumber: r.OrderNumber,
			Amount: r.AmountYen, Commission: r.CommissionYen, RateBps: r.RateBps, At: r.OccurredAt,
		})
	}
	return res, nil
}

func (s *Store) ListSettlements(ctx context.Context, f usecase.Filter) ([]*domain.Settlement, error) {
	rows, err := sqlcgen.New(s.pool).ListSettlements(ctx, sqlcgen.ListSettlementsParams{ShopID: f.ShopID, Status: string(f.Status), Before: f.Before, MaxRows: int32(f.Limit)})
	if err != nil {
		return nil, err
	}
	res := make([]*domain.Settlement, len(rows))
	for i, r := range rows {
		res[i], _ = settlement(r, nil)
	}
	return res, nil
}

type txStore struct {
	tx     pgx.Tx
	q      *sqlcgen.Queries
	outbox *event.Outbox
}

func (t *txStore) LockOpen(ctx context.Context, shopID string, cutoff time.Time) (o usecase.Open, err error) {
	if err := t.q.AddShop(ctx, shopID); err != nil {
		return o, err
	}
	if o.Carried, err = t.q.LockShop(ctx, shopID); err != nil {
		return o, err
	}
	o.Orders, err = openOrders(ctx, t.q, shopID, cutoff)
	return o, err
}

func (t *txStore) AddSettlement(ctx context.Context, s *domain.Settlement) error {
	if err := t.q.InsertSettlement(ctx, sqlcgen.InsertSettlementParams{
		ID: s.ID, ShopID: s.ShopID, Status: string(s.Status), CutoffAt: s.CutoffAt, SalesYen: s.Sales, RefundYen: s.Refund,
		CommissionYen: s.Commission, CommissionTaxYen: s.CommissionTax, CarriedInYen: s.CarriedIn, PayoutYen: s.Payout, CarriedOutYen: s.CarriedOut,
	}); err != nil {
		return err
	}
	lines := make([]sqlcgen.InsertLinesParams, len(s.Lines))
	var orders, returns []string
	for i, l := range s.Lines {
		lines[i] = sqlcgen.InsertLinesParams{
			SettlementID: s.ID, Position: int32(i), ShopID: s.ShopID, Kind: string(l.Kind), SellerOrderID: l.SellerOrderID, ReturnID: l.ReturnID,
			OrderNumber: l.OrderNumber, AmountYen: l.Amount, CommissionYen: l.Commission, RateBps: l.RateBps, OccurredAt: l.At,
		}
		if l.Kind == domain.LineSale {
			orders = append(orders, l.SellerOrderID)
		} else {
			returns = append(returns, l.ReturnID)
		}
	}
	if _, err := t.q.InsertLines(ctx, lines); err != nil {
		return err
	}
	if err := t.q.SettleOrders(ctx, sqlcgen.SettleOrdersParams{ShopID: s.ShopID, Ids: orders}); err != nil {
		return err
	}
	if err := t.q.SettleRefunds(ctx, sqlcgen.SettleRefundsParams{ShopID: s.ShopID, Ids: returns}); err != nil {
		return err
	}
	return t.q.SetCarried(ctx, sqlcgen.SetCarriedParams{ShopID: s.ShopID, CarriedYen: s.CarriedOut})
}

func (t *txStore) LockSettlement(ctx context.Context, shopID, id string) (*domain.Settlement, error) {
	return settlement(t.q.LockSettlement(ctx, sqlcgen.LockSettlementParams{ShopID: shopID, ID: id}))
}

func (t *txStore) SaveSettlement(ctx context.Context, s *domain.Settlement) error {
	return t.q.SaveSettlement(ctx, sqlcgen.SaveSettlementParams{ShopID: s.ShopID, ID: s.ID, Status: string(s.Status), Attempt: s.Attempt, PaidAt: nullable(s.PaidAt)})
}

func (t *txStore) PublishClosed(ctx context.Context, s *domain.Settlement) error {
	return t.outbox.Add(ctx, t.tx, s.ShopID, time.Now(), &settlementv1.SettlementClosed{
		SettlementId: s.ID, SalesYen: s.Sales, RefundYen: s.Refund, CommissionYen: s.Commission, CommissionTaxYen: s.CommissionTax,
		CarriedInYen: s.CarriedIn, PayoutYen: s.Payout, CarriedOutYen: s.CarriedOut,
	})
}

func (t *txStore) PublishPayout(ctx context.Context, s *domain.Settlement) error {
	return t.outbox.Add(ctx, t.tx, s.ShopID, time.Now(), &settlementv1.PayoutRequested{SettlementId: s.ID, Attempt: s.Attempt, AmountYen: s.Payout})
}

func (t *txStore) Audit(ctx context.Context, s *domain.Settlement, action string) error {
	return audit.Record(ctx, t.tx, audit.Entry{ShopID: s.ShopID, Action: action, Target: s.ID, Detail: map[string]any{
		"payout_yen": s.Payout, "carried_out_yen": s.CarriedOut, "attempt": s.Attempt,
	}})
}

func openOrders(ctx context.Context, q *sqlcgen.Queries, shopID string, cutoff time.Time) ([]domain.Order, error) {
	rows, err := q.ListOpenOrders(ctx, sqlcgen.ListOpenOrdersParams{ShopID: shopID, Cutoff: cutoff})
	if err != nil {
		return nil, err
	}
	refunds, err := q.ListOpenRefunds(ctx, sqlcgen.ListOpenRefundsParams{ShopID: shopID, Cutoff: cutoff})
	if err != nil {
		return nil, err
	}
	byOrder := map[string][]domain.Refund{}
	for _, r := range refunds {
		byOrder[r.SellerOrderID] = append(byOrder[r.SellerOrderID], domain.Refund{ReturnID: r.ReturnID, Amount: r.AmountYen, At: r.OccurredAt})
	}
	res := make([]domain.Order, len(rows))
	for i, r := range rows {
		res[i] = domain.Order{
			ID: r.ID, Number: r.OrderNumber, Total: r.TotalYen, RateBps: r.RateBps, ConfirmedAt: r.ConfirmedAt, DeliveredAt: r.DeliveredAt.Time,
			Settled: r.Settled, Refunded: r.RefundedYen, Refunds: byOrder[r.ID],
		}
	}
	return res, nil
}

func settlement(r sqlcgen.Settlement, err error) (*domain.Settlement, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &domain.Settlement{
		ID: r.ID, ShopID: r.ShopID, Status: domain.Status(r.Status), CutoffAt: r.CutoffAt, Sales: r.SalesYen, Refund: r.RefundYen,
		Commission: r.CommissionYen, CommissionTax: r.CommissionTaxYen, CarriedIn: r.CarriedInYen, Payout: r.PayoutYen, CarriedOut: r.CarriedOutYen,
		Attempt: r.Attempt, PaidAt: r.PaidAt.Time,
	}, nil
}

func nullable(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: !t.IsZero()} }
