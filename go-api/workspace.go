package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type WorkspaceService struct {
	db         *pgxpool.Pool
	httpClient *http.Client
}

func NewWorkspaceService(db *pgxpool.Pool) *WorkspaceService {
	return &WorkspaceService{
		db:         db,
		httpClient: &http.Client{Timeout: 8 * time.Second},
	}
}

func getOwner(r *http.Request) string {
	o := strings.TrimSpace(r.URL.Query().Get("owner"))
	if o == "" {
		o = strings.TrimSpace(r.Header.Get("X-Owner-Key"))
	}
	if o == "" {
		o = "default"
	}
	return o
}

// --- Watchlists ---

func (w *WorkspaceService) handleWatchlists(rw http.ResponseWriter, r *http.Request) {
	owner := getOwner(r)
	name := strings.Trim(strings.TrimPrefix(r.URL.Path, "/watchlists/"), "/")
	if name == "" {
		name = "default"
	}

	switch r.Method {
	case http.MethodGet:
		rows, err := w.db.Query(r.Context(), `
			SELECT ticker FROM watchlists
			WHERE owner_key = $1 AND watchlist_name = $2
			ORDER BY added_at ASC
		`, owner, name)
		if err != nil {
			writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		defer rows.Close()
		tickers := []string{}
		for rows.Next() {
			var t string
			if err := rows.Scan(&t); err == nil {
				tickers = append(tickers, t)
			}
		}
		writeJSON(rw, http.StatusOK, map[string]any{"owner": owner, "watchlist": name, "tickers": tickers})

	case http.MethodPost:
		var body struct {
			Ticker string `json:"ticker"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Ticker) == "" {
			writeJSON(rw, http.StatusBadRequest, map[string]string{"error": "ticker required"})
			return
		}
		sym := strings.ToUpper(strings.TrimSpace(body.Ticker))
		_, err := w.db.Exec(r.Context(), `
			INSERT INTO watchlists (owner_key, watchlist_name, ticker)
			VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING
		`, owner, name, sym)
		if err != nil {
			writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(rw, http.StatusCreated, map[string]any{"owner": owner, "watchlist": name, "ticker": sym})

	case http.MethodDelete:
		ticker := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("ticker")))
		if ticker == "" {
			writeJSON(rw, http.StatusBadRequest, map[string]string{"error": "ticker query param required"})
			return
		}
		_, err := w.db.Exec(r.Context(), `
			DELETE FROM watchlists
			WHERE owner_key = $1 AND watchlist_name = $2 AND ticker = $3
		`, owner, name, ticker)
		if err != nil {
			writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(rw, http.StatusOK, map[string]any{"deleted": ticker})

	default:
		writeJSON(rw, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// --- Saved Dashboard Layouts (JSONB) ---

func (w *WorkspaceService) handleLayouts(rw http.ResponseWriter, r *http.Request) {
	owner := getOwner(r)

	switch r.Method {
	case http.MethodGet:
		rows, err := w.db.Query(r.Context(), `
			SELECT name, config_json, is_default, updated_at
			FROM dashboard_layouts
			WHERE owner_key = $1
			ORDER BY is_default DESC, updated_at DESC
		`, owner)
		if err != nil {
			writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		defer rows.Close()

		type layoutOut struct {
			Name      string          `json:"name"`
			Config    json.RawMessage `json:"config"`
			IsDefault bool            `json:"is_default"`
			UpdatedAt time.Time       `json:"updated_at"`
		}
		out := []layoutOut{}
		for rows.Next() {
			var l layoutOut
			if err := rows.Scan(&l.Name, &l.Config, &l.IsDefault, &l.UpdatedAt); err == nil {
				out = append(out, l)
			}
		}
		writeJSON(rw, http.StatusOK, map[string]any{"owner": owner, "layouts": out})

	case http.MethodPut:
		var body struct {
			Name      string          `json:"name"`
			Config    json.RawMessage `json:"config"`
			IsDefault bool            `json:"is_default"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Name) == "" || len(body.Config) == 0 {
			writeJSON(rw, http.StatusBadRequest, map[string]string{"error": "name and config JSON required"})
			return
		}
		if body.IsDefault {
			_, _ = w.db.Exec(r.Context(), `UPDATE dashboard_layouts SET is_default = FALSE WHERE owner_key = $1`, owner)
		}
		_, err := w.db.Exec(r.Context(), `
			INSERT INTO dashboard_layouts (owner_key, name, config_json, is_default, updated_at)
			VALUES ($1, $2, $3, $4, NOW())
			ON CONFLICT (owner_key, name) DO UPDATE SET
				config_json = EXCLUDED.config_json,
				is_default  = EXCLUDED.is_default,
				updated_at  = NOW()
		`, owner, strings.TrimSpace(body.Name), body.Config, body.IsDefault)
		if err != nil {
			writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(rw, http.StatusOK, map[string]any{"status": "saved", "name": body.Name})

	default:
		writeJSON(rw, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// --- Trade Journal & Realized P&L ---

func (w *WorkspaceService) handleJournal(rw http.ResponseWriter, r *http.Request) {
	owner := getOwner(r)

	switch r.Method {
	case http.MethodGet:
		rows, err := w.db.Query(r.Context(), `
			SELECT entry_id, ticker, side, qty, price, thesis, created_at
			FROM trade_journal
			WHERE owner_key = $1
			ORDER BY created_at ASC
		`, owner)
		if err != nil {
			writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		defer rows.Close()

		type entry struct {
			ID        int64     `json:"entry_id"`
			Ticker    string    `json:"ticker"`
			Side      string    `json:"side"`
			Qty       float64   `json:"qty"`
			Price     float64   `json:"price"`
			Thesis    string    `json:"thesis"`
			CreatedAt time.Time `json:"created_at"`
		}
		type pos struct {
			Qty      float64 `json:"qty"`
			AvgCost  float64 `json:"avg_cost"`
			Realized float64 `json:"realized_pnl"`
		}

		entries := []entry{}
		positions := map[string]*pos{}

		for rows.Next() {
			var e entry
			if err := rows.Scan(&e.ID, &e.Ticker, &e.Side, &e.Qty, &e.Price, &e.Thesis, &e.CreatedAt); err != nil {
				continue
			}
			entries = append(entries, e)
			p, ok := positions[e.Ticker]
			if !ok {
				p = &pos{}
				positions[e.Ticker] = p
			}
			if e.Side == "BUY" {
				totalCost := p.Qty*p.AvgCost + e.Qty*e.Price
				p.Qty += e.Qty
				if p.Qty > 0 {
					p.AvgCost = totalCost / p.Qty
				}
			} else if e.Side == "SELL" {
				p.Realized += (e.Price - p.AvgCost) * e.Qty
				p.Qty -= e.Qty
				if p.Qty < 0 {
					p.Qty = 0
				}
			}
		}
		writeJSON(rw, http.StatusOK, map[string]any{
			"owner":     owner,
			"entries":   entries,
			"positions": positions,
		})

	case http.MethodPost:
		var body struct {
			Ticker string  `json:"ticker"`
			Side   string  `json:"side"`
			Qty    float64 `json:"qty"`
			Price  float64 `json:"price"`
			Thesis string  `json:"thesis"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSON(rw, http.StatusBadRequest, map[string]string{"error": "invalid json"})
			return
		}
		side := strings.ToUpper(strings.TrimSpace(body.Side))
		sym := strings.ToUpper(strings.TrimSpace(body.Ticker))
		if sym == "" || (side != "BUY" && side != "SELL") || body.Qty <= 0 || body.Price <= 0 {
			writeJSON(rw, http.StatusBadRequest, map[string]string{"error": "ticker, side (BUY/SELL), positive qty and price required"})
			return
		}
		_, err := w.db.Exec(r.Context(), `
			INSERT INTO trade_journal (owner_key, ticker, side, qty, price, thesis)
			VALUES ($1, $2, $3, $4, $5, $6)
		`, owner, sym, side, body.Qty, body.Price, strings.TrimSpace(body.Thesis))
		if err != nil {
			writeJSON(rw, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(rw, http.StatusCreated, map[string]string{"status": "recorded"})

	default:
		writeJSON(rw, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// --- Cached Global & Company News (RSS -> Postgres) ---

type NewsItem struct {
	Scope       string    `json:"scope"`
	Ticker      string    `json:"ticker,omitempty"`
	Title       string    `json:"title"`
	Source      string    `json:"source"`
	URL         string    `json:"url"`
	PublishedAt time.Time `json:"published_at"`
}

func (w *WorkspaceService) handleNews(rw http.ResponseWriter, r *http.Request) {
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope != "company" {
		scope = "global"
	}
	ticker := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("ticker")))

	// Refresh from RSS if cached items are older than 20 minutes or empty.
	var latest time.Time
	var err error
	if scope == "company" && ticker != "" {
		err = w.db.QueryRow(r.Context(), `SELECT COALESCE(MAX(fetched_at), '1970-01-01'::timestamptz) FROM news_items WHERE scope = 'company' AND ticker = $1`, ticker).Scan(&latest)
	} else {
		err = w.db.QueryRow(r.Context(), `SELECT COALESCE(MAX(fetched_at), '1970-01-01'::timestamptz) FROM news_items WHERE scope = 'global'`).Scan(&latest)
	}
	if err == nil && time.Since(latest) > 20*time.Minute {
		_ = w.refreshNews(r.Context(), scope, ticker)
	}

	var items []NewsItem
	if scope == "company" && ticker != "" {
		rows, qErr := w.db.Query(r.Context(), `
			SELECT scope, COALESCE(ticker,''), title, source, url, published_at
			FROM news_items
			WHERE scope = 'company' AND ticker = $1
			ORDER BY published_at DESC LIMIT 12
		`, ticker)
		if qErr == nil {
			defer rows.Close()
			for rows.Next() {
				var it NewsItem
				if rows.Scan(&it.Scope, &it.Ticker, &it.Title, &it.Source, &it.URL, &it.PublishedAt) == nil {
					items = append(items, it)
				}
			}
		}
	} else {
		rows, qErr := w.db.Query(r.Context(), `
			SELECT scope, COALESCE(ticker,''), title, source, url, published_at
			FROM news_items
			WHERE scope = 'global'
			ORDER BY published_at DESC LIMIT 12
		`)
		if qErr == nil {
			defer rows.Close()
			for rows.Next() {
				var it NewsItem
				if rows.Scan(&it.Scope, &it.Ticker, &it.Title, &it.Source, &it.URL, &it.PublishedAt) == nil {
					items = append(items, it)
				}
			}
		}
	}
	if items == nil {
		items = []NewsItem{}
	}
	writeJSON(rw, http.StatusOK, map[string]any{"scope": scope, "ticker": ticker, "items": items})
}

func (w *WorkspaceService) refreshNews(ctx context.Context, scope, ticker string) error {
	var feedURL, sourceLabel string
	if scope == "company" && ticker != "" {
		feedURL = fmt.Sprintf("https://feeds.finance.yahoo.com/rss/2.0/headline?s=%s&region=US&lang=en-US", ticker)
		sourceLabel = "Yahoo Finance"
	} else {
		feedURL = "https://news.google.com/rss/search?q=stock+market+OR+federal+reserve+OR+central+bank&hl=en-US&gl=US&ceid=US:en"
		sourceLabel = "Google News"
	}

	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, feedURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := w.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return err
	}

	var rss struct {
		Channel struct {
			Items []struct {
				Title   string `xml:"title"`
				Link    string `xml:"link"`
				PubDate string `xml:"pubDate"`
			} `xml:"item"`
		} `xml:"channel"`
	}
	if err := xml.Unmarshal(body, &rss); err != nil {
		return err
	}

	for i, it := range rss.Channel.Items {
		if i >= 12 || strings.TrimSpace(it.Title) == "" || strings.TrimSpace(it.Link) == "" {
			continue
		}
		pub := parseRSSDate(it.PubDate)
		sum := sha256.Sum256([]byte(scope + "|" + ticker + "|" + it.Link))
		dedupe := hex.EncodeToString(sum[:])

		_, _ = w.db.Exec(ctx, `
			INSERT INTO news_items (dedupe_key, scope, ticker, title, source, url, published_at, fetched_at)
			VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6, $7, NOW())
			ON CONFLICT (dedupe_key) DO UPDATE SET fetched_at = NOW()
		`, dedupe, scope, ticker, strings.TrimSpace(it.Title), sourceLabel, strings.TrimSpace(it.Link), pub)
	}
	return nil
}

func parseRSSDate(s string) time.Time {
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, time.RFC822Z, time.RFC822} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return t.UTC()
		}
	}
	return time.Now().UTC()
}
