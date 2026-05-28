import { useEffect, useMemo, useRef, useState } from 'react';
import { createChart } from 'lightweight-charts';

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

export default function TradingViewChart({ symbol, priceSeries, trades }) {
  const containerRef = useRef(null);
  const chartRef = useRef(null);
  const candleSeriesRef = useRef(null);
  const [timeframeSec, setTimeframeSec] = useState(60);

  const candleData = useMemo(() => toCandles(priceSeries, timeframeSec), [priceSeries, timeframeSec]);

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

    const markers = [];
    for (const trade of trades) {
      const openTime = Math.floor((trade.openedAt || 0) / 1000);
      if (openTime > 0) {
        markers.push({
          time: openTime,
          position: 'belowBar',
          color: '#22c55e',
          shape: 'arrowUp',
          text: `BUY ${Number(trade.qty || 0).toFixed(2)}`,
        });
      }

      if (trade.status === 'CLOSED' && trade.closedAt) {
        markers.push({
          time: Math.floor(trade.closedAt / 1000),
          position: 'aboveBar',
          color: trade.realizedPnl >= 0 ? '#38bdf8' : '#ef4444',
          shape: 'arrowDown',
          text: `SELL ${Number(trade.realizedPnl || 0).toFixed(2)}`,
        });
      }
    }

    candleSeriesRef.current.setMarkers(markers);
  }, [candleData, trades]);

  return (
    <div className="panel chart-panel">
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
      <div className="chart-box" ref={containerRef} />
    </div>
  );
}
