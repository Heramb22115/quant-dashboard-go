package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type Candle struct {
	Date   string  `json:"Date"`
	Open   float64 `json:"Open"`
	High   float64 `json:"High"`
	Low    float64 `json:"Low"`
	Close  float64 `json:"Close"`
	Volume int64   `json:"Volume"`
}

type marketCacheEntry struct {
	candles   []Candle
	expiresAt time.Time
}

type MarketService struct {
	db          *pgxpool.Pool
	httpClient  *http.Client
	ttl         time.Duration
	mu          sync.RWMutex
	cache       map[string]marketCacheEntry
	cacheHits   uint64
	dbFallbacks uint64
}

func NewMarketService(db *pgxpool.Pool) *MarketService {
	return &MarketService{
		db:         db,
		httpClient: &http.Client{Timeout: 12 * time.Second},
		ttl:        15 * time.Minute,
		cache:      make(map[string]marketCacheEntry),
	}
}

func (m *MarketService) Stats() (cacheHits uint64, dbFallbacks uint64, cachedSeries int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cacheHits, m.dbFallbacks, len(m.cache)
}

func (m *MarketService) GetCandles(ctx context.Context, ticker, rangeStr string) ([]Candle, string, error) {
	sym := strings.ToUpper(strings.TrimSpace(ticker))
	if sym == "" {
		return nil, "NONE", errors.New("ticker is required")
	}
	if rangeStr == "" {
		rangeStr = "1y"
	}

	key := sym + ":" + rangeStr
	now := time.Now()

	m.mu.RLock()
	entry, ok := m.cache[key]
	m.mu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		m.mu.Lock()
		m.cacheHits++
		m.mu.Unlock()
		return entry.candles, "MEMORY", nil
	}

	start := time.Now()
	candles, err := m.fetchYahoo(ctx, sym, rangeStr)
	if err != nil || len(candles) == 0 {
		dbCandles, dbErr := m.readCandlesFromDB(ctx, sym, 400)
		if dbErr == nil && len(dbCandles) > 0 {
			m.mu.Lock()
			m.dbFallbacks++
			m.mu.Unlock()
			return dbCandles, "DB", nil
		}
		errMsg := "no candles"
		if err != nil {
			errMsg = err.Error()
		}
		_ = m.logRun(ctx, sym, "error", 0, time.Since(start).Milliseconds(), errMsg)
		return nil, "MISS", errors.New(errMsg)
	}

	upserted, upErr := m.upsertCandles(ctx, sym, candles)
	if upErr == nil {
		_ = m.logRun(ctx, sym, "ok", upserted, time.Since(start).Milliseconds(), "")
	}

	m.mu.Lock()
	m.cache[key] = marketCacheEntry{candles: candles, expiresAt: now.Add(m.ttl)}
	m.mu.Unlock()

	return candles, "LIVE", nil
}

func (m *MarketService) fetchYahoo(ctx context.Context, ticker, rangeStr string) ([]Candle, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	url := fmt.Sprintf("https://query1.finance.yahoo.com/v8/finance/chart/%s?range=%s&interval=1d", ticker, rangeStr)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")

	resp, err := m.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("yahoo status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var raw struct {
		Chart struct {
			Result []struct {
				Timestamp  []int64 `json:"timestamp"`
				Indicators struct {
					Quote []struct {
						Open   []*float64 `json:"open"`
						High   []*float64 `json:"high"`
						Low    []*float64 `json:"low"`
						Close  []*float64 `json:"close"`
						Volume []*int64   `json:"volume"`
					} `json:"quote"`
				} `json:"indicators"`
			} `json:"result"`
		} `json:"chart"`
	}
	if err := json.Unmarshal(body, &raw); err != nil || len(raw.Chart.Result) == 0 || len(raw.Chart.Result[0].Indicators.Quote) == 0 {
		return nil, errors.New("unexpected yahoo payload")
	}

	res := raw.Chart.Result[0]
	q := res.Indicators.Quote[0]
	candles := make([]Candle, 0, len(res.Timestamp))
	for i, ts := range res.Timestamp {
		if i >= len(q.Close) || q.Close[i] == nil || math.IsNaN(*q.Close[i]) || math.IsInf(*q.Close[i], 0) {
			continue
		}
		c := *q.Close[i]
		o := fFallback(q.Open, i, c)
		h := fFallback(q.High, i, c)
		l := fFallback(q.Low, i, c)
		v := iFallback(q.Volume, i, 0)
		candles = append(candles, Candle{
			Date:   time.Unix(ts, 0).UTC().Format("2006-01-02"),
			Open:   o,
			High:   h,
			Low:    l,
			Close:  c,
			Volume: v,
		})
	}
	return candles, nil
}

