-- name: SetRate :exec
INSERT INTO commission_rates (shop_id, effective_at, rate_bps) VALUES ($1, $2, $3)
ON CONFLICT (shop_id, effective_at) DO NOTHING;

-- name: ConfirmSellerOrder :exec
INSERT INTO seller_orders (id, shop_id, order_number, total_yen, confirmed_at) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO UPDATE SET order_number = excluded.order_number, total_yen = excluded.total_yen, confirmed_at = excluded.confirmed_at;

-- name: DeliverSellerOrder :exec
INSERT INTO seller_orders (id, shop_id, delivered_at) VALUES ($1, $2, $3)
ON CONFLICT (id) DO UPDATE SET delivered_at = excluded.delivered_at;

-- name: CancelSellerOrder :exec
INSERT INTO seller_orders (id, shop_id, canceled) VALUES ($1, $2, true)
ON CONFLICT (id) DO UPDATE SET canceled = true;

-- name: AddRefund :exec
INSERT INTO refunds (return_id, shop_id, seller_order_id, amount_yen, occurred_at) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (return_id) DO NOTHING;

-- name: AddShop :exec
INSERT INTO shops (shop_id) VALUES ($1) ON CONFLICT (shop_id) DO NOTHING;

-- name: LockShop :one
SELECT carried_yen FROM shops WHERE shop_id = $1 FOR UPDATE;

-- name: GetCarried :one
SELECT coalesce((SELECT carried_yen FROM shops WHERE shop_id = $1), 0)::bigint;

-- name: SetCarried :exec
UPDATE shops SET carried_yen = $2 WHERE shop_id = $1;

-- 締める分が残っているかもしれない店舗のうち、この時刻での締めがまだの店舗。
-- name: ListShopsToClose :many
SELECT shop_id FROM (
    SELECT o.shop_id FROM seller_orders o WHERE NOT o.settled AND NOT o.canceled AND o.delivered_at <= sqlc.arg(delivered_by)
    UNION
    SELECT r.shop_id FROM refunds r WHERE NOT r.settled AND r.occurred_at < sqlc.arg(cutoff)
) AS s
WHERE NOT EXISTS (SELECT FROM settlements t WHERE t.shop_id = s.shop_id AND t.cutoff_at = sqlc.arg(cutoff))
ORDER BY shop_id;

-- 売上か返金をまだ締めていない店舗別注文。手数料率は、注文が成立したときのもの。
-- name: ListOpenOrders :many
SELECT o.id, o.order_number, o.total_yen, o.confirmed_at::timestamptz AS confirmed_at, o.delivered_at, o.settled,
    coalesce((SELECT c.rate_bps FROM commission_rates c WHERE c.shop_id = o.shop_id AND c.effective_at <= o.confirmed_at
        ORDER BY c.effective_at DESC LIMIT 1), -1)::integer AS rate_bps,
    coalesce((SELECT sum(r.amount_yen) FROM refunds r WHERE r.seller_order_id = o.id AND r.settled), 0)::bigint AS refunded_yen
FROM seller_orders o
WHERE o.shop_id = sqlc.arg(shop_id) AND NOT o.canceled AND o.confirmed_at IS NOT NULL
    AND (NOT o.settled OR EXISTS (SELECT FROM refunds r WHERE r.seller_order_id = o.id AND NOT r.settled AND r.occurred_at < sqlc.arg(cutoff)))
ORDER BY o.confirmed_at, o.id;

-- name: ListOpenRefunds :many
SELECT * FROM refunds WHERE shop_id = sqlc.arg(shop_id) AND NOT settled AND occurred_at < sqlc.arg(cutoff) ORDER BY occurred_at, return_id;

-- name: InsertSettlement :exec
INSERT INTO settlements (id, shop_id, status, cutoff_at, sales_yen, refund_yen, commission_yen, commission_tax_yen, carried_in_yen, payout_yen, carried_out_yen)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: InsertLines :copyfrom
INSERT INTO settlement_lines (settlement_id, position, shop_id, kind, seller_order_id, return_id, order_number, amount_yen, commission_yen, rate_bps, occurred_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: SettleOrders :exec
UPDATE seller_orders SET settled = true WHERE shop_id = $1 AND id = ANY(sqlc.arg(ids)::uuid[]);

-- name: SettleRefunds :exec
UPDATE refunds SET settled = true WHERE shop_id = $1 AND return_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: GetSettlement :one
SELECT * FROM settlements WHERE shop_id = $1 AND id = $2;

-- name: LockSettlement :one
SELECT * FROM settlements WHERE shop_id = $1 AND id = $2 FOR UPDATE;

-- name: SaveSettlement :exec
UPDATE settlements SET status = $3, attempt = $4, paid_at = $5 WHERE shop_id = $1 AND id = $2;

-- 運営スタッフだけが、店舗を空にしてすべての店舗を見られる。
-- name: ListSettlements :many
SELECT * FROM settlements
WHERE (sqlc.arg(shop_id)::text = '' OR shop_id = sqlc.arg(shop_id)) AND (sqlc.arg(status)::text = '' OR status = sqlc.arg(status)) AND id < sqlc.arg(before)
ORDER BY id DESC LIMIT sqlc.arg(max_rows);

-- name: ListLines :many
SELECT * FROM settlement_lines WHERE shop_id = $1 AND settlement_id = $2 ORDER BY position;

-- name: SumUnpaid :one
SELECT coalesce(sum(payout_yen), 0)::bigint FROM settlements WHERE shop_id = $1 AND status IN ('closed', 'paying', 'failed');
