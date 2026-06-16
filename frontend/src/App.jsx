import { useEffect, useMemo, useRef, useState } from 'react';
import OrderForm from './components/OrderForm';
import PositionPanel from './components/PositionPanel';
import TradeHistory from './components/TradeHistory';
import TradingViewChart from './components/TradingViewChart';
import OrdersPanel from './components/OrdersPanel';
import BacktestSummaryPanel from './components/BacktestSummaryPanel';
import OrderBookPanel from './components/OrderBookPanel';
import BotTabs from './components/BotTabs';
import AddBotModal from './components/AddBotModal';
import UnifiedPnlPanel from './components/UnifiedPnlPanel';
import { useBotStore } from './store/useBotStore';


function App() {
  const [orderBusy, setOrderBusy] = useState(false);
  const [showAddBot, setShowAddBot] = useState(false);
  const logsBodyRef = useRef(null);

  const selectedSymbol = useBotStore((s) => s.selectedSymbol);
  const bot = useBotStore((s) => s.bots[s.selectedSymbol]);
  const wsStatus = useBotStore((s) => s.wsStatus);
  const isSimulated = useBotStore((s) => s.isSimulated);
  const isStopped = useBotStore((s) => s.isStopped);
  const logs = useBotStore((s) => s.logs);
  const bybitLatencyMs = useBotStore((s) => s.bybitLatencyMs);
  const grpcLatencyMs = useBotStore((s) => s.grpcLatencyMs);
  const goCpu = useBotStore((s) => s.goCpu);
  const goMem = useBotStore((s) => s.goMem);
  const pyCpu = useBotStore((s) => s.pyCpu);
  const pyMem = useBotStore((s) => s.pyMem);
  const backtestDone = useBotStore((s) => s.backtestDone);
  const backtestSummary = useBotStore((s) => s.backtestSummary);
  const setWsStatus = useBotStore((s) => s.setWsStatus);
  const applyMultiTelemetry = useBotStore((s) => s.applyMultiTelemetry);
  const addOrder = useBotStore((s) => s.addOrder);
  const addSystemLog = useBotStore((s) => s.addSystemLog);
  const applyManualSpotOrder = useBotStore((s) => s.applyManualSpotOrder);
  const balances = useBotStore((s) => s.balances);

  // Derived state from selected bot
  const bids = bot?.bids || [];
  const asks = bot?.asks || [];
  const position = bot?.position || { hasPosition: false };
  const realizedPnl = bot?.realizedPnl || 0;
  const unrealizedPnl = bot?.unrealizedPnl || 0;
  const trades = bot?.trades || [];
  const orders = bot?.orders || [];
  const priceSeries = bot?.priceSeries || [];
  const capital = bot?.capital || 0;
  const wallSensitivity = bot?.wallSensitivity || 0.20;
  const stdThreshold = bot?.stdThreshold || 2.5;
  const riskThreshold = bot?.riskThreshold || 2.5;
  const botIsActive = bot?.isActive || false;

  const midPrice = useMemo(() => {
    const bestBid = bids[0]?.[0] || 0;
    const bestAsk = asks[0]?.[0] || 0;
    if (!bestBid || !bestAsk) return 0;
    return (bestBid + bestAsk) / 2;
  }, [bids, asks]);

  // WebSocket connection
  useEffect(() => {
    const wsUrl = `ws://${window.location.hostname}:8080/ws`;
    const ws = new WebSocket(wsUrl);

    ws.onopen = () => setWsStatus('CONNECTED');
    ws.onclose = () => setWsStatus('DISCONNECTED');
    ws.onerror = () => setWsStatus('ERROR');

    ws.onmessage = (event) => {
      try {
        const payload = JSON.parse(event.data);
        applyMultiTelemetry(payload);
      } catch (error) {
        addSystemLog(`Failed to parse telemetry payload: ${String(error)}`);
      }
    };

    return () => ws.close();
  }, [setWsStatus, applyMultiTelemetry, addSystemLog]);

  useEffect(() => {
    if (logsBodyRef.current) {
      logsBodyRef.current.scrollTop = logsBodyRef.current.scrollHeight;
    }
  }, [logs]);

  // Global config update
  const updateGlobalConfig = async (updates) => {
    try {
      const resp = await fetch('/api/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(updates),
      });
      if (!resp.ok) {
        addSystemLog(`Global config update failed: ${resp.status}`);
      }
    } catch (error) {
      addSystemLog(`Global config error: ${String(error)}`);
    }
  };

  // Per-bot config update
  const updateBotConfig = async (updates) => {
    if (!selectedSymbol) return;
    try {
      const resp = await fetch(`/api/bots/${selectedSymbol}/config`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(updates),
      });
      if (!resp.ok) {
        addSystemLog(`Bot config update failed: ${resp.status}`);
      }
    } catch (error) {
      addSystemLog(`Bot config error: ${String(error)}`);
    }
  };

  // Toggle bot trading
  const toggleBotTrading = async () => {
    if (!selectedSymbol) return;
    try {
      const resp = await fetch(`/api/bots/${selectedSymbol}/toggle`, {
        method: 'POST',
      });
      if (!resp.ok) {
        addSystemLog(`Bot toggle failed: ${resp.status}`);
      }
    } catch (error) {
      addSystemLog(`Bot toggle error: ${String(error)}`);
    }
  };

  // Emergency stop for selected bot
  const emergencyStopBot = async () => {
    if (!selectedSymbol) return;
    try {
      await fetch(`/api/bots/${selectedSymbol}/stop`, { method: 'POST' });
      addSystemLog(`🚨 Emergency stop sent for ${selectedSymbol}`);
    } catch (error) {
      addSystemLog(`Emergency stop error: ${String(error)}`);
    }
  };

  // Remove selected bot
  const removeSelectedBot = async () => {
    if (!selectedSymbol) return;
    try {
      const resp = await fetch(`/api/bots/${selectedSymbol}`, { method: 'DELETE' });
      if (resp.ok) {
        useBotStore.getState().removeBot(selectedSymbol);
        addSystemLog(`Removed bot: ${selectedSymbol}`);
      }
    } catch (error) {
      addSystemLog(`Remove bot error: ${String(error)}`);
    }
  };

  const submitOrder = async (orderInput) => {
    setOrderBusy(true);
    const payload = {
      symbol: orderInput.symbol || selectedSymbol,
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
      if (!response.ok) throw new Error(`HTTP ${response.status}`);
      addSystemLog(`Order accepted: ${payload.side} ${payload.quantity} ${payload.symbol}`);
    } catch (error) {
      addSystemLog(`Order placement failed: ${String(error)}`);
    } finally {
      setOrderBusy(false);
    }
  };

  return (
    <div>
      <header className="topbar">
        <div>
          <h1>Bot Monitor // Multi-Symbol Console</h1>
          <p>Multi-bot execution, risk and market telemetry</p>
        </div>

        <div className="topbar-metrics">
          {balances && Object.keys(balances).length > 0 && (
            <div className="status-chip" style={{ borderColor: 'rgba(34, 197, 94, 0.4)', background: 'rgba(34, 197, 94, 0.08)', color: '#4ade80', fontWeight: 'bold' }}>
              💰 {Object.entries(balances)
                .map(([coin, val]) => `${coin}: ${val.toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`)
                .join(' | ')}
            </div>
          )}
          <div className="status-chip">
            <span className={`status-dot ${wsStatus === 'CONNECTED' ? 'ok' : 'bad'}`} />
            WS {wsStatus}
          </div>
          <div className="status-chip">Bybit WS: {bybitLatencyMs} ms</div>
          <div className="status-chip">Go-Py gRPC: {grpcLatencyMs} ms</div>
          <div className="status-chip">Go: {goCpu.toFixed(1)}% CPU | {goMem.toFixed(1)} MB</div>
          <div className="status-chip">Py: {pyCpu.toFixed(1)}% CPU | {pyMem.toFixed(1)} MB</div>
          <div className="status-chip">Global {isStopped ? 'STOPPED' : 'RUNNING'}</div>
        </div>
      </header>

      {/* Bot Tab Bar */}
      <div className="bot-tabs-row">
        <BotTabs />
        <button className="add-bot-btn" onClick={() => setShowAddBot(true)}>+ Add Bot</button>
      </div>

      {showAddBot && <AddBotModal onClose={() => setShowAddBot(false)} />}

      {selectedSymbol && bot ? (
        <section className="layout-grid">
          <div className="left-col">
            <TradingViewChart symbol={selectedSymbol} priceSeries={priceSeries} trades={trades} />
            <div style={{ display: 'flex', gap: 16, flexWrap: 'wrap', alignItems: 'stretch' }}>
              <OrderBookPanel />
              <div style={{ flex: 1.5, minWidth: '360px', display: 'flex', flexDirection: 'column' }}>
                <TradeHistory trades={trades} style={{ height: '100%', display: 'flex', flexDirection: 'column', flex: 1 }} />
              </div>
            </div>
          </div>

          <div className="right-col">
            <OrderForm defaultSymbol={selectedSymbol} onSubmit={submitOrder} busy={orderBusy} />
            <PositionPanel
              position={position}
              realizedPnl={realizedPnl}
              unrealizedPnl={unrealizedPnl}
              midPrice={midPrice}
            />

            <UnifiedPnlPanel />
            <BacktestSummaryPanel summary={backtestSummary} done={backtestDone} />

            <div className="panel controls-panel">
              <div className="panel-header-row">
                <h3>Bot Controls — {selectedSymbol}</h3>
                <span className={`badge ${botIsActive ? 'pnl-up' : ''}`}>
                  {botIsActive ? '🟢 Trading' : '⏸ Monitoring'}
                </span>
              </div>
              <div className="controls-grid" style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
                <div style={{ display: 'flex', gap: 8 }}>
                  <button style={{ flex: 1 }} className={`soft-btn ${botIsActive ? '' : 'primary-btn'}`} onClick={toggleBotTrading}>
                    {botIsActive ? 'Pause Trading' : 'Enable Trading'}
                  </button>
                </div>

                <div style={{ display: 'flex', gap: 8 }}>
                  <label style={{ flex: 1, display: 'flex', flexDirection: 'column', gap: 4 }}>
                    USDT Capital Size
                    <input
                      type="number"
                      value={capital}
                      onChange={(e) => updateBotConfig({ capital: parseFloat(e.target.value) || 0 })}
                      placeholder="e.g. 100"
                    />
                  </label>
                </div>

                <label>
                  Risk Threshold ({Number(riskThreshold).toFixed(2)})
                  <input
                    type="range"
                    min="1.5"
                    max="5"
                    step="0.1"
                    value={riskThreshold}
                    onChange={(event) => updateBotConfig({ riskThreshold: Number(event.target.value) })}
                  />
                </label>

                <label>
                  Wall Sensitivity ({Number(wallSensitivity).toFixed(2)})
                  <input
                    type="range"
                    min="0.05"
                    max="0.90"
                    step="0.05"
                    value={wallSensitivity}
                    onChange={(event) => updateBotConfig({ wallSensitivity: Number(event.target.value) })}
                  />
                </label>

                <label>
                  Std Threshold ({Number(stdThreshold).toFixed(1)})
                  <input
                    type="range"
                    min="1.0"
                    max="5.0"
                    step="0.1"
                    value={stdThreshold}
                    onChange={(event) => updateBotConfig({ stdThreshold: Number(event.target.value) })}
                  />
                </label>

                <div style={{ display: 'flex', gap: 8 }}>
                  <button className="danger-btn" style={{ flex: 1 }} onClick={emergencyStopBot}>
                    🚨 Emergency Stop {selectedSymbol}
                  </button>
                  <button className="soft-btn" style={{ flex: 0.5 }} onClick={removeSelectedBot}>
                    Remove Bot
                  </button>
                </div>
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
      ) : (
        <div className="panel" style={{ textAlign: 'center', padding: 40 }}>
          <h3 style={{ color: '#9db4d6' }}>No bots configured</h3>
          <p style={{ color: '#6b7fa5' }}>Click "Add Bot" to start tracking a symbol.</p>
        </div>
      )}
    </div>
  );
}

export default App;
