import os
import time
import pandas as pd
import plotly.graph_objects as go
from plotly.subplots import make_subplots
import requests
import streamlit as st

st.set_page_config(
    page_title="Quant Workspace",
    page_icon="💹",
    layout="wide",
)


def get_secret_or_env(key: str, default: str = "") -> str:
    try:
        if key in st.secrets:
            return str(st.secrets[key]).strip()
    except Exception:
        pass
    return os.getenv(key, default).strip()


API_URL = get_secret_or_env("API_URL", "http://127.0.0.1:8000").rstrip("/")
DEFAULT_OWNER = get_secret_or_env("OWNER_KEY", "heramb")

DEFAULT_PRESETS = {
    "Balanced Workspace": {
        "show_chart": True,
        "show_risk": True,
        "show_company_news": True,
        "show_global_news": True,
        "show_watchlist": True,
        "show_journal": True,
        "indicator": "SMA",
    },
    "Technical Focus": {
        "show_chart": True,
        "show_risk": True,
        "show_company_news": False,
        "show_global_news": False,
        "show_watchlist": True,
        "show_journal": False,
        "indicator": "MACD",
    },
    "News & Catalysts": {
        "show_chart": False,
        "show_risk": True,
        "show_company_news": True,
        "show_global_news": True,
        "show_watchlist": True,
        "show_journal": False,
        "indicator": "RSI",
    },
}

def probe_backend(owner_key: str, timeout_s=(4.0, 10.0)):
    headers = {"X-Owner-Key": owner_key}
    health_ok = False
    ready_ok = False
    db_connected = False
    detail = ""

    try:
        r = requests.get(f"{API_URL}/health", headers=headers, timeout=timeout_s)
        health_ok = r.status_code == 200
        if not health_ok:
            detail = f"/health returned HTTP {r.status_code}"
    except requests.exceptions.RequestException as exc:
        detail = f"/health {exc.__class__.__name__}"

    if health_ok:
        try:
            r = requests.get(f"{API_URL}/readyz", headers=headers, timeout=timeout_s)
            payload = r.json() if r.content else {}
            db_connected = bool(payload.get("db_connected"))
            ready_ok = r.status_code == 200 and db_connected
            if not ready_ok:
                detail = f"/readyz status={payload.get('status', r.status_code)} db_connected={db_connected}"
        except requests.exceptions.RequestException as exc:
            detail = f"/readyz {exc.__class__.__name__}"

    return health_ok, ready_ok, db_connected, detail


@st.fragment(run_every="4s")
def _startup_probe_fragment(owner_key: str, max_wait_s: int = 120):
    started = st.session_state.setdefault("gate_started_at", time.monotonic())
    elapsed = time.monotonic() - started

    h_ok, r_ok, _, detail = probe_backend(owner_key)
    st.session_state["last_gate_probe"] = {
        "h_ok": h_ok,
        "r_ok": r_ok,
        "detail": detail,
        "elapsed": elapsed,
    }

    if h_ok and r_ok:
        st.session_state["backend_ready"] = True
        st.session_state.pop("gate_started_at", None)
        st.rerun(scope="app")

    c1, c2 = st.columns(2)
    c1.metric("/health (Container)", "OK" if h_ok else "Waking")
    c2.metric("/readyz (Neon DB)", "Ready" if r_ok else ("Waiting" if h_ok else "Pending"))
    st.progress(min(1.0, elapsed / max_wait_s))
    st.caption(f"Elapsed: {elapsed:.0f}s / {max_wait_s}s · {detail or 'Waiting for cold start...'}")

    if elapsed >= max_wait_s:
        st.session_state["gate_timed_out"] = True


def render_startup_gate(owner_key: str, max_wait_s: int = 120) -> bool:
    if st.session_state.get("backend_ready"):
        return True

    st.title("💹 Quant Workspace")
    st.caption(f"Owner: `{owner_key}` · Backend: `{API_URL}`")

    with st.status("Waking Render backend & verifying PostgreSQL...", expanded=True):
        if not st.session_state.get("gate_timed_out"):
            _startup_probe_fragment(owner_key, max_wait_s=max_wait_s)
        else:
            last = st.session_state.get("last_gate_probe", {})
            st.warning(f"Timed out after {max_wait_s}s ({last.get('detail', 'unreachable')}).")

    b1, b2 = st.columns(2)
    if b1.button("Retry Health & Readyz Check", type="primary"):
        st.session_state["gate_started_at"] = time.monotonic()
        st.session_state["gate_timed_out"] = False
        st.rerun()
    if b2.button("Open Dashboard Anyway"):
        st.session_state["backend_ready"] = True
        st.rerun()

    return False
