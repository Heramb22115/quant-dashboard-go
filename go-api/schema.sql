CREATE TABLE IF NOT EXISTS ohlcv_bars (
    ticker      TEXT NOT NULL,
    trade_date  DATE NOT NULL,
    open_price  DOUBLE PRECISION NOT NULL,
    high_price  DOUBLE PRECISION NOT NULL,
    low_price   DOUBLE PRECISION NOT NULL,
    close_price DOUBLE PRECISION NOT NULL,
    volume      BIGINT NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (ticker, trade_date)
);

CREATE INDEX IF NOT EXISTS idx_ohlcv_ticker_date ON ohlcv_bars (ticker, trade_date DESC);

CREATE TABLE IF NOT EXISTS ingestion_runs (
    run_id        BIGSERIAL PRIMARY KEY,
    ticker        TEXT NOT NULL,
    status        TEXT NOT NULL,
    rows_upserted INT NOT NULL DEFAULT 0,
    duration_ms   BIGINT NOT NULL DEFAULT 0,
    error_msg     TEXT,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS watchlists (
    owner_key      TEXT NOT NULL,
    watchlist_name TEXT NOT NULL,
    ticker         TEXT NOT NULL,
    added_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (owner_key, watchlist_name, ticker)
);

CREATE TABLE IF NOT EXISTS dashboard_layouts (
    layout_id   BIGSERIAL PRIMARY KEY,
    owner_key   TEXT NOT NULL,
    name        TEXT NOT NULL,
    config_json JSONB NOT NULL,
    is_default  BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (owner_key, name)
);

CREATE TABLE IF NOT EXISTS trade_journal (
    entry_id   BIGSERIAL PRIMARY KEY,
    owner_key  TEXT NOT NULL,
    ticker     TEXT NOT NULL,
    side       TEXT NOT NULL CHECK (side IN ('BUY', 'SELL')),
    qty        DOUBLE PRECISION NOT NULL CHECK (qty > 0),
    price      DOUBLE PRECISION NOT NULL CHECK (price > 0),
    thesis     TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS news_items (
    news_id      BIGSERIAL PRIMARY KEY,
    dedupe_key   TEXT NOT NULL UNIQUE,
    scope        TEXT NOT NULL CHECK (scope IN ('global', 'company')),
    ticker       TEXT,
    title        TEXT NOT NULL,
    source       TEXT NOT NULL,
    url          TEXT NOT NULL,
    published_at TIMESTAMPTZ NOT NULL,
    fetched_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);