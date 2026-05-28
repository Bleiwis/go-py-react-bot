import React, { useState } from 'react';

const initialState = {
  symbol: 'AVNTUSDT',
  side: 'BUY',
  orderType: 'MARKET',
  quantity: '100',
  price: '',
};

export default function OrderForm({ defaultSymbol, onSubmit, busy }) {
  const [form, setForm] = useState({ ...initialState, symbol: defaultSymbol || initialState.symbol });

  const onChange = (key, value) => setForm((prev) => ({ ...prev, [key]: value }));

  const submit = async (event) => {
    event.preventDefault();
    await onSubmit({
      ...form,
      symbol: (form.symbol || '').toUpperCase(),
      quantity: Number(form.quantity),
      price: form.price === '' ? null : Number(form.price),
    });
  };

  return (
    <form className="panel form-panel" onSubmit={submit}>
      <div className="panel-header-row">
        <h3>Spot Order Ticket</h3>
        <span className="badge">Manual Execution</span>
      </div>

      <div className="grid-form">
        <label>
          Symbol
          <input value={form.symbol} onChange={(e) => onChange('symbol', e.target.value)} required />
        </label>

        <label>
          Side
          <select value={form.side} onChange={(e) => onChange('side', e.target.value)}>
            <option value="BUY">BUY</option>
            <option value="SELL">SELL</option>
          </select>
        </label>

        <label>
          Type
          <select value={form.orderType} onChange={(e) => onChange('orderType', e.target.value)}>
            <option value="MARKET">MARKET</option>
            <option value="LIMIT">LIMIT</option>
          </select>
        </label>

        <label>
          Quantity
          <input
            type="number"
            min="0"
            step="0.0001"
            value={form.quantity}
            onChange={(e) => onChange('quantity', e.target.value)}
            required
          />
        </label>

        <label className="full-width">
          Limit Price
          <input
            type="number"
            min="0"
            step="0.0001"
            value={form.price}
            onChange={(e) => onChange('price', e.target.value)}
            placeholder="Optional for MARKET"
            disabled={form.orderType === 'MARKET'}
          />
        </label>
      </div>

      <button className="primary-btn" type="submit" disabled={busy}>
        {busy ? 'Submitting...' : 'Submit Spot Order'}
      </button>
    </form>
  );
}
