import React from 'react';

function fmtTs(ts) {
  if (!ts) return '-';
  return new Date(ts).toLocaleTimeString();
}

export default function OrdersPanel({ orders }) {
  return (
    <div className="panel orders-panel">
      <div className="panel-header-row">
        <h3>Order Requests</h3>
        <span className="badge">{orders.length} recent</span>
      </div>
      <div className="table-wrap compact">
        <table>
          <thead>
            <tr>
              <th>Time</th>
              <th>Symbol</th>
              <th>Side</th>
              <th>Type</th>
              <th>Qty</th>
              <th>Price</th>
              <th>Status</th>
            </tr>
          </thead>
          <tbody>
            {orders.length === 0 && (
              <tr>
                <td colSpan="7" className="empty-row">No orders sent yet</td>
              </tr>
            )}
            {orders.map((order) => (
              <tr key={order.id}>
                <td>{fmtTs(order.createdAt)}</td>
                <td>{order.symbol}</td>
                <td>{order.side}</td>
                <td>{order.orderType}</td>
                <td>{Number(order.quantity).toFixed(4)}</td>
                <td>{order.price ? Number(order.price).toFixed(4) : 'MKT'}</td>
                <td>{order.status}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </div>
  );
}
