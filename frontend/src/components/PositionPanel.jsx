import React from 'react';

function signedClass(value) {
  if (value > 0) return 'pnl-up';
  if (value < 0) return 'pnl-down';
  return '';
}

export default function PositionPanel({ position, realizedPnl, unrealizedPnl, midPrice }) {
  return (
    <div className="panel position-panel">
      <div className="panel-header-row">
        <h3>Position & PnL</h3>
        <span className="badge">{position.hasPosition ? 'OPEN' : 'FLAT'}</span>
      </div>

      <div className="position-grid">
        <div>
          <small>Side</small>
          <strong>{position.hasPosition ? position.side : '-'}</strong>
        </div>
        <div>
          <small>Qty</small>
          <strong>{position.hasPosition ? Number(position.qty).toFixed(4) : '-'}</strong>
        </div>
        <div>
          <small>Entry</small>
          <strong>{position.hasPosition ? Number(position.entryPrice).toFixed(4) : '-'}</strong>
        </div>
        <div>
          <small>Mark</small>
          <strong>{midPrice > 0 ? Number(midPrice).toFixed(4) : '-'}</strong>
        </div>
        <div>
          <small>Realized PnL</small>
          <strong className={signedClass(realizedPnl)}>{realizedPnl.toFixed(4)}</strong>
        </div>
        <div>
          <small>Unrealized PnL</small>
          <strong className={signedClass(unrealizedPnl)}>{unrealizedPnl.toFixed(4)}</strong>
        </div>
      </div>
    </div>
  );
}
