import { useEffect, useMemo, useRef, useState } from 'react';
import { createChart } from 'lightweight-charts';
import { useBotStore } from '../store/useBotStore';

const TIMEFRAME_OPTIONS = [
  { value: 1, label: '1s' },
  { value: 5, label: '5s' },
  { value: 15, label: '15s' },
  { value: 60, label: '1m' },
  { value: 180, label: '3m' },
  { value: 300, label: '5m' },
  { value: 900, label: '15m' },
  { value: 1800, label: '30m' },
  { value: 3600, label: '1h' },
  { value: 14400, label: '4h' },
  { value: 86400, label: '1D' },
];

function toCandles(series, timeframeSec) {
  if (!Array.isArray(series) || series.length === 0) return [];
  
  // If the first element is already a fully formed candle, return directly
  if (series[0] && series[0].open !== undefined && series[0].close !== undefined) {
    return series;
  }

  const candles = [];
  let current = null;

  for (const point of series) {
    const rawTime = Number(point.time || 0);
    const price = Number(point.value || 0);
    if (!rawTime || !price) continue;

    const bucket = Math.floor(rawTime / timeframeSec) * timeframeSec;
    if (!current || current.time !== bucket) {
      current = {
        time: bucket,
        open: price,
        high: price,
        low: price,
        close: price,
      };
      candles.push(current);
      continue;
    }

    if (price > current.high) current.high = price;
    if (price < current.low) current.low = price;
    current.close = price;
  }

  return candles;
}

// Technical Analysis math helpers have been offloaded to ta.worker.js to keep UI thread responsive.


// SVG Gauge Component matching TradingView design aesthetics
function Gauge({ title, buy, sell, neutral }) {
  const total = buy + sell + neutral;
  let angle = 0;
  let text = "Neutral";
  let color = "#9ca3af"; // gray
  
  if (total > 0) {
    const diff = buy - sell;
    // Max indicators difference limit
    const maxDiff = Math.max(3, total - neutral); 
    angle = Math.max(-90, Math.min(90, (diff / maxDiff) * 90));
    
    if (buy >= sell + 2) {
      text = buy >= 5 ? "Strong Buy" : "Buy";
      color = buy >= 5 ? "#10b981" : "#34d399";
    } else if (sell >= buy + 2) {
      text = sell >= 5 ? "Strong Sell" : "Sell";
      color = sell >= 5 ? "#f43f5e" : "#fb7185";
    } else {
      text = "Neutral";
      color = "#9ca3af";
    }
  }

  return (
    <div className="gauge-card" style={{
      display: 'flex',
      flexDirection: 'column',
      alignItems: 'center',
      padding: '5px 15px',
      background: 'rgba(255,255,255,0.01)',
      borderRadius: '8px'
    }}>
      <h4 style={{ fontSize: '12px', fontWeight: '600', margin: '0 0 6px 0', color: '#9ca3af', textTransform: 'uppercase', letterSpacing: '0.5px' }}>{title}</h4>
      <div style={{ position: 'relative', width: '100px', height: '55px', overflow: 'hidden' }}>
        <svg width="100" height="100" viewBox="0 0 100 100">
          {/* Arc path background */}
          <path
            d="M 15 50 A 35 35 0 0 1 85 50"
            fill="none"
            stroke="url(#gauge-grad)"
            strokeWidth="6"
            strokeLinecap="round"
          />
          <defs>
            <linearGradient id="gauge-grad" x1="0%" y1="0%" x2="100%" y2="0%">
              <stop offset="0%" stopColor="#f43f5e" />
              <stop offset="50%" stopColor="#a855f7" />
              <stop offset="100%" stopColor="#06b6d4" />
            </linearGradient>
          </defs>
          {/* Rotating Needle */}
          <line
            x1="50"
            y1="50"
            x2="50"
            y2="18"
            stroke="#f3f4f6"
            strokeWidth="2"
            strokeLinecap="round"
            transform={`rotate(${angle} 50 50)`}
            style={{ transition: 'transform 0.4s ease-out' }}
          />
          <circle cx="50" cy="50" r="4" fill="#fff" />
        </svg>
      </div>
      <span style={{ fontSize: '14px', fontWeight: '700', color: color, marginTop: '-6px' }}>{text}</span>
      <div style={{ display: 'flex', gap: '10px', marginTop: '4px', fontSize: '10px', color: '#6b7280' }}>
        <div style={{ textAlign: 'center' }}>
          <div>Sell</div>
          <div style={{ fontWeight: '600', color: '#f43f5e' }}>{sell}</div>
        </div>
        <div style={{ textAlign: 'center' }}>
          <div>Neutral</div>
          <div style={{ fontWeight: '600', color: '#9ca3af' }}>{neutral}</div>
        </div>
        <div style={{ textAlign: 'center' }}>
          <div>Buy</div>
          <div style={{ fontWeight: '600', color: '#06b6d4' }}>{buy}</div>
        </div>
      </div>
    </div>
  );
}