def api_request(method: str, path: str, params=None, payload=None, show_badge: bool = False):
    headers = {"X-Owner-Key": st.session_state.get("owner_key", DEFAULT_OWNER)}
    url = f"{API_URL}/{path.lstrip('/')}"
    last_err = None

    for attempt in range(2):
        try:
            t0 = time.perf_counter()
            resp = requests.request(
                method=method,
                url=url,
                params=params,
                json=payload,
                headers=headers,
                timeout=35,
            )
            resp.raise_for_status()
            client_ms = (time.perf_counter() - t0) * 1000
            server_ms = resp.headers.get("X-Elapsed-Ms", "?")
            src = resp.headers.get("X-Data-Source", "-")
            if show_badge:
                st.caption(
                    f"Go API | Client: {client_ms:.0f} ms | Server: {server_ms} ms | Source: {src}"
                )
            return resp.json()
        except requests.exceptions.RequestException as exc:
            last_err = exc
            if attempt == 0:
                st.toast("Waking Render backend (cold start)...", icon="⏳")
                time.sleep(3)

    st.session_state["backend_ready"] = False
    st.session_state["auto_poll_gate"] = False
    st.error(f"API error on `{path}`: {last_err}")
    return None


def fmt_price(val):
    if val is None:
        return "N/A"
    try:
        return f"{float(val):.2f}"
    except (TypeError, ValueError):
        return "N/A"


# --- Sidebar: Workspace, Layouts & Controls ---
st.sidebar.title("Workspace Controls")
owner_input = st.sidebar.text_input("Workspace / Owner Key", value=st.session_state.get("owner_key", DEFAULT_OWNER))
owner_key = owner_input.strip() or "default"
st.session_state["owner_key"] = owner_key

if st.sidebar.button("Recheck Backend (/health & /readyz)"):
    st.session_state["backend_ready"] = False
    st.session_state["auto_poll_gate"] = True
    st.rerun()

if not render_startup_gate(owner_key):
    st.stop()

ticker = st.sidebar.text_input("Active Ticker", value="AAPL").strip().upper() or "AAPL"
watchlist_name = st.sidebar.text_input("Watchlist Name", value="main").strip() or "main"

# Load saved JSONB layouts from Postgres
layouts_resp = api_request("GET", "layouts", params={"owner": st.session_state["owner_key"]})
saved_layouts = {}
if layouts_resp and isinstance(layouts_resp.get("layouts"), list):
    for item in layouts_resp["layouts"]:
        cfg = item.get("config") or {}
        if isinstance(cfg, dict):
            saved_layouts[item["name"]] = cfg

all_presets = {**DEFAULT_PRESETS, **saved_layouts}
preset_names = list(all_presets.keys())
selected_preset = st.sidebar.selectbox("Layout Preset", preset_names)

if "active_cfg" not in st.session_state or st.session_state.get("last_preset") != selected_preset:
    st.session_state["active_cfg"] = dict(DEFAULT_PRESETS["Balanced Workspace"])
    st.session_state["active_cfg"].update(all_presets[selected_preset])
    st.session_state["last_preset"] = selected_preset

cfg = st.session_state["active_cfg"]

st.sidebar.markdown("**Tiles**")
cfg["show_chart"] = st.sidebar.checkbox("Price & Indicator Chart", value=cfg.get("show_chart", True))
cfg["show_risk"] = st.sidebar.checkbox("Risk Strip", value=cfg.get("show_risk", True))
cfg["show_company_news"] = st.sidebar.checkbox("Company News", value=cfg.get("show_company_news", True))
cfg["show_global_news"] = st.sidebar.checkbox("Global Macro News", value=cfg.get("show_global_news", True))
cfg["show_watchlist"] = st.sidebar.checkbox("Watchlist", value=cfg.get("show_watchlist", True))
cfg["show_journal"] = st.sidebar.checkbox("Trade Journal", value=cfg.get("show_journal", True))

indicator_options = ["SMA", "BBands", "MACD", "RSI"]
cur_ind = cfg.get("indicator", "SMA")
if cur_ind not in indicator_options:
    cur_ind = "SMA"
cfg["indicator"] = st.sidebar.selectbox("Indicator", indicator_options, index=indicator_options.index(cur_ind))

save_name = st.sidebar.text_input("Save Layout As", value=selected_preset)
if st.sidebar.button("Save Layout to DB"):
    res = api_request(
        "PUT",
        "layouts",
        params={"owner": st.session_state["owner_key"]},
        payload={"name": save_name.strip() or "Custom", "config": cfg, "is_default": False},
    )
    if res:
        st.sidebar.success("Layout saved.")

