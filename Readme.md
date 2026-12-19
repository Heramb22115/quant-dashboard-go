# Quant Workspace

A customizable, zero-disk quantitative research and trading workspace built with a **Go (`net/http` + `pgx/v5`)** backend, **PostgreSQL (Neon)** persistence, and a **Streamlit** UI. Designed to run cleanly on free-tier hosting without losing watchlists, layouts, or trade history on container restarts.

## Live Deployment

* **Frontend (Streamlit Community Cloud):** `https://heramb-quant-dashboard.streamlit.app/`
* **Backend API (Render Docker Web Service):** `https://quant-dashboard-go.onrender.com`
* **Database:** External PostgreSQL (Neon free tier, `sslmode=require`)

## Why This Architecture

Render's free tier has no persistent local disk, so writing state inside the container disappears on spin-down or redeploy. This project splits state cleanly:

* **Stateless Go API (`go-api/`):** Handles market data fetching, in-memory TTL caching, `pgxpool` connection pooling, request IDs (`X-Request-ID`), response timing (`X-Elapsed-Ms`), panic recovery, per-IP token-bucket rate limiting, and `/health`, `/readyz`, and `/metrics`.
* **Persistent Database (`schema.sql`):** Stores `ohlcv_bars`, `ingestion_runs`, `watchlists`, `dashboard_layouts` (JSONB), `trade_journal`, and deduplicated `news_items`, with fallback reads from PostgreSQL when upstream feeds throttle.
* **Customizable UI (`ui/app.py`):** Inspired by Kite/Console and multi-panel trading terminals—supports saved JSONB layout presets, panel toggles, watchlists, server-computed position/realized P&L summaries, and global + company news tiles.

## Project Structure

```text
quant-workspace/
├── go-api/
│   ├── go.mod
│   ├── Dockerfile
│   ├── main.go          # routes, middleware, rate limiting, /health, /readyz, /metrics
│   ├── db.go            # pgxpool sizing + schema runner
│   ├── market.go        # Yahoo feed, TTL cache, DB fallback, indicators, risk, batch ingest
│   ├── workspace.go     # watchlists, JSONB layouts, trade journal + P&L, RSS news cache
│   └── schema.sql       # PostgreSQL tables and indexes
├── ui/
│   ├── app.py           # Streamlit workspace, charts, news tiles, journal
│   └── requirements.txt
├── render.yaml
└── README.md