func (m *MarketService) upsertCandles(ctx context.Context, ticker string, candles []Candle) (int, error) {
	if len(candles) == 0 {
		return 0, nil
	}
	dates := make([]string, len(candles))
	opens := make([]float64, len(candles))
	highs := make([]float64, len(candles))
	lows := make([]float64, len(candles))
	closes := make([]float64, len(candles))
	vols := make([]int64, len(candles))
	for i, c := range candles {
		dates[i] = c.Date
		opens[i] = c.Open
		highs[i] = c.High
		lows[i] = c.Low
		closes[i] = c.Close
		vols[i] = c.Volume
	}

	_, err := m.db.Exec(ctx, `
		INSERT INTO ohlcv_bars (ticker, trade_date, open_price, high_price, low_price, close_price, volume)
		SELECT $1, d::date, o, h, l, c, v
		FROM unnest($2::text[], $3::float8[], $4::float8[], $5::float8[], $6::float8[], $7::int8[]) AS t(d,o,h,l,c,v)
		ON CONFLICT (ticker, trade_date) DO UPDATE SET
			open_price  = EXCLUDED.open_price,
			high_price  = EXCLUDED.high_price,
			low_price   = EXCLUDED.low_price,
			close_price = EXCLUDED.close_price,
			volume      = EXCLUDED.volume,
			updated_at  = NOW()
	`, ticker, dates, opens, highs, lows, closes, vols)
	if err != nil {
		return 0, err
	}
	return len(candles), nil
}

func (m *MarketService) readCandlesFromDB(ctx context.Context, ticker string, limit int) ([]Candle, error) {
	rows, err := m.db.Query(ctx, `
		SELECT to_char(trade_date, 'YYYY-MM-DD'), open_price, high_price, low_price, close_price, volume
		FROM ohlcv_bars
		WHERE ticker = $1
		ORDER BY trade_date ASC
		LIMIT $2
	`, ticker, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Candle
	for rows.Next() {
		var c Candle
		if err := rows.Scan(&c.Date, &c.Open, &c.High, &c.Low, &c.Close, &c.Volume); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (m *MarketService) logRun(ctx context.Context, ticker, status string, rows int, ms int64, errMsg string) error {
	_, err := m.db.Exec(ctx, `
		INSERT INTO ingestion_runs (ticker, status, rows_upserted, duration_ms, error_msg)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''))
	`, ticker, status, rows, ms, errMsg)
	return err
}

func (m *MarketService) handleStocks(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case strings.HasSuffix(p, "/history"):
		ticker := strings.ToUpper(strings.Trim(strings.TrimSuffix(strings.TrimPrefix(p, "/stocks/"), "/history"), "/"))
		candles, src, err := m.GetCandles(r.Context(), ticker, "1y")
		if err != nil || len(candles) == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"detail": "No historical data"})
			return
		}
		w.Header().Set("X-Data-Source", src)
		writeJSON(w, http.StatusOK, map[string]any{"ticker": ticker, "source": src, "history": candles})

	case strings.HasSuffix(p, "/info"):
		ticker := strings.ToUpper(strings.Trim(strings.TrimSuffix(strings.TrimPrefix(p, "/stocks/"), "/info"), "/"))
		candles, src, err := m.GetCandles(r.Context(), ticker, "5d")
		if err != nil || len(candles) == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"detail": "Info not found"})
			return
		}
		last := candles[len(candles)-1]
		w.Header().Set("X-Data-Source", src)
		writeJSON(w, http.StatusOK, map[string]any{
			"ticker": ticker,
			"info": map[string]any{
				"longName":            ticker,
				"symbol":              ticker,
				"sector":              "Equities",
				"industry":            "Go + Postgres Feed",
				"marketCap":           nil,
				"lastClose":           last.Close,
				"longBusinessSummary": "Cached in memory with Neon/PostgreSQL fallback and run logging.",
			},
		})
	default:
		http.NotFound(w, r)
	}
}

