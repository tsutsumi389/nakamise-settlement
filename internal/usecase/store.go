// Package usecase は、操作と定期処理を1ファイルに1つずつ持つ。
package usecase

import (
	"context"
	"time"

	"github.com/tsutsumi389/nakamise-settlement/internal/domain"
)

// Store は売上と締めの保存先。実装は adapter/postgres にある。
type Store interface {
	InTx(ctx context.Context, fn func(Tx) error) error
	// ShopsToClose は、cutoff で締める分がありそうで、その締めがまだの店舗を返す。
	ShopsToClose(ctx context.Context, cutoff time.Time, returnWindow time.Duration) ([]string, error)
	// Open は、まだ締めていない分と繰り越しを返す。cutoff より後の返金は含めない。
	Open(ctx context.Context, shopID string, cutoff time.Time) (Open, error)
	// Unpaid は、締めたがまだ支払っていない額の合計を返す。
	Unpaid(ctx context.Context, shopID string) (int64, error)
	// GetSettlement は明細も返す。なければ domain.ErrNotFound を返す。
	GetSettlement(ctx context.Context, shopID, id string) (*domain.Settlement, error)
	// ListSettlements は、before より前の締めを新しい順に返す。明細は含めない。
	ListSettlements(ctx context.Context, f Filter) ([]*domain.Settlement, error)
}

// Open は、1店舗のまだ締めていない分。
type Open struct {
	Carried int64
	Orders  []domain.Order
}

// Filter は締めを探す条件。空の項目では絞らない。
type Filter struct {
	ShopID string
	Status domain.Status
	Before string
	Limit  int
}

// Tx はトランザクションの中でできること。
type Tx interface {
	// LockOpen は店舗を占有して、Open と同じものを返す。
	LockOpen(ctx context.Context, shopID string, cutoff time.Time) (Open, error)
	// AddSettlement は締めと明細を保存し、対象の売上と返金を締めたことにして、繰り越しを書き換える。
	AddSettlement(ctx context.Context, s *domain.Settlement) error
	LockSettlement(ctx context.Context, shopID, id string) (*domain.Settlement, error)
	SaveSettlement(ctx context.Context, s *domain.Settlement) error

	PublishClosed(ctx context.Context, s *domain.Settlement) error
	PublishPayout(ctx context.Context, s *domain.Settlement) error
	// Audit は操作を記録する。
	Audit(ctx context.Context, s *domain.Settlement, action string) error
}
