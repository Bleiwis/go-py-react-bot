import { useMemo, useState } from 'react';
import { useBotStore } from '../store/useBotStore';

function OrderBookPanel() {
  const selectedSymbol = useBotStore((s) => s.selectedSymbol);
  const bot = useBotStore((s) => s.bots[s.selectedSymbol]);
  const bids = bot?.bids || [];
  const asks = bot?.asks || [];
  const symbol = selectedSymbol || '';
  const [depth, setDepth] = useState(15);

  const formattedAsks = useMemo(() => {
    if (!asks || asks.length === 0) return [];
    // Take the closest asks (asks is sorted ascending, asks[0] is best ask)
    const sliced = asks.slice(0, depth);
    // Calculate cumulative sum
    let cumulativeSum = 0;
    const items = sliced.map(([price, qty]) => {
      cumulativeSum += qty;
      return { price, qty, cumulative: cumulativeSum };
    });
    // For visual rendering, asks usually show highest price at top, down to best ask at bottom
    return items.reverse();
  }, [asks, depth]);

  const formattedBids = useMemo(() => {
    if (!bids || bids.length === 0) return [];
    // Take the closest bids (bids is sorted descending, bids[0] is best bid)
    const sliced = bids.slice(0, depth);
    // Calculate cumulative sum
    let cumulativeSum = 0;
    return sliced.map(([price, qty]) => {
      cumulativeSum += qty;
      return { price, qty, cumulative: cumulativeSum };
    });
  }, [bids, depth]);

  const maxTotal = useMemo(() => {
    const askMax = formattedAsks.length > 0 ? formattedAsks[0].cumulative : 0;
    const bidMax = formattedBids.length > 0 ? formattedBids[formattedBids.length - 1].cumulative : 0;
    return Math.max(askMax, bidMax, 1);
  }, [formattedAsks, formattedBids]);

  const midPrice = useMemo(() => {
    const bestBid = bids[0]?.[0] || 0;
    const bestAsk = asks[0]?.[0] || 0;
    if (!bestBid || !bestAsk) return 0;
    return (bestBid + bestAsk) / 2;
  }, [bids, asks]);

  const spread = useMemo(() => {
    const bestBid = bids[0]?.[0] || 0;
    const bestAsk = asks[0]?.[0] || 0;
    if (!bestBid || !bestAsk) return 0;
    return bestAsk - bestBid;
  }, [bids, asks]);

  const spreadPct = useMemo(() => {
    if (!midPrice || !spread) return 0;
    return (spread / midPrice) * 100;
  }, [midPrice, spread]);

  // Dynamic formatting based on symbol / price magnitude
  const formatPrice = (price) => {
    if (!price) return '-';
    if (price >= 1000) return price.toLocaleString(undefined, { minimumFractionDigits: 1, maximumFractionDigits: 2 });
    if (price >= 1) return price.toFixed(4);
    return price.toFixed(6);
  };

  const formatQty = (qty) => {
    if (qty === undefined) return '-';
    if (qty >= 1000) return qty.toFixed(0);
    if (qty >= 10) return qty.toFixed(1);
    if (qty >= 1) return qty.toFixed(2);
    return qty.toFixed(4);
  };

  return (
    <div className="panel orderbook-panel" style={{ flex: 1, minWidth: '280px', display: 'flex', flexDirection: 'column' }}>
      <div className="panel-header-row">
        <h3 style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <span>Order Book</span>
          <span className="badge" style={{ fontSize: '10px' }}>{symbol}</span>
        </h3>
        <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
          <span style={{ fontSize: '11px', color: '#9db4d6' }}>Depth:</span>
          <select 
            value={depth} 
            onChange={(e) => setDepth(Number(e.target.value))}
            style={{ padding: '2px 6px', fontSize: '11px', background: 'rgba(0,0,0,0.3)', border: '1px solid rgba(255,255,255,0.1)' }}
          >
            <option value={10}>10</option>
            <option value={15}>15</option>
            <option value={20}>20</option>
            <option value={30}>30</option>
          </select>
        </div>
      </div>

      <div style={{ display: 'flex', flexDirection: 'column', fontFamily: 'IBM Plex Mono, monospace', fontSize: '12px', overflow: 'hidden', flex: 1 }}>
        {/* Header row */}
        <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr 1fr', padding: '6px 8px', borderBottom: '1px solid rgba(255,255,255,0.1)', color: '#9ec3eb', fontWeight: 500, fontSize: '11px' }}>
          <div>Price ({symbol.includes('USDT') ? 'USDT' : 'USD'})</div>
          <div style={{ textAlign: 'right' }}>Size</div>
          <div style={{ textAlign: 'right' }}>Total</div>
        </div>

        {/* Asks (Sells) - Rendered from highest to lowest (best ask at bottom) */}
        <div style={{ display: 'flex', flexDirection: 'column', flex: 1 }}>
          {formattedAsks.map((item, i) => {
            const pct = (item.cumulative / maxTotal) * 100;
            return (
              <div 
                key={`ask-${i}`} 
                style={{ 
                  display: 'grid', 
                  gridTemplateColumns: '1fr 1fr 1fr', 
                  padding: '3px 8px', 
                  position: 'relative',
                  background: `linear-gradient(270deg, rgba(239, 68, 68, 0.08) ${pct}%, transparent ${pct}%)`
                }}
              >
                <div style={{ color: '#ef4444', zIndex: 1 }}>{formatPrice(item.price)}</div>
                <div style={{ textAlign: 'right', color: '#dde9ff', zIndex: 1 }}>{formatQty(item.qty)}</div>
                <div style={{ textAlign: 'right', color: '#9db4d6', zIndex: 1 }}>{formatQty(item.cumulative)}</div>
              </div>
            );
          })}
        </div>

        {/* Spread / Mid-price row */}
        <div style={{ 
          display: 'flex', 
          justifyContent: 'space-between', 
          alignItems: 'center',
          padding: '8px', 
          margin: '4px 0',
          borderTop: '1px solid rgba(255,255,255,0.08)', 
          borderBottom: '1px solid rgba(255,255,255,0.08)',
          background: 'rgba(255,255,255,0.02)'
        }}>
          <div style={{ fontSize: '14px', fontWeight: 'bold', color: midPrice > 0 ? '#dde9ff' : '#9db4d6' }}>
            {formatPrice(midPrice)}
          </div>
          <div style={{ fontSize: '11px', color: '#9db4d6', textAlign: 'right' }}>
            <span>Spread: {formatPrice(spread)}</span>
            <span style={{ marginLeft: 6, color: '#3b82f6' }}>({spreadPct.toFixed(3)}%)</span>
          </div>
        </div>

        {/* Bids (Buys) - Rendered from highest to lowest (best bid at top) */}
        <div style={{ display: 'flex', flexDirection: 'column', flex: 1 }}>
          {formattedBids.map((item, i) => {
            const pct = (item.cumulative / maxTotal) * 100;
            return (
              <div 
                key={`bid-${i}`} 
                style={{ 
                  display: 'grid', 
                  gridTemplateColumns: '1fr 1fr 1fr', 
                  padding: '3px 8px', 
                  position: 'relative',
                  background: `linear-gradient(270deg, rgba(34, 197, 94, 0.08) ${pct}%, transparent ${pct}%)`
                }}
              >
                <div style={{ color: '#22c55e', zIndex: 1 }}>{formatPrice(item.price)}</div>
                <div style={{ textAlign: 'right', color: '#dde9ff', zIndex: 1 }}>{formatQty(item.qty)}</div>
                <div style={{ textAlign: 'right', color: '#9db4d6', zIndex: 1 }}>{formatQty(item.cumulative)}</div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}

export default OrderBookPanel;
