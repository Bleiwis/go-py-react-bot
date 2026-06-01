import { useBotStore } from '../store/useBotStore';

export default function UnifiedPnlPanel() {
  const bots = useBotStore((s) => s.bots);
  const symbols = Object.keys(bots);

  if (symbols.length === 0) {
    return null;
  }

  let totalRealized = 0;
  let totalUnrealized = 0;
  const rows = [];

  for (const sym of symbols) {
    const bot = bots[sym];
    const realized = bot.realizedPnl || 0;
    const unrealized = bot.unrealizedPnl || 0;
    totalRealized += realized;
    totalUnrealized += unrealized;

    rows.push({
      symbol: sym,
      isActive: bot.isActive,
      realized,
      unrealized,
      total: realized + unrealized,
    });
  }

  const grandTotal = totalRealized + totalUnrealized;

  return (
    <div className="panel pnl-panel">
      <div className="panel-header-row">
        <h3>Unified P&L</h3>
        <span className={`badge ${grandTotal >= 0 ? 'pnl-up' : 'pnl-down'}`}>
          {grandTotal >= 0 ? '+' : ''}{grandTotal.toFixed(2)} USDT
        </span>
      </div>

      <div className="pnl-summary-row">
        <div className="pnl-metric">
          <small>Realized</small>
          <strong className={totalRealized >= 0 ? 'pnl-up' : 'pnl-down'}>
            {totalRealized >= 0 ? '+' : ''}{totalRealized.toFixed(2)}
          </strong>
        </div>
        <div className="pnl-metric">
          <small>Unrealized</small>
          <strong className={totalUnrealized >= 0 ? 'pnl-up' : 'pnl-down'}>
            {totalUnrealized >= 0 ? '+' : ''}{totalUnrealized.toFixed(2)}
          </strong>
        </div>
      </div>

      {rows.length > 1 && (
        <div className="table-wrap compact">
          <table>
            <thead>
              <tr>
                <th>Symbol</th>
                <th>Status</th>
                <th>Realized</th>
                <th>Unrealized</th>
                <th>Total</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => (
                <tr key={row.symbol}>
                  <td>{row.symbol}</td>
                  <td>
                    <span className={`status-dot ${row.isActive ? 'ok' : 'bad'}`} style={{ display: 'inline-block', width: 6, height: 6, marginRight: 6 }} />
                    {row.isActive ? 'Active' : 'Idle'}
                  </td>
                  <td className={row.realized >= 0 ? 'pnl-up' : 'pnl-down'}>
                    {row.realized >= 0 ? '+' : ''}{row.realized.toFixed(2)}
                  </td>
                  <td className={row.unrealized >= 0 ? 'pnl-up' : 'pnl-down'}>
                    {row.unrealized >= 0 ? '+' : ''}{row.unrealized.toFixed(2)}
                  </td>
                  <td className={row.total >= 0 ? 'pnl-up' : 'pnl-down'}>
                    <strong>{row.total >= 0 ? '+' : ''}{row.total.toFixed(2)}</strong>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