func (m *MarketService) handleTechnicals(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	q := r.URL.Query()

	switch {
	case strings.HasSuffix(p, "/sma"):
		ticker := strings.ToUpper(strings.Trim(strings.TrimSuffix(strings.TrimPrefix(p, "/technicals/"), "/sma"), "/"))
		win, _ := strconv.Atoi(q.Get("window"))
		if win <= 0 {
			win = 20
		}
		candles, src, err := m.GetCandles(r.Context(), ticker, "2y")
		if err != nil || len(candles) == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"detail": "No SMA data"})
			return
		}
		w.Header().Set("X-Data-Source", src)
		writeJSON(w, http.StatusOK, map[string]any{"ticker": ticker, "sma": calcSMA(candles, win)})

	case strings.HasSuffix(p, "/bbands"):
		ticker := strings.ToUpper(strings.Trim(strings.TrimSuffix(strings.TrimPrefix(p, "/technicals/"), "/bbands"), "/"))
		win, _ := strconv.Atoi(q.Get("window"))
		if win <= 0 {
			win = 20
		}
		numStd, _ := strconv.ParseFloat(q.Get("num_std"), 64)
		if numStd <= 0 {
			numStd = 2
		}
		candles, src, err := m.GetCandles(r.Context(), ticker, "2y")
		if err != nil || len(candles) == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"detail": "No BBands data"})
			return
		}
		w.Header().Set("X-Data-Source", src)
		writeJSON(w, http.StatusOK, map[string]any{"ticker": ticker, "bands": calcBBands(candles, win, numStd)})

	case strings.HasSuffix(p, "/macd"):
		ticker := strings.ToUpper(strings.Trim(strings.TrimSuffix(strings.TrimPrefix(p, "/technicals/"), "/macd"), "/"))
		fast, _ := strconv.Atoi(q.Get("fast"))
		slow, _ := strconv.Atoi(q.Get("slow"))
		sig, _ := strconv.Atoi(q.Get("signal"))
		if fast <= 0 {
			fast = 12
		}
		if slow <= 0 {
			slow = 26
		}
		if sig <= 0 {
			sig = 9
		}
		candles, src, err := m.GetCandles(r.Context(), ticker, "2y")
		if err != nil || len(candles) == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"detail": "No MACD data"})
			return
		}
		w.Header().Set("X-Data-Source", src)
		writeJSON(w, http.StatusOK, map[string]any{"ticker": ticker, "macd": calcMACD(candles, fast, slow, sig)})

	case strings.HasSuffix(p, "/rsi"):
		ticker := strings.ToUpper(strings.Trim(strings.TrimSuffix(strings.TrimPrefix(p, "/technicals/"), "/rsi"), "/"))
		win, _ := strconv.Atoi(q.Get("window"))
		if win <= 0 {
			win = 14
		}
		candles, src, err := m.GetCandles(r.Context(), ticker, "2y")
		if err != nil || len(candles) == 0 {
			writeJSON(w, http.StatusNotFound, map[string]string{"detail": "No RSI data"})
			return
		}
		w.Header().Set("X-Data-Source", src)
		writeJSON(w, http.StatusOK, map[string]any{"ticker": ticker, "rsi": calcRSI(candles, win)})

	default:
		http.NotFound(w, r)
	}
}

