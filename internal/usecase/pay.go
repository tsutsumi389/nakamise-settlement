package usecase

import (
	"context"
	"time"

	"github.com/tsutsumi389/nakamise-service-kit/authn"

	"github.com/tsutsumi389/nakamise-settlement/internal/domain"
)

// Pay は、締めた額の支払いを進める。送金は payment が行う。
type Pay struct{ Store Store }

// Approve は支払いを認めて、送金を頼む。
func (u Pay) Approve(ctx context.Context, shopID, id string) (*domain.Settlement, error) {
	return u.request(ctx, shopID, id, "settlement.approve", (*domain.Settlement).Approve)
}

// Retry は、断られた送金をもう一度頼む。
func (u Pay) Retry(ctx context.Context, shopID, id string) (*domain.Settlement, error) {
	return u.request(ctx, shopID, id, "settlement.retry_payout", (*domain.Settlement).Retry)
}

func (u Pay) request(ctx context.Context, shopID, id, action string, change func(*domain.Settlement) (bool, error)) (s *domain.Settlement, err error) {
	if err := authn.RequireStaffRole(ctx, roleAccountant, roleAdmin); err != nil {
		return nil, err
	}
	err = u.Store.InTx(ctx, func(tx Tx) error {
		if s, err = tx.LockSettlement(ctx, shopID, id); err != nil {
			return err
		}
		changed, err := change(s)
		if err != nil || !changed {
			return err
		}
		if err := tx.SaveSettlement(ctx, s); err != nil {
			return err
		}
		if err := tx.Audit(ctx, s, action); err != nil {
			return err
		}
		return tx.PublishPayout(ctx, s)
	})
	return s, err
}

// PayoutSucceeded は、送金が済んだことを写す。
func PayoutSucceeded(ctx context.Context, tx Tx, shopID, id string, at time.Time) error {
	return record(ctx, tx, shopID, id, func(s *domain.Settlement) { s.PayoutSucceeded(at) })
}

// PayoutFailed は、送金が断られたことを写す。
func PayoutFailed(ctx context.Context, tx Tx, shopID, id string, attempt int32) error {
	return record(ctx, tx, shopID, id, func(s *domain.Settlement) { s.PayoutFailed(attempt) })
}

func record(ctx context.Context, tx Tx, shopID, id string, change func(*domain.Settlement)) error {
	s, err := tx.LockSettlement(ctx, shopID, id)
	if err != nil {
		return err
	}
	change(s)
	return tx.SaveSettlement(ctx, s)
}