# --- Header ---
st.title("💹 Quant Workspace")
st.caption(f"Owner: `{st.session_state['owner_key']}` · Backend: `{API_URL}`")

# --- Risk Strip ---
if cfg["show_risk"]:
    risk = api_request("GET", f"analytics/{ticker}/risk", show_badge=True)
    if risk:
        c1, c2, c3, c4 = st.columns(4)
        c1.metric("Active Ticker", risk.get("ticker", ticker))
        c2.metric("Ann. Volatility", f"{risk.get('ann_vol', 0) * 100:.1f}%")
        c3.metric("Max Drawdown", f"{risk.get('max_drawdown', 0) * 100:.1f}%")
        c4.metric("Sharpe Proxy", fmt_price(risk.get("sharpe_proxy")))

# --- Main Grid: Chart + Watchlist ---
col_main, col_side = st.columns([2.4, 1])

with col_main:
    if cfg["show_chart"]:
        hist_resp = api_request("GET", f"stocks/{ticker}/history")
        if hist_resp and hist_resp.get("history"):
            df = pd.DataFrame(hist_resp["history"])
            df["Date"] = pd.to_datetime(df["Date"])
            df = df.sort_values("Date")

            ind = cfg["indicator"]
            if ind == "SMA":
                win = st.slider("SMA Window", 5, 200, 20, 5)
                sma_resp = api_request("GET", f"technicals/{ticker}/sma", params={"window": win})
                fig = go.Figure()
                fig.add_trace(go.Candlestick(
                    x=df["Date"], open=df["Open"], high=df["High"], low=df["Low"], close=df["Close"], name="OHLC"
                ))
                if sma_resp and sma_resp.get("sma"):
                    s_df = pd.Series(sma_resp["sma"]).reset_index()
                    s_df.columns = ["Date", "SMA"]
                    s_df["Date"] = pd.to_datetime(s_df["Date"])
                    fig.add_trace(go.Scatter(x=s_df["Date"], y=s_df["SMA"], mode="lines", name=f"SMA {win}"))
                fig.update_layout(title=f"{ticker} Candlestick + SMA", xaxis_rangeslider_visible=False, height=460)
                st.plotly_chart(fig, use_container_width=True)

            elif ind == "BBands":
                win = st.slider("BBands Window", 5, 50, 20, 1)
                num_std = st.slider("Std Dev", 1, 4, 2, 1)
                bb_resp = api_request("GET", f"technicals/{ticker}/bbands", params={"window": win, "num_std": num_std})
                fig = go.Figure()
                fig.add_trace(go.Scatter(x=df["Date"], y=df["Close"], mode="lines", name="Close"))
                if bb_resp and bb_resp.get("bands"):
                    b_df = pd.DataFrame.from_dict(bb_resp["bands"], orient="index")
                    b_df.index = pd.to_datetime(b_df.index)
                    b_df = b_df.sort_index()
                    fig.add_trace(go.Scatter(x=b_df.index, y=b_df["Upper_Band"], mode="lines", name="Upper"))
                    fig.add_trace(go.Scatter(x=b_df.index, y=b_df["Middle_Band"], mode="lines", name="Middle", line=dict(dash="dash")))
                    fig.add_trace(go.Scatter(x=b_df.index, y=b_df["Lower_Band"], mode="lines", name="Lower", fill="tonexty"))
                fig.update_layout(title=f"{ticker} Bollinger Bands", height=460)
                st.plotly_chart(fig, use_container_width=True)

            elif ind == "MACD":
                macd_resp = api_request("GET", f"technicals/{ticker}/macd", params={"fast": 12, "slow": 26, "signal": 9})
                fig = make_subplots(rows=2, cols=1, shared_xaxes=True, row_heights=[0.68, 0.32])
                fig.add_trace(go.Scatter(x=df["Date"], y=df["Close"], mode="lines", name="Close"), row=1, col=1)
                if macd_resp and macd_resp.get("macd"):
                    m_df = pd.DataFrame.from_dict(macd_resp["macd"], orient="index")
                    m_df.index = pd.to_datetime(m_df.index)
                    m_df = m_df.sort_index()
                    fig.add_trace(go.Scatter(x=m_df.index, y=m_df["MACD_Line"], mode="lines", name="MACD"), row=2, col=1)
                    fig.add_trace(go.Scatter(x=m_df.index, y=m_df["Signal_Line"], mode="lines", name="Signal"), row=2, col=1)
                    fig.add_trace(go.Bar(x=m_df.index, y=m_df["Histogram"], name="Hist"), row=2, col=1)
                fig.update_layout(title=f"{ticker} Price & MACD", height=480)
                st.plotly_chart(fig, use_container_width=True)

            elif ind == "RSI":
                win = st.slider("RSI Window", 5, 50, 14, 1)
                rsi_resp = api_request("GET", f"technicals/{ticker}/rsi", params={"window": win})
                fig = make_subplots(rows=2, cols=1, shared_xaxes=True, row_heights=[0.68, 0.32])
                fig.add_trace(go.Scatter(x=df["Date"], y=df["Close"], mode="lines", name="Close"), row=1, col=1)
                if rsi_resp and rsi_resp.get("rsi"):
                    r_df = pd.Series(rsi_resp["rsi"]).reset_index()
                    r_df.columns = ["Date", "RSI"]
                    r_df["Date"] = pd.to_datetime(r_df["Date"])
                    fig.add_trace(go.Scatter(x=r_df["Date"], y=r_df["RSI"], mode="lines", name="RSI"), row=2, col=1)
                    fig.add_hline(y=70, line_dash="dash", row=2, col=1)
                    fig.add_hline(y=30, line_dash="dash", row=2, col=1)
                fig.update_yaxes(range=[0, 100], row=2, col=1)
                fig.update_layout(title=f"{ticker} Price & RSI", height=480)
                st.plotly_chart(fig, use_container_width=True)

