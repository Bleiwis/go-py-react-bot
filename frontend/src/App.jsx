import { useEffect, useMemo, useRef, useState } from 'react';
import OrderForm from './components/OrderForm';
import PositionPanel from './components/PositionPanel';
import TradeHistory from './components/TradeHistory';
import TradingViewChart from './components/TradingViewChart';
import OrdersPanel from './components/OrdersPanel';
import BacktestSummaryPanel from './components/BacktestSummaryPanel';
import OrderBookPanel from './components/OrderBookPanel';
import { useBotStore } from './store/useBotStore';


function App() {
  const [orderBusy, setOrderBusy] = useState(false);
  const logsBodyRef = useRef(null);

  const {
    symbol,
    bids,
    asks,
    logs,
    wsStatus,
    isSimulated,
    isStopped,
    riskThreshold,
    capital,
    latencyMs,
    position,
    realizedPnl,
    unrealizedPnl,
    trades,
    orders,
    priceSeries,
    backtestDone,
    backtestSummary,
    setWsStatus,
    applyTelemetry,
    addOrder,
    addSystemLog,
    applyManualSpotOrder,
  } = useBotStore();

  const [inputSymbol, setInputSymbol] = useState('');
  const [inputCapital, setInputCapital] = useState('');

  useEffect(() => {
    if (symbol && !inputSymbol) {
      setInputSymbol(symbol);
    }
  }, [symbol, inputSymbol]);

  useEffect(() => {
    if (capital !== undefined && !inputCapital) {
      setInputCapital(String(capital));
    }
  }, [capital, inputCapital]);

  const midPrice = useMemo(() => {
    const bestBid = bids[0]?.[0] || 0;
    const bestAsk = asks[0]?.[0] || 0;
    if (!bestBid || !bestAsk) return 0;
    return (bestBid + bestAsk) / 2;
  }, [bids, asks]);

  useEffect(() => {
    const wsUrl = `ws://${window.location.hostname}:8080/ws`;
    const ws = new WebSocket(wsUrl);

    ws.onopen = () => setWsStatus('CONNECTED');
    ws.onclose = () => setWsStatus('DISCONNECTED');
    ws.onerror = () => setWsStatus('ERROR');

    ws.onmessage = (event) => {
      try {
        const payload = JSON.parse(event.data);
        applyTelemetry(payload);
      } catch (error) {
        addSystemLog(`Failed to parse telemetry payload: ${String(error)}`);
      }
    };

    return () => ws.close();
  }, [setWsStatus, applyTelemetry, addSystemLog]);

  useEffect(() => {
    if (logsBodyRef.current) {
      logsBodyRef.current.scrollTop = logsBodyRef.current.scrollHeight;
    }
  }, [logs]);

  const updateConfig = async (updates) => {
    try {
      const resp = await fetch('/api/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(updates),
      });

      if (!resp.ok) {
        addSystemLog(`Config update failed with status ${resp.status}`);
      }
    } catch (error) {
      addSystemLog(`Config update error: ${String(error)}`);
    }
  };

  const submitOrder = async (orderInput) => {
    setOrderBusy(true);

    const payload = {
      symbol: orderInput.symbol,
      side: orderInput.side,
      orderType: orderInput.orderType,
      quantity: orderInput.quantity,
      price: orderInput.price,
      mode: 'spot',
      createdAt: Date.now(),
    };

    addOrder(payload);

    try {
      const response = await fetch('/api/order', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });

      if (!response.ok) {
        throw new Error(`HTTP ${response.status}`);
      }

      addSystemLog(`Order accepted by backend: ${payload.side} ${payload.quantity} ${payload.symbol}`);
    } catch {
      addSystemLog('Order endpoint unavailable. Applied local paper execution fallback.');
      applyManualSpotOrder(payload);
    } finally {
      setOrderBusy(false);
    }
  };

  return (
    <div>
      <header className="topbar">
        <div>
          <h1>Bot Monitor // Spot Console</h1>
          <p>Execution, risk and market telemetry in one surface</p>
        </div>

        <div className="topbar-metrics">
          <div className="status-chip">
            <span className={`status-dot ${wsStatus === 'CONNECTED' ? 'ok' : 'bad'}`} />
            WS {wsStatus}
          </div>
          <div className="status-chip">Latency {latencyMs} ms</div>
          <div className="status-chip">Mode {isSimulated ? 'SIM' : 'LIVE'}</div>
          <div className="status-chip">Bot {isStopped ? 'PAUSED' : 'RUNNING'}</div>
          <div className="status-chip">Capital {capital || 0} USDT</div>
        </div>
      </header>

      <section className="layout-grid">
        <div className="left-col">
          <TradingViewChart symbol={symbol} priceSeries={priceSeries} trades={trades} />
          <div style={{ display: 'flex', gap: 16, flexWrap: 'wrap', alignItems: 'stretch' }}>
            <OrderBookPanel />
            <div style={{ flex: 1.5, minWidth: '360px', display: 'flex', flexDirection: 'column' }}>
              <TradeHistory trades={trades} style={{ height: '100%', display: 'flex', flexDirection: 'column', flex: 1 }} />
            </div>
          </div>
        </div>

        <div className="right-col">
          <OrderForm defaultSymbol={symbol} onSubmit={submitOrder} busy={orderBusy} />
          <PositionPanel
            position={position}
            realizedPnl={realizedPnl}
            unrealizedPnl={unrealizedPnl}
            midPrice={midPrice}
          />

          <BacktestSummaryPanel summary={backtestSummary} done={backtestDone} />

          <div className="panel controls-panel">
            <div className="panel-header-row">
              <h3>Bot Controls</h3>
            </div>
            <div className="controls-grid" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
              <div style={{ display: 'flex', gap: 8 }}>
                <button style={{ flex: 1 }} className="soft-btn" onClick={() => updateConfig({ isSimulated: !isSimulated })}>
                  {isSimulated ? 'Switch to LIVE' : 'Switch to SIM'}
                </button>
                <button style={{ flex: 1 }} className="soft-btn" onClick={() => updateConfig({ isStopped: !isStopped })}>
                  {isStopped ? 'Resume Bot' : 'Pause Bot'}
                </button>
              </div>

              <div style={{ display: 'flex', gap: 8 }}>
                <label style={{ flex: 1, display: 'flex', flexDirection: 'column', gap: 4 }}>
                  Asset Symbol
                  <input
                    type="text"
                    value={inputSymbol}
                    onChange={(e) => setInputSymbol(e.target.value.toUpperCase())}
                    placeholder="e.g. BTCUSDT"
                  />
                </label>
                <label style={{ flex: 1, display: 'flex', flexDirection: 'column', gap: 4 }}>
                  USDT Capital Size
                  <input
                    type="number"
                    value={inputCapital}
                    onChange={(e) => setInputCapital(e.target.value)}
                    placeholder="e.g. 100"
                  />
                </label>
              </div>

              <button 
                className="primary-btn" 
                onClick={() => updateConfig({ symbol: inputSymbol, capital: parseFloat(inputCapital) })}
                disabled={!inputSymbol || !inputCapital}
              >
                Apply Symbol & Capital Config
              </button>

              <label>
                Risk Threshold ({Number(riskThreshold).toFixed(2)})
                <input
                  type="range"
                  min="1.5"
                  max="5"
                  step="0.1"
                  value={riskThreshold}
                  onChange={(event) => updateConfig({ riskThreshold: Number(event.target.value) })}
                />
              </label>

              <button className="danger-btn" onClick={() => updateConfig({ isStopped: true })}>
                Emergency Stop
              </button>
            </div>
          </div>

          <OrdersPanel orders={orders} />

          <div className="panel logs-panel">
            <div className="panel-header-row">
              <h3>System Logs</h3>
              <span className="badge">{logs.length}</span>
            </div>
            <div className="logs-body" ref={logsBodyRef}>
              {logs.map((entry, index) => (
                <div key={`${entry}_${index}`}>{entry}</div>
              ))}
            </div>
          </div>
        </div>
      </section>
    </div>
  );
}

export default App;