function mapTimeframeToBybit(timeframeSec) {
  const mapping = {
    60: '1',     // 1m
    180: '3',    // 3m
    300: '5',    // 5m
    900: '15',   // 15m
    1800: '30',  // 30m
    3600: '60',  // 1h
    14400: '240',// 4h
    86400: 'D',  // 1D
  };
  return mapping[timeframeSec] || '1';
}

export default function TradingViewChart({ symbol, priceSeries, trades }) {
  const containerRef = useRef(null);
  const chartRef = useRef(null);
  const candleSeriesRef = useRef(null);
  const [timeframeSec, setTimeframeSec] = useState(300);
  const [historyKlines, setHistoryKlines] = useState([]);
  const lastSymbolTimeframeRef = useRef("");

  const bot = useBotStore((s) => s.bots[s.selectedSymbol]);
  const supportWall = bot?.supportWall || 0;
  const resistanceWall = bot?.resistanceWall || 0;
  const position = bot?.position || { hasPosition: false };

  const supportLineRef = useRef(null);
  const resistanceLineRef = useRef(null);
  const entryLineRef = useRef(null);
  const tpLineRef = useRef(null);

  // Fetch historical klines directly from Bybit public REST API (CORS-enabled)
  useEffect(() => {
    if (!symbol) return;
    const intervalStr = mapTimeframeToBybit(timeframeSec);
    const url = `https://api.bybit.com/v5/market/kline?category=spot&symbol=${symbol}&interval=${intervalStr}&limit=300`;
    
    fetch(url)
      .then((res) => res.json())
      .then((data) => {
        if (data.retCode === 0 && data.result && data.result.list) {
          const list = data.result.list;
          const klines = [];
          // Bybit returns newest first (descending). We want oldest first (ascending).
          for (let i = list.length - 1; i >= 0; i--) {
            const item = list[i];
            klines.push({
              time: Math.floor(Number(item[0]) / 1000), // seconds
              open: Number(item[1]),
              high: Number(item[2]),
              low: Number(item[3]),
              close: Number(item[4]),
              volume: Number(item[5] || 0),
            });
          }
          setHistoryKlines(klines);
        }
      })
      .catch((err) => console.error("Failed to fetch historical klines:", err));
  }, [symbol, timeframeSec]);

  // Merge historical klines and real-time aggregated ticks
  const candleData = useMemo(() => {
    if (timeframeSec < 60) {
      // For sub-minute intervals, aggregate ticks directly
      return toCandles(priceSeries, timeframeSec);
    }
    
    const candles = [...historyKlines];
    if (candles.length === 0) {
      return toCandles(priceSeries, timeframeSec);
    }
    
    const liveCandles = toCandles(priceSeries, timeframeSec);
    const lastHistoryTime = candles[candles.length - 1].time;
    
    for (const lc of liveCandles) {
      if (lc.time === lastHistoryTime) {
        candles[candles.length - 1] = lc;
      } else if (lc.time > lastHistoryTime) {
        candles.push(lc);
      }
    }
    
    return candles;
  }, [historyKlines, priceSeries, timeframeSec]);

  // Auto-zoom to show exactly the last 40 candles when symbol or timeframe changes
  useEffect(() => {
    if (candleData.length === 0) return;
    const key = `${symbol}-${timeframeSec}`;
    if (lastSymbolTimeframeRef.current !== key) {
      lastSymbolTimeframeRef.current = key;
      setTimeout(() => {
        const timeScale = chartRef.current?.timeScale();
        if (timeScale) {
          timeScale.setVisibleLogicalRange({
            from: candleData.length - 40,
            to: candleData.length + 4,
          });
        }
      }, 100);
    }
  }, [candleData, symbol, timeframeSec]);

  // Asynchronous indicators state updated by the Web Worker
  const [indicators, setIndicators] = useState({
    oscillators: { buy: 0, sell: 0, neutral: 11 },
    movingAverages: { buy: 0, sell: 0, neutral: 15 },
    summary: { buy: 0, sell: 0, neutral: 26 }
  });

  const workerRef = useRef(null);

  // Initialize Web Worker instance
  useEffect(() => {
    workerRef.current = new Worker(
      new URL('../workers/ta.worker.js', import.meta.url),
      { type: 'module' }
    );

    workerRef.current.onmessage = (event) => {
      setIndicators(event.data);
    };

    return () => {
      if (workerRef.current) {
        workerRef.current.terminate();
      }
    };
  }, []);

  // Dispatch technical analysis calculation to Web Worker when candleData updates
  useEffect(() => {
    if (workerRef.current && candleData.length > 0) {
      workerRef.current.postMessage({ candleData });
    }
  }, [candleData]);

  useEffect(() => {
    if (!containerRef.current) return undefined;

    const chart = createChart(containerRef.current, {
      layout: {
        textColor: '#cbd5e1',
        background: { color: '#070c1a' },
      },
      grid: {
        vertLines: { color: 'rgba(255,255,255,0.06)' },
        horzLines: { color: 'rgba(255,255,255,0.06)' },
      },
      rightPriceScale: { borderColor: 'rgba(255,255,255,0.15)' },
      timeScale: { borderColor: 'rgba(255,255,255,0.15)', timeVisible: true, secondsVisible: true },
      crosshair: { mode: 1 },
      width: containerRef.current.clientWidth,
      height: 340,
    });

    const series = chart.addCandlestickSeries({
      upColor: '#22c55e',
      downColor: '#ef4444',
      borderVisible: false,
      wickUpColor: '#22c55e',
      wickDownColor: '#ef4444',
    });

    chartRef.current = chart;
    candleSeriesRef.current = series;

    const resizeObserver = new ResizeObserver(() => {
      if (containerRef.current) {
        chart.applyOptions({ width: containerRef.current.clientWidth });
      }
    });

    resizeObserver.observe(containerRef.current);

    return () => {
      resizeObserver.disconnect();
      chart.remove();
    };
  }, []);

  useEffect(() => {
    if (!candleSeriesRef.current) return;

    if (candleData.length > 0) {
      const samplePrice = candleData[candleData.length - 1].close;
      let precision = 2;
      let minMove = 0.01;

      if (samplePrice < 1.0) {
        precision = 5;
        minMove = 0.00001;
      } else if (samplePrice < 10.0) {
        precision = 4;
        minMove = 0.0001;
      } else if (samplePrice < 100.0) {
        precision = 3;
        minMove = 0.001;
      }

      candleSeriesRef.current.applyOptions({
        priceFormat: {
          type: 'price',
          precision: precision,
          minMove: minMove,
        },
      });
    }

    candleSeriesRef.current.setData(candleData);


    // Update Price Lines
    const series = candleSeriesRef.current;
    if (supportLineRef.current) {
      try { series.removePriceLine(supportLineRef.current); } catch {}
      supportLineRef.current = null;
    }
    if (resistanceLineRef.current) {
      try { series.removePriceLine(resistanceLineRef.current); } catch {}
      resistanceLineRef.current = null;
    }
    if (entryLineRef.current) {
      try { series.removePriceLine(entryLineRef.current); } catch {}
      entryLineRef.current = null;
    }
    if (tpLineRef.current) {
      try { series.removePriceLine(tpLineRef.current); } catch {}
      tpLineRef.current = null;
    }

    if (supportWall > 0) {
      supportLineRef.current = series.createPriceLine({
        price: supportWall,
        color: '#22c55e',
        lineWidth: 1,
        lineStyle: 1, // Dotted
        axisLabelVisible: true,
        title: 'Support Wall',
      });
    }

    if (resistanceWall > 0) {
      resistanceLineRef.current = series.createPriceLine({
        price: resistanceWall,
        color: '#ef4444',
        lineWidth: 1,
        lineStyle: 1, // Dotted
        axisLabelVisible: true,
        title: 'Resistance Wall',
      });
    }

    if (position?.hasPosition && position.entryPrice > 0) {
      entryLineRef.current = series.createPriceLine({
        price: position.entryPrice,
        color: '#f59e0b',
        lineWidth: 2,
        lineStyle: 0, // Solid
        axisLabelVisible: true,
        title: `Entry (${position.side})`,
      });

      if (position.tpPrice > 0) {
        tpLineRef.current = series.createPriceLine({
          price: position.tpPrice,
          color: '#38bdf8',
          lineWidth: 1.5,
          lineStyle: 2, // Dashed
          axisLabelVisible: true,
          title: 'Trailing TP',
        });
      }
    }
  }, [candleData, trades, supportWall, resistanceWall, position]);

  return (
    <div className="panel chart-panel" style={{ display: 'flex', flexDirection: 'column' }}>
      <div className="panel-header-row">
        <h3>TradingView Chart ({symbol})</h3>
        <div className="chart-controls">
          <label htmlFor="timeframe-select">TF</label>
          <select
            id="timeframe-select"
            value={timeframeSec}
            onChange={(event) => setTimeframeSec(Number(event.target.value))}
          >
            {TIMEFRAME_OPTIONS.map((option) => (
              <option key={option.value} value={option.value}>{option.label}</option>
            ))}
          </select>
          <span className="badge">Candles + Entry/Exit</span>
        </div>
      </div>
      
      {/* SVG Gauges Row directly above the chart */}
      <div className="gauges-row" style={{
        display: 'flex',
        justifyContent: 'space-around',
        alignItems: 'center',
        padding: '10px 0',
        borderBottom: '1px solid rgba(255, 255, 255, 0.05)',
        backgroundColor: 'rgba(255, 255, 255, 0.01)',
        marginBottom: '10px'
      }}>
        <Gauge title="Oscillators" buy={indicators.oscillators.buy} sell={indicators.oscillators.sell} neutral={indicators.oscillators.neutral} />
        <Gauge title="Summary" buy={indicators.summary.buy} sell={indicators.summary.sell} neutral={indicators.summary.neutral} />
        <Gauge title="Moving Averages" buy={indicators.movingAverages.buy} sell={indicators.movingAverages.sell} neutral={indicators.movingAverages.neutral} />
      </div>

      <div className="chart-box" ref={containerRef} />
    </div>
  );
}
