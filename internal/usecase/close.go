package usecase

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
	"uuid"

	"github.com/tsutsumi389/nakamise-service-kit/authn"

	"github.com/tsutsumi389/nakamise-settlement/internal/domain"
)

const closeInterval = time.Minute

// 運営の役割。
const (
	roleAdmin      = "admin"
	roleAccountant = "accountant"
)

// Close は店舗ごとに売上を締める。
type Close struct {
	Store        Store
	ReturnWindow time.Duration
	Log          *slog.Logger
}

// Run は、毎月の締めを ctx が終わるまで続ける。複数台で動かしてもよい。
func (u Close) Run(ctx context.Context) error {
	for {
		if _, err := u.At(ctx, domain.MonthlyCutoff(time.Now())); err != nil && ctx.Err() == nil {
			u.Log.ErrorContext(ctx, "締められない店舗がありました。後でやり直します", "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(closeInterval):
		}
	}
}

// Now は、毎月の締めを待たずに、いま対象になっている分を締める。
func (u Close) Now(ctx context.Context) (int, error) {
	if err := authn.RequireStaffRole(ctx, roleAccountant, roleAdmin); err != nil {
		return 0, err
	}
	return u.At(ctx, time.Now())
}

// At は cutoff までの分を締め、締めた店舗の数を返す。1つの店舗で失敗しても、残りの店舗は締める。
func (u Close) At(ctx context.Context, cutoff time.Time) (closed int, err error) {
	shops, err := u.Store.ShopsToClose(ctx, cutoff, u.ReturnWindow)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, shop := range shops {
		ok, err := u.shop(ctx, shop, cutoff)
		if err != nil {
			errs = append(errs, fmt.Errorf("店舗 %s: %w", shop, err))
		} else if ok {
			closed++
		}
	}
	return closed, errors.Join(errs...)
}

func (u Close) shop(ctx context.Context, shopID string, cutoff time.Time) (closed bool, err error) {
	err = u.Store.InTx(ctx, func(tx Tx) error {
		open, err := tx.LockOpen(ctx, shopID, cutoff)
		if err != nil {
			return err
		}
		s, err := domain.Close(uuid.NewV7().String(), shopID, cutoff, u.ReturnWindow, open.Carried, open.Orders)
		if err != nil || s == nil {
			return err
		}
		if err := tx.AddSettlement(ctx, s); err != nil {
			return err
		}
		if err := tx.Audit(ctx, s, "settlement.close"); err != nil {
			return err
		}
		closed = true
		return tx.PublishClosed(ctx, s)
	})
	return closed && err == nil, err
}
