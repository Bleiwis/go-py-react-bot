import React from 'react';

function fmtNum(value, digits = 4) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '-';
  return n.toFixed(digits);
}

function fmtPct(value) {
  const n = Number(value);
  if (!Number.isFinite(n)) return '-';
  return `${n.toFixed(2)}%`;
}

function summaryCell(label, value, className = '') {
  return (
    <div>
      <small>{label}</small>
      <strong className={className}>{value}</strong>
    </div>
  );
}

export default function BacktestSummaryPanel({ summary, done }) {
  if (!summary) {
    return (
      <div className="panel">
        <div className="panel-header-row">
          <h3>Backtest Summary</h3>
          <span className="badge">waiting</span>
        </div>
        <p className="summary-waiting">Run ./run_backtester.sh to stream metrics and final report here.</p>
      </div>
    );
  }

  const pnlClass = Number(summary.realized_pnl) >= 0 ? 'pnl-up' : 'pnl-down';

  return (
    <div className="panel">
      <div className="panel-header-row">
        <h3>Backtest Summary</h3>
        <span className="badge">{done ? 'final' : 'live'}</span>
      </div>
      <div className="position-grid summary-grid">
        {summaryCell('Symbol', summary.symbol || '-')}
        {summaryCell('Mode', String(summary.mode || '-').toUpperCase())}
        {summaryCell('Cycles', fmtNum(summary.total_cycles, 0))}
        {summaryCell('ROC', fmtPct(summary.roc_pct), Number(summary.roc_pct) >= 0 ? 'pnl-up' : 'pnl-down')}
        {summaryCell('Initial Equity', `$${fmtNum(summary.initial_equity, 2)}`)}
        {summaryCell('Final Equity', `$${fmtNum(summary.final_equity, 2)}`)}
        {summaryCell('Realized PnL', `$${fmtNum(summary.realized_pnl, 4)}`, pnlClass)}
        {summaryCell('Entry Fill Rate', fmtPct(summary.entry_fill_rate_pct))}
        {summaryCell('Trade Win Rate', fmtPct(summary.trade_win_rate_pct))}
        {summaryCell('Liquidations', fmtNum(summary.liquidations, 0))}
        {summaryCell('Total Fees', `$${fmtNum(summary.total_fees_paid, 4)}`)}
        {summaryCell('Liq Fees', `$${fmtNum(summary.total_liquidation_fees, 4)}`)}
      </div>
    </div>
  );
}
