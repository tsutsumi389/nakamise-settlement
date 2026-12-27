// Package rpc は、APIの要求と返答を業務の言葉に置き換える。
package rpc

import (
	"context"
	"errors"
	"uuid"

	"connectrpc.com/connect"
	settlementv1 "github.com/tsutsumi389/nakamise-contracts/gen/go/nakamise/settlement/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/tsutsumi389/nakamise-settlement/internal/domain"
	"github.com/tsutsumi389/nakamise-settlement/internal/usecase"
)

const (
	defaultPageSize = 50
	maxPageSize     = 100
)

// Handler は SettlementService の実装。
type Handler struct {
	Read     usecase.Read
	Close    usecase.Close
	Pay      usecase.Pay
	Operator *settlementv1.Operator
}

func (h *Handler) GetBalance(ctx context.Context, req *connect.Request[settlementv1.GetBalanceRequest]) (*connect.Response[settlementv1.GetBalanceResponse], error) {
	b, err := h.Read.Balance(ctx, req.Msg.GetShopId())
	if err != nil {
		return nil, toError(err)
	}
	return connect.NewResponse(&settlementv1.GetBalanceResponse{WaitingYen: b.Waiting, ReadyYen: b.Ready, UnpaidYen: b.Unpaid}), nil
}

func (h *Handler) ListSettlements(ctx context.Context, req *connect.Request[settlementv1.ListSettlementsRequest]) (*connect.Response[settlementv1.ListSettlementsResponse], error) {
	m := req.Msg
	f := usecase.Filter{ShopID: m.GetShopId(), Before: m.GetPageToken()}
	if f.Before == "" {
		f.Before = uuid.Max().String()
	} else if !isID(f.Before) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("page_token が正しくありません"))
	}
	for k, v := range statuses {
		if v == m.GetStatus() {
			f.Status = k
		}
	}
	if f.Status == "" && m.GetStatus() != settlementv1.SettlementStatus_SETTLEMENT_STATUS_UNSPECIFIED {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("status が正しくありません"))
	}
	size := int(m.GetPageSize())
	if size <= 0 {
		size = defaultPageSize
	}
	size = min(size, maxPageSize)
	f.Limit = size + 1
	list, err := h.Read.List(ctx, f)
	if err != nil {
		return nil, toError(err)
	}
	res := &settlementv1.ListSettlementsResponse{}
	if len(list) > size {
		list = list[:size]
		res.NextPageToken = list[size-1].ID
	}
	for _, s := range list {
		res.Settlements = append(res.Settlements, toProto(s))
	}
	return connect.NewResponse(res), nil
}

func (h *Handler) GetSettlement(ctx context.Context, req *connect.Request[settlementv1.GetSettlementRequest]) (*connect.Response[settlementv1.GetSettlementResponse], error) {
	s, err := withID(ctx, req.Msg.GetShopId(), req.Msg.GetSettlementId(), h.Read.Get)
	if err != nil {
		return nil, err
	}
	res := &settlementv1.GetSettlementResponse{Settlement: toProto(s), Operator: h.Operator}
	for _, l := range s.Lines {
		res.Lines = append(res.Lines, &settlementv1.SettlementLine{
			Kind: lineKinds[l.Kind], SellerOrderId: l.SellerOrderID, OrderNumber: l.OrderNumber, AmountYen: l.Amount,
			CommissionYen: l.Commission, CommissionRateBps: l.RateBps, OccurredAt: timestamppb.New(l.At),
		})
	}
	return connect.NewResponse(res), nil
}

func (h *Handler) CloseSettlements(ctx context.Context, _ *connect.Request[settlementv1.CloseSettlementsRequest]) (*connect.Response[settlementv1.CloseSettlementsResponse], error) {
	n, err := h.Close.Now(ctx)
	if err != nil {
		return nil, toError(err)
	}
	return connect.NewResponse(&settlementv1.CloseSettlementsResponse{Closed: int32(n)}), nil
}

func (h *Handler) ApproveSettlement(ctx context.Context, req *connect.Request[settlementv1.ApproveSettlementRequest]) (*connect.Response[settlementv1.ApproveSettlementResponse], error) {
	s, err := withID(ctx, req.Msg.GetShopId(), req.Msg.GetSettlementId(), h.Pay.Approve)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&settlementv1.ApproveSettlementResponse{Settlement: toProto(s)}), nil
}

func (h *Handler) RetryPayout(ctx context.Context, req *connect.Request[settlementv1.RetryPayoutRequest]) (*connect.Response[settlementv1.RetryPayoutResponse], error) {
	s, err := withID(ctx, req.Msg.GetShopId(), req.Msg.GetSettlementId(), h.Pay.Retry)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&settlementv1.RetryPayoutResponse{Settlement: toProto(s)}), nil
}

func withID(ctx context.Context, shopID, id string, do func(context.Context, string, string) (*domain.Settlement, error)) (*domain.Settlement, error) {
	if !isID(id) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("IDの形式が正しくありません"))
	}
	s, err := do(ctx, shopID, id)
	return s, toError(err)
}

func isID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

// toError は業務のエラーをAPIのエラーに変える。それ以外はそのまま返し、server が中身を隠す。
func toError(err error) error {
	for code, targets := range map[connect.Code][]error{
		connect.CodeFailedPrecondition: {domain.ErrRateUnknown, domain.ErrNothingToPay, domain.ErrPayoutNotAsked, domain.ErrNotFailed},
		connect.CodeNotFound:           {domain.ErrNotFound},
	} {
		for _, target := range targets {
			if errors.Is(err, target) {
				return connect.NewError(code, target)
			}
		}
	}
	return err
}

var statuses = map[domain.Status]settlementv1.SettlementStatus{
	domain.StatusClosed:      settlementv1.SettlementStatus_SETTLEMENT_STATUS_CLOSED,
	domain.StatusPaying:      settlementv1.SettlementStatus_SETTLEMENT_STATUS_PAYING,
	domain.StatusPaid:        settlementv1.SettlementStatus_SETTLEMENT_STATUS_PAID,
	domain.StatusFailed:      settlementv1.SettlementStatus_SETTLEMENT_STATUS_FAILED,
	domain.StatusCarriedOver: settlementv1.SettlementStatus_SETTLEMENT_STATUS_CARRIED_OVER,
}

var lineKinds = map[domain.LineKind]settlementv1.SettlementLineKind{
	domain.LineSale:   settlementv1.SettlementLineKind_SETTLEMENT_LINE_KIND_SALE,
	domain.LineRefund: settlementv1.SettlementLineKind_SETTLEMENT_LINE_KIND_REFUND,
}

func toProto(s *domain.Settlement) *settlementv1.Settlement {
	res := &settlementv1.Settlement{
		Id: s.ID, ShopId: s.ShopID, Status: statuses[s.Status], CutoffAt: timestamppb.New(s.CutoffAt), SalesYen: s.Sales, RefundYen: s.Refund,
		CommissionYen: s.Commission, CommissionTaxYen: s.CommissionTax, CarriedInYen: s.CarriedIn, PayoutYen: s.Payout, CarriedOutYen: s.CarriedOut,
	}
	if !s.PaidAt.IsZero() {
		res.PaidAt = timestamppb.New(s.PaidAt)
	}
	return res
}
