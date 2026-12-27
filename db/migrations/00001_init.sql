-- +goose Up
-- 店舗ごとの、次回への繰り越し。締めるときに占有する。
CREATE TABLE shops (
    shop_id     text PRIMARY KEY,
    -- 0 か負の数
    carried_yen bigint NOT NULL DEFAULT 0 CHECK (carried_yen <= 0)
);

CREATE TABLE commission_rates (
    shop_id      text NOT NULL,
    effective_at timestamptz NOT NULL,
    rate_bps     integer NOT NULL CHECK (rate_bps BETWEEN 0 AND 10000),
    PRIMARY KEY (shop_id, effective_at)
);

-- 店舗別注文。成立、配達、取消のどのイベントが先に届いてもよいように、届いた分から埋める。
CREATE TABLE seller_orders (
    id           uuid PRIMARY KEY,
    shop_id      text NOT NULL,
    order_number text NOT NULL DEFAULT '',
    -- 送料を含む。成立のイベントが届くまで 0
    total_yen    bigint NOT NULL DEFAULT 0 CHECK (total_yen >= 0),
    confirmed_at timestamptz,
    delivered_at timestamptz,
    canceled     boolean NOT NULL DEFAULT false,
    -- 売上を締めたか
    settled      boolean NOT NULL DEFAULT false
);
CREATE INDEX seller_orders_open ON seller_orders (shop_id) WHERE NOT settled AND NOT canceled;

-- 返品による返金
CREATE TABLE refunds (
    return_id       uuid PRIMARY KEY,
    shop_id         text NOT NULL,
    seller_order_id uuid NOT NULL,
    amount_yen      bigint NOT NULL CHECK (amount_yen > 0),
    occurred_at     timestamptz NOT NULL,
    settled         boolean NOT NULL DEFAULT false
);
CREATE INDEX refunds_order ON refunds (seller_order_id);
CREATE INDEX refunds_open ON refunds (shop_id) WHERE NOT settled;

CREATE TABLE settlements (
    id                 uuid PRIMARY KEY,
    shop_id            text NOT NULL,
    status             text NOT NULL CHECK (status IN ('closed', 'paying', 'paid', 'failed', 'carried_over')),
    cutoff_at          timestamptz NOT NULL,
    sales_yen          bigint NOT NULL,
    refund_yen         bigint NOT NULL,
    commission_yen     bigint NOT NULL,
    commission_tax_yen bigint NOT NULL,
    carried_in_yen     bigint NOT NULL,
    payout_yen         bigint NOT NULL CHECK (payout_yen >= 0),
    carried_out_yen    bigint NOT NULL,
    -- 送金を頼んだ回数
    attempt            integer NOT NULL DEFAULT 0,
    paid_at            timestamptz,
    UNIQUE (shop_id, cutoff_at),
    -- 計算の誤りがあっても、合わない支払額をDBで止める
    CHECK (sales_yen - refund_yen - commission_yen + carried_in_yen = payout_yen + carried_out_yen)
);
CREATE INDEX settlements_shop ON settlements (shop_id, id);

CREATE TABLE settlement_lines (
    settlement_id   uuid NOT NULL REFERENCES settlements,
    position        integer NOT NULL,
    shop_id         text NOT NULL,
    kind            text NOT NULL CHECK (kind IN ('sale', 'refund')),
    seller_order_id uuid NOT NULL,
    -- 売上では空
    return_id       text NOT NULL,
    order_number    text NOT NULL,
    amount_yen      bigint NOT NULL,
    commission_yen  bigint NOT NULL,
    rate_bps        integer NOT NULL,
    occurred_at     timestamptz NOT NULL,
    PRIMARY KEY (settlement_id, position),
    -- 同じ売上や返金を、2回締めない
    UNIQUE (seller_order_id, return_id)
);

-- +goose Down
DROP TABLE settlement_lines, settlements, refunds, seller_orders, commission_rates, shops;
