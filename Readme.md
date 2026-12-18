# Quant Workspace

A customizable, zero-disk quantitative research and trading workspace built with a **Go (`net/http` + `pgx/v5`)** backend, **PostgreSQL (Neon)** persistence, and a **Streamlit** UI. Designed to run cleanly on free-tier hosting without losing watchlists, layouts, or trade history on container restarts.

## Live Deployment

* **Frontend (Streamlit Community Cloud):** `https://quant-dashboard-go-8zjm6hy2azso3jp3znq68e.streamlit.app`
* **Backend API (Render Docker Web Service):** `https://quant-dashboard-go.onrender.com`
* **Database:** External PostgreSQL (Neon free tier, `sslmode=require`)

## Why This Architecture

Render's free tier has no persistent local disk, so writing state inside the container disappears on spin-down or redeploy. This project splits state cleanly:

* **Stateless Go API (`go-api/`):** Handles market data fetching, in-memory TTL caching, `pgxpool` connection pooling, request IDs (`X-Request-ID`), response timing (`X-Elapsed-Ms`), panic recovery, per-IP token-bucket rate limiting, and `/health` + `/metrics`.
* **Persistent Database (`schema.sql`):** Stores `ohlcv_bars`, `ingestion_runs`, `watchlists`, `dashboard_layouts` (JSONB), `trade_journal`, and deduplicated `news_items`, with fallback reads from PostgreSQL when upstream feeds throttle.
* **Customizable UI (`ui/app.py`):** Inspired by Kite/Console and multi-panel trading terminals—supports saved JSONB layout presets, panel toggles, watchlists, server-computed position/realized P&L summaries, and global + company news tiles.

## Project Structure

```text
quant-workspace/
├── go-api/
│   ├── go.mod
│   ├── Dockerfile
│   ├── main.go          # routes, middleware, rate limiting, /health, /metrics
│   ├── db.go            # pgxpool sizing + schema runner
│   ├── market.go        # Yahoo feed, TTL cache, DB fallback, indicators, risk, batch ingest
│   ├── workspace.go     # watchlists, JSONB layouts, trade journal + P&L, RSS news cache
│   └── schema.sql       # PostgreSQL tables and indexes
├── ui/
│   ├── app.py           # Streamlit workspace, charts, news tiles, journal
│   └── requirements.txt
├── render.yaml
└── README.md
```

## Key Features

* **Customizable JSONB Layouts:** Save and reload workspace presets (`Balanced Workspace`, `Technical Focus`, `News & Catalysts`, or custom names) per `owner_key`.
* **Market & Technical Analytics:** Candlestick charts with **SMA**, **Bollinger Bands**, **MACD**, and **RSI**, plus annualized volatility, max drawdown, and Sharpe proxy (`/analytics/{ticker}/risk`).
* **Batch Ingestion & Resilience:** Bounded concurrent ingestion (`POST /ingest/batch`), idempotent `ON CONFLICT DO UPDATE` upserts, and `ingestion_runs` audit logging.
* **News & Catalyst Tiles:** Deduplicated **Company News** and **Global Macro News** cached in PostgreSQL with a TTL refresh window.
* **Trade & Thesis Journal:** Record `BUY`/`SELL` entries with notes and compute average cost and realized P&L server-side.

## API Endpoints

| Method | Path | Purpose |
| :--- | :--- | :--- |
| `GET` | `/health` | Service and PostgreSQL ping check |
| `GET` | `/metrics` | Request count, cache hits, DB fallbacks, pool stats, uptime |
| `GET` | `/stocks/{ticker}/history` | Historical OHLCV candles (`X-Data-Source` header) |
| `GET` | `/stocks/{ticker}/info` | Basic symbol snapshot |
| `GET` | `/technicals/{ticker}/{sma,bbands,macd,rsi}` | Indicator series |
| `GET` | `/analytics/{ticker}/risk` | Annualized volatility, max drawdown, Sharpe proxy |
| `POST` | `/ingest/batch` | Bounded concurrent ticker refresh into PostgreSQL |
| `GET, POST, DELETE` | `/watchlists/{name}` | Persistent per-owner watchlists |
| `GET, PUT` | `/layouts` | Load or upsert JSONB dashboard layouts |
| `GET, POST` | `/journal` | Log trades and read positions / realized P&L |
| `GET` | `/news` | Cached global or company-scoped RSS headlines |

## Local Setup

1. Create a `.env` file at the repo root (gitignored):

   ```env
   DATABASE_URL=postgresql://<user>:<password>@<host>/<db>?sslmode=require
   PORT=8000
   ```

2. Run the Go backend (PowerShell on Windows):

   ```powershell
   Get-Content .env | ForEach-Object {
     if ($_ -match '^\s*([^#][^=]+)=(.*)$') {
       [Environment]::SetEnvironmentVariable($matches[1].Trim(), $matches[2].Trim().Trim('"').Trim("'"), "Process")
     }
   }
   cd go-api
   go mod tidy
   go run .
   ```

3. Run the Streamlit UI in a second terminal:

   ```powershell
   cd ui
   pip install -r requirements.txt
   $env:API_URL="http://127.0.0.1:8000"
   $env:OWNER_KEY="local_dev"
   streamlit run app.py
   ```

## Deployment Notes

* **Render Free Tier:** Cold starts can take ~15–35 seconds after idle spin-down; `ui/app.py` includes a retry toast on transient failures.
* **Neon Free Tier:** Auto-suspends during inactivity and wakes automatically on the next query.
* **Streamlit Cloud Secrets:** Configure `API_URL` and `OWNER_KEY` under **App settings → Secrets**.
* **Security Scope:** Current CORS and workspace-key headers are geared toward personal/demo usage rather than multi-tenant production auth.