func (m *MarketService) handleBatchIngest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	var req struct {
		Tickers []string `json:"tickers"`
		Range   string   `json:"range"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Tickers) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "tickers array required"})
		return
	}
	if req.Range == "" {
		req.Range = "1y"
	}

	// Bounded worker pool so free-tier outbound requests don't spike.
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	var mu sync.Mutex
	results := make(map[string]string, len(req.Tickers))

	for _, t := range req.Tickers {
		sym := strings.ToUpper(strings.TrimSpace(t))
		if sym == "" {
			continue
		}
		wg.Add(1)
		go func(symbol string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			candles, src, err := m.GetCandles(r.Context(), symbol, req.Range)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				results[symbol] = "error: " + err.Error()
				return
			}
			results[symbol] = fmt.Sprintf("ok (%d rows, %s)", len(candles), src)
		}(sym)
	}
	wg.Wait()

	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (m *MarketService) handleRisk(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/risk") {
		http.NotFound(w, r)
		return
	}
	ticker := strings.ToUpper(strings.Trim(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/analytics/"), "/risk"), "/"))
	candles, src, err := m.GetCandles(r.Context(), ticker, "1y")
	if err != nil || len(candles) < 2 {
		writeJSON(w, http.StatusNotFound, map[string]string{"detail": "Not enough data for risk metrics"})
		return
	}

	rets := make([]float64, 0, len(candles)-1)
	peak := candles[0].Close
	maxDD := 0.0
	for i := 1; i < len(candles); i++ {
		if candles[i].Close > peak {
			peak = candles[i].Close
		}
		if dd := (peak - candles[i].Close) / peak; dd > maxDD {
			maxDD = dd
		}
		rets = append(rets, (candles[i].Close-candles[i-1].Close)/candles[i-1].Close)
	}

	var sum, sq float64
	for _, x := range rets {
		sum += x
	}
	mean := sum / float64(len(rets))
	for _, x := range rets {
		d := x - mean
		sq += d * d
	}
	volAnn := math.Sqrt(sq/float64(len(rets))) * math.Sqrt(252)
	sharpeProxy := 0.0
	if volAnn > 0 {
		sharpeProxy = (mean * 252) / volAnn
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ticker":       ticker,
		"source":       src,
		"ann_vol":      volAnn,
		"max_drawdown": maxDD,
		"sharpe_proxy": sharpeProxy,
	})
}

func calcSMA(candles []Candle, window int) map[string]*float64 {
	out := make(map[string]*float64, len(candles))
	var sum float64
	for i, c := range candles {
		sum += c.Close
		if i >= window {
			sum -= candles[i-window].Close
		}
		if i+1 < window {
			out[c.Date] = nil
		} else {
			v := sum / float64(window)
			out[c.Date] = &v
		}
	}
	return out
}

type bandPoint struct {
	MiddleBand *float64 `json:"Middle_Band"`
	UpperBand  *float64 `json:"Upper_Band"`
	LowerBand  *float64 `json:"Lower_Band"`
}

func calcBBands(candles []Candle, window int, numStd float64) map[string]bandPoint {
	out := make(map[string]bandPoint, len(candles))
	for i, c := range candles {
		if i+1 < window {
			out[c.Date] = bandPoint{}
			continue
		}
		var sum, sq float64
		for j := i - window + 1; j <= i; j++ {
			sum += candles[j].Close
		}
		mean := sum / float64(window)
		for j := i - window + 1; j <= i; j++ {
			d := candles[j].Close - mean
			sq += d * d
		}
		sd := math.Sqrt(sq / float64(window))
		u, l, m := mean+numStd*sd, mean-numStd*sd, mean
		out[c.Date] = bandPoint{MiddleBand: &m, UpperBand: &u, LowerBand: &l}
	}
	return out
}

type macdPoint struct {
	MACDLine   float64 `json:"MACD_Line"`
	SignalLine float64 `json:"Signal_Line"`
	Histogram  float64 `json:"Histogram"`
}

func calcEMA(values []float64, period int) []float64 {
	out := make([]float64, len(values))
	if len(values) == 0 {
		return out
	}
	k := 2.0 / float64(period+1)
	out[0] = values[0]
	for i := 1; i < len(values); i++ {
		out[i] = values[i]*k + out[i-1]*(1-k)
	}
	return out
}

func calcMACD(candles []Candle, fast, slow, signal int) map[string]macdPoint {
	closes := make([]float64, len(candles))
	for i, c := range candles {
		closes[i] = c.Close
	}
	fastEMA := calcEMA(closes, fast)
	slowEMA := calcEMA(closes, slow)
	macdLine := make([]float64, len(closes))
	for i := range closes {
		macdLine[i] = fastEMA[i] - slowEMA[i]
	}
	sigLine := calcEMA(macdLine, signal)

	out := make(map[string]macdPoint, len(candles))
	for i, c := range candles {
		out[c.Date] = macdPoint{
			MACDLine:   macdLine[i],
			SignalLine: sigLine[i],
			Histogram:  macdLine[i] - sigLine[i],
		}
	}
	return out
}

func calcRSI(candles []Candle, window int) map[string]*float64 {
	out := make(map[string]*float64, len(candles))
	var gains, losses []float64
	for i, c := range candles {
		if i == 0 {
			out[c.Date] = nil
			continue
		}
		diff := c.Close - candles[i-1].Close
		if diff > 0 {
			gains = append(gains, diff)
			losses = append(losses, 0)
		} else {
			gains = append(gains, 0)
			losses = append(losses, -diff)
		}
		start := len(gains) - window
		if start < 0 {
			start = 0
		}
		var avgG, avgL float64
		for j := start; j < len(gains); j++ {
			avgG += gains[j]
			avgL += losses[j]
		}
		n := float64(len(gains) - start)
		avgG /= n
		avgL /= n
		val := 100.0
		if avgL > 0 {
			val = 100.0 - (100.0 / (1.0 + avgG/avgL))
		}
		out[c.Date] = &val
	}
	return out
}

func fFallback(arr []*float64, i int, fb float64) float64 {
	if i < len(arr) && arr[i] != nil && !math.IsNaN(*arr[i]) && !math.IsInf(*arr[i], 0) {
		return *arr[i]
	}
	return fb
}

func iFallback(arr []*int64, i int, fb int64) int64 {
	if i < len(arr) && arr[i] != nil {
		return *arr[i]
	}
	return fb
}
