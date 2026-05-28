import React from 'react';

function fmtTs(ts) {
  if (!ts) return '-';
  return new Date(ts).toLocaleString();
}

function fmt(value) {
  if (value === null || value === undefined) return '-';
  return Number(value).toFixed(4);
}

export default function TradeHistory({ trades, style }) {
  return (
    <div className="panel trades-panel" style={style}>
      <div className="panel-header-row">
        <h3>Trade History</h3>
        <span className="badge">{trades.length} records</span>
      </div>

      <div className="table-wrap">
        <table>
          <thead>
            <tr>
              <th>Side</th>
              <th>Qty</th>
              <th>Entry</th>
              <th>Exit</th>
              <th>Realized</th>
              <th>Opened</th>
              <th>Closed</th>
              <th>Status</th>
            </tr>
          </thead>
          <tbody>
            {trades.length === 0 && (
              <tr>
                <td colSpan="8" className="empty-row">No trades yet</td>
              </tr>
            )}
            {trades.map((trade) => (
              <tr key={trade.id}>
                <td>{trade.side}</td>
                <td>{fmt(trade.qty)}</td>
                <td>{fmt(trade.entryPrice)}</td>
                <td>{fmt(trade.exitPrice)}</td>
                <td className={trade.realizedPnl > 0 ? 'pnl-up' : trade.realizedPnl < 0 ? 'pnl-down' : ''}>
                  {fmt(trade.realizedPnl)}
                </td>
                <td>{fmtTs(trade.openedAt)}</td>
                <td>{fmtTs(trade.closedAt)}</td>
                <td>{trade.status}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}
