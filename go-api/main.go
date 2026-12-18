package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type rateBucket struct {
	tokens     float64
	lastRefill time.Time
}

type App struct {
	db        *pgxpool.Pool
	market    *MarketService
	workspace *WorkspaceService
	logger    *slog.Logger
	startTime time.Time

	mu        sync.RWMutex
	reqsTotal uint64
	buckets   map[string]*rateBucket
}

type timingWriter struct {
	http.ResponseWriter
	start       time.Time
	wroteHeader bool
}

func (tw *timingWriter) setElapsedHeader() {
	if tw.Header().Get("X-Elapsed-Ms") == "" {
		elapsedMs := time.Since(tw.start).Milliseconds()
		tw.Header().Set("X-Elapsed-Ms", strconv.FormatInt(elapsedMs, 10))
	}
}

func (tw *timingWriter) WriteHeader(code int) {
	if !tw.wroteHeader {
		tw.setElapsedHeader()
		tw.wroteHeader = true
	}
	tw.ResponseWriter.WriteHeader(code)
}

func (tw *timingWriter) Write(b []byte) (int, error) {
	if !tw.wroteHeader {
		tw.setElapsedHeader()
		tw.wroteHeader = true
	}
	return tw.ResponseWriter.Write(b)
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		logger.Error("DATABASE_URL is missing in env")
		os.Exit(1)
	}

	pool, err := openDB(ctx, dbURL)
	if err != nil {
		logger.Error("failed to connect to postgres", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := runSchema(ctx, pool, "schema.sql"); err != nil {
		logger.Error("failed to apply schema.sql", "err", err)
		os.Exit(1)
	}

	app := &App{
		db:        pool,
		market:    NewMarketService(pool),
		workspace: NewWorkspaceService(pool),
		logger:    logger,
		startTime: time.Now(),
		buckets:   make(map[string]*rateBucket),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", app.handleRoot)
	mux.HandleFunc("/health", app.handleHealth)
	mux.HandleFunc("/readyz", app.handleReadyz)
	mux.HandleFunc("/metrics", app.handleMetrics)
	mux.HandleFunc("/stocks/", app.market.handleStocks)
	mux.HandleFunc("/technicals/", app.market.handleTechnicals)
	mux.HandleFunc("/analytics/", app.market.handleRisk)
	mux.HandleFunc("/ingest/batch", app.market.handleBatchIngest)
	mux.HandleFunc("/watchlists/", app.workspace.handleWatchlists)
	mux.HandleFunc("/layouts", app.workspace.handleLayouts)
	mux.HandleFunc("/journal", app.workspace.handleJournal)
	mux.HandleFunc("/news", app.workspace.handleNews)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8000"
	}

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           app.withMiddleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		logger.Info("quant workspace api running", "port", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server exited with error", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

func (a *App) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID := r.Header.Get("X-Request-ID")
		if reqID == "" {
			reqID = fmt.Sprintf("req-%d", time.Now().UnixNano())
		}
		w.Header().Set("X-Request-ID", reqID)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Owner-Key, X-Request-ID")
		w.Header().Set("Access-Control-Expose-Headers", "X-Elapsed-Ms, X-Request-ID, X-Data-Source")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		tw := &timingWriter{ResponseWriter: w, start: start}

		defer func() {
			if rec := recover(); rec != nil {
				a.logger.Error("panic recovered", "req_id", reqID, "panic", rec)
				writeJSON(tw, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			}
		}()

		ip := clientIP(r)
		if !a.allowRate(ip) {
			writeJSON(tw, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
			return
		}

		a.mu.Lock()
		a.reqsTotal++
		a.mu.Unlock()

		next.ServeHTTP(tw, r)
		tw.setElapsedHeader()

		elapsedMs, _ := strconv.ParseInt(tw.Header().Get("X-Elapsed-Ms"), 10, 64)
		a.logger.Info("http_done", "req_id", reqID, "method", r.Method, "path", r.URL.Path, "ms", elapsedMs)
	})
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	if host, _, ok := strings.Cut(r.RemoteAddr, ":"); ok {
		return host
	}
	return r.RemoteAddr
}

func (a *App) allowRate(ip string) bool {
	const burst = 60.0
	const ratePerSec = 2.0
	now := time.Now()

	a.mu.Lock()
	defer a.mu.Unlock()

	b, ok := a.buckets[ip]
	if !ok {
		a.buckets[ip] = &rateBucket{tokens: burst - 1, lastRefill: now}
		return true
	}
	elapsed := now.Sub(b.lastRefill).Seconds()
	b.tokens = math.Min(burst, b.tokens+elapsed*ratePerSec)
	b.lastRefill = now
	if b.tokens < 1 {
		return false
	}
	b.tokens -= 1
	return true
}

func (a *App) handleRoot(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"service": "quant-workspace-api", "status": "ok"})
}

func (a *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"uptime_sec": int(time.Since(a.startTime).Seconds()),
	})
}

func (a *App) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	dbOK := a.db.Ping(ctx) == nil
	code := http.StatusOK
	status := "ready"
	if !dbOK {
		code = http.StatusServiceUnavailable
		status = "degraded"
	}
	writeJSON(w, code, map[string]any{"status": status, "db_connected": dbOK})
}

func (a *App) handleMetrics(w http.ResponseWriter, r *http.Request) {
	stat := a.db.Stat()
	cacheHits, dbFallbacks, cachedSeries := a.market.Stats()

	a.mu.RLock()
	reqs := a.reqsTotal
	a.mu.RUnlock()

	writeJSON(w, http.StatusOK, map[string]any{
		"requests_total": reqs,
		"cache_hits":     cacheHits,
		"db_fallbacks":   dbFallbacks,
		"cached_series":  cachedSeries,
		"db_total_conns": stat.TotalConns(),
		"db_idle_conns":  stat.IdleConns(),
		"uptime_sec":     int(time.Since(a.startTime).Seconds()),
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