with col_side:
    if cfg["show_watchlist"]:
        st.subheader(f"Watchlist: {watchlist_name}")
        wl_resp = api_request("GET", f"watchlists/{watchlist_name}", params={"owner": st.session_state["owner_key"]})
        tickers = (wl_resp or {}).get("tickers", [])
        if tickers:
            st.write(", ".join(f"`{t}`" for t in tickers))
        else:
            st.caption("No tickers saved yet.")

        new_sym = st.text_input("Add Ticker", placeholder="NVDA").strip().upper()
        c_add, c_batch = st.columns(2)
        if c_add.button("Add") and new_sym:
            if api_request("POST", f"watchlists/{watchlist_name}", params={"owner": st.session_state["owner_key"]}, payload={"ticker": new_sym}):
                st.rerun()
        if c_batch.button("Batch Sync") and tickers:
            sync_res = api_request("POST", "ingest/batch", payload={"tickers": tickers, "range": "1y"})
            if sync_res:
                st.json(sync_res.get("results", {}))

# --- News Tiles ---
n1, n2 = st.columns(2)
if cfg["show_company_news"]:
    with n1:
        st.subheader(f"Company News · {ticker}")
        comp_news = api_request("GET", "news", params={"scope": "company", "ticker": ticker})
        for item in (comp_news or {}).get("items", [])[:6]:
            st.markdown(f"- [{item['title']}]({item['url']}) · *{item['source']}*")

if cfg["show_global_news"]:
    with n2:
        st.subheader("Global Macro News")
        glob_news = api_request("GET", "news", params={"scope": "global"})
        for item in (glob_news or {}).get("items", [])[:6]:
            st.markdown(f"- [{item['title']}]({item['url']}) · *{item['source']}*")

# --- Trade Journal ---
if cfg["show_journal"]:
    st.subheader("Trade & Thesis Journal")
    with st.form("journal_form", clear_on_submit=True):
        jc1, jc2, jc3, jc4, jc5 = st.columns([1, 1, 1, 1.2, 2.5])
        j_ticker = jc1.text_input("Symbol", value=ticker)
        j_side = jc2.selectbox("Side", ["BUY", "SELL"])
        j_qty = jc3.number_input("Qty", min_value=0.1, value=1.0, step=0.5)
        j_price = jc4.number_input("Price", min_value=0.01, value=100.0, step=1.0)
        j_thesis = jc5.text_input("Thesis / Note", placeholder="Breakout above 20-DMA")
        submitted = st.form_submit_button("Log Trade")
        if submitted:
            res = api_request(
                "POST",
                "journal",
                params={"owner": st.session_state["owner_key"]},
                payload={"ticker": j_ticker, "side": j_side, "qty": j_qty, "price": j_price, "thesis": j_thesis},
            )
            if res:
                st.success("Trade persisted to PostgreSQL.")
                st.rerun()

    j_resp = api_request("GET", "journal", params={"owner": st.session_state["owner_key"]})
    if j_resp:
        positions = j_resp.get("positions", {})
        if positions:
            st.dataframe(pd.DataFrame.from_dict(positions, orient="index"), use_container_width=True)
        entries = j_resp.get("entries", [])
        if entries:
            with st.expander("Recent Entries"):
                st.dataframe(pd.DataFrame(entries), use_container_width=True)