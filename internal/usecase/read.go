package usecase

import (
	"context"
	"time"

	"github.com/tsutsumi389/nakamise-service-kit/authn"

	"github.com/tsutsumi389/nakamise-settlement/internal/domain"
)

// Read は、店舗と、お金を扱う運営スタッフに、締めと残高を見せる。
type Read struct {
	Store        Store
	ReturnWindow time.Duration
}

func (u Read) Balance(ctx context.Context, shopID string) (domain.Balance, error) {
	if err := authn.RequireShopOrStaff(ctx, shopID, roleAccountant, roleAdmin); err != nil {
		return domain.Balance{}, err
	}
	now := time.Now()
	open, err := u.Store.Open(ctx, shopID, now)
	if err != nil {
		return domain.Balance{}, err
	}
	unpaid, err := u.Store.Unpaid(ctx, shopID)
	if err != nil {
		return domain.Balance{}, err
	}
	return domain.NewBalance(now, u.ReturnWindow, open.Carried, unpaid, open.Orders)
}

func (u Read) Get(ctx context.Context, shopID, id string) (*domain.Settlement, error) {
	if err := authn.RequireShopOrStaff(ctx, shopID, roleAccountant, roleAdmin); err != nil {
		return nil, err
	}
	return u.Store.GetSettlement(ctx, shopID, id)
}

// List は、店舗が空ならすべての店舗の締めを返す。空にできるのは運営スタッフだけ。
func (u Read) List(ctx context.Context, f Filter) ([]*domain.Settlement, error) {
	err := authn.RequireShopOrStaff(ctx, f.ShopID, roleAccountant, roleAdmin)
	if f.ShopID == "" {
		err = authn.RequireStaffRole(ctx, roleAccountant, roleAdmin)
	}
	if err != nil {
		return nil, err
	}
	return u.Store.ListSettlements(ctx, f)
}
