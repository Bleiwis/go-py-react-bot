import { create } from 'zustand';

const emptyPosition = {
  hasPosition: false,
  side: '',
  entryPrice: 0,
  qty: 0,
  tpPrice: 0,
  peakPrice: 0,
};

function pnlFromPosition(position, markPrice) {
  if (!position.hasPosition || !markPrice || !position.entryPrice || !position.qty) {
    return 0;
  }

  if (position.side === 'SELL') {
    return (position.entryPrice - markPrice) * position.qty;
  }

  return (markPrice - position.entryPrice) * position.qty;
}

export const useBotStore = create((set) => ({
  symbol: 'BTCUSDT',
  bids: [],
  asks: [],
  logs: [],
  wsStatus: 'DISCONNECTED',
  isSimulated: true,
  isStopped: false,
  riskThreshold: 2.5,
  capital: 100.0,
  latencyMs: 0,
  position: emptyPosition,
  realizedPnl: 0,
  unrealizedPnl: 0,
  trades: [],
  orders: [],
  priceSeries: [],
  currentTradeId: null,
  processedFills: {},
  backtestDone: false,
  backtestSummary: null,

  setWsStatus: (status) => set({ wsStatus: status }),

  addSystemLog: (message) => set((state) => {
    const ts = new Date().toLocaleTimeString();
    const nextLogs = [`${ts} ${message}`, ...state.logs].slice(0, 150);
    return { logs: nextLogs };
  }),

  applyTelemetry: (payload) => set((state) => {
    const bids = Array.isArray(payload.bids) ? payload.bids : state.bids;
    const asks = Array.isArray(payload.asks) ? payload.asks : state.asks;
    const bestBid = bids[0]?.[0] || 0;
    const bestAsk = asks[0]?.[0] || 0;
    const midPrice = bestBid && bestAsk ? (bestBid + bestAsk) / 2 : 0;
    const eventTimeMs = payload.timestampNs ? Math.floor(Number(payload.timestampNs) / 1_000_000) : Date.now();
    const eventTimeSec = Math.floor(eventTimeMs / 1000);

    const hasPositionInPayload = typeof payload.hasPosition === 'boolean';
    const nextPosition = hasPositionInPayload
      ? {
        hasPosition: Boolean(payload.hasPosition),
        side: payload.positionSide || '',
        entryPrice: Number(payload.positionEntry || 0),
        qty: Number(payload.positionQty || 0),
        tpPrice: Number(payload.tpPrice || 0),
        peakPrice: Number(payload.peakPrice || 0),
      }
      : state.position;

    const hadPosition = state.position.hasPosition;
    const hasPosition = nextPosition.hasPosition;

    let trades = [...state.trades];
    let realizedPnl = state.realizedPnl;
    let currentTradeId = state.currentTradeId;
    let processedFills = state.processedFills;
    let usedExplicitFill = false;

    const fill = payload.lastFill;
    if (fill?.orderId && !processedFills[fill.orderId]) {
      usedExplicitFill = true;
      processedFills = { ...processedFills, [fill.orderId]: true };
      const fillTimeMs = fill.timestampNs
        ? Math.floor(Number(fill.timestampNs) / 1_000_000)
        : eventTimeMs;

      if (String(fill.side || '').toUpperCase() === 'BUY') {
        const id = `trade_${fill.orderId}`;
        currentTradeId = id;
        trades = [
          {
            id,
            symbol: fill.symbol || payload.symbol || state.symbol,
            side: 'BUY',
            qty: Number(fill.quantity || 0),
            entryPrice: Number(fill.price || 0),
            exitPrice: null,
            openedAt: fillTimeMs,
            closedAt: null,
            realizedPnl: null,
            status: 'OPEN',
            source: 'fill',
          },
          ...trades,
        ];
      }

      if (String(fill.side || '').toUpperCase() === 'SELL') {
        const fillPrice = Number(fill.price || 0);
        const targetTradeId = currentTradeId;

        trades = trades.map((trade) => {
          if (trade.status !== 'OPEN') return trade;
          if (targetTradeId && trade.id !== targetTradeId) return trade;

          const pnl = (fillPrice - Number(trade.entryPrice || 0)) * Number(trade.qty || 0);
          realizedPnl += pnl;

          return {
            ...trade,
            exitPrice: fillPrice,
            closedAt: fillTimeMs,
            realizedPnl: pnl,
            status: 'CLOSED',
          };
        });
        currentTradeId = null;
      }
    }

    if (!usedExplicitFill && !hadPosition && hasPosition) {
      const id = `trade_${eventTimeMs}`;
      currentTradeId = id;
      trades = [
        {
          id,
          symbol: payload.symbol || state.symbol,
          side: nextPosition.side || 'BUY',
          qty: nextPosition.qty,
          entryPrice: nextPosition.entryPrice,
          exitPrice: null,
          openedAt: eventTimeMs,
          closedAt: null,
          realizedPnl: null,
          status: 'OPEN',
          source: 'telemetry',
        },
        ...trades,
      ];
    }

    if (!usedExplicitFill && hadPosition && !hasPosition && currentTradeId) {
      trades = trades.map((trade) => {
        if (trade.id !== currentTradeId || trade.status !== 'OPEN') {
          return trade;
        }

        const exitPrice = midPrice || trade.entryPrice;
        const side = trade.side || 'BUY';
        const pnl = side === 'SELL'
          ? (trade.entryPrice - exitPrice) * trade.qty
          : (exitPrice - trade.entryPrice) * trade.qty;

        realizedPnl += pnl;

        return {
          ...trade,
          exitPrice,
          closedAt: eventTimeMs,
          realizedPnl: pnl,
          status: 'CLOSED',
        };
      });
      currentTradeId = null;
    }

    const unrealizedPnl = pnlFromPosition(nextPosition, midPrice);

    let priceSeries = [...state.priceSeries];
    if (midPrice > 0) {
      if (priceSeries.length > 0 && priceSeries[priceSeries.length - 1].time === eventTimeSec) {
        priceSeries[priceSeries.length - 1] = { time: eventTimeSec, value: midPrice };
      } else {
        priceSeries.push({ time: eventTimeSec, value: midPrice });
      }
      if (priceSeries.length > 2500) {
        priceSeries = priceSeries.slice(priceSeries.length - 2500);
      }
    }

    return {
      symbol: payload.symbol || state.symbol,
      bids,
      asks,
      logs: Array.isArray(payload.logs) ? payload.logs : state.logs,
      isSimulated: payload.isSimulated ?? state.isSimulated,
      isStopped: payload.isStopped ?? state.isStopped,
      riskThreshold: payload.riskThreshold ?? state.riskThreshold,
      capital: payload.capital ?? state.capital,
      latencyMs: Math.floor(Math.random() * 2) + 1,
      position: nextPosition,
      unrealizedPnl,
      realizedPnl,
      trades,
      currentTradeId,
      processedFills,
      priceSeries,
      backtestDone: payload.backtestDone ?? state.backtestDone,
      backtestSummary: payload.backtestSummary || state.backtestSummary,
    };
  }),

  addOrder: (order) => set((state) => ({
    orders: [
      {
        id: `order_${Date.now()}`,
        createdAt: Date.now(),
        status: 'SUBMITTED',
        ...order,
      },
      ...state.orders,
    ].slice(0, 100),
  })),

  applyManualSpotOrder: (order) => set((state) => {
    const now = Date.now();
    const side = order.side.toUpperCase();
    const markPrice = state.bids[0]?.[0] && state.asks[0]?.[0]
      ? (state.bids[0][0] + state.asks[0][0]) / 2
      : Number(order.price || 0);

    let trades = [...state.trades];
    let position = { ...state.position };
    let realizedPnl = state.realizedPnl;
    let currentTradeId = state.currentTradeId;

    if (side === 'BUY' && !position.hasPosition) {
      const id = `trade_${now}`;
      const entryPrice = Number(order.price || markPrice || 0);
      const qty = Number(order.quantity || 0);
      position = {
        hasPosition: true,
        side: 'BUY',
        entryPrice,
        qty,
        tpPrice: 0,
        peakPrice: entryPrice,
      };
      currentTradeId = id;
      trades = [{
        id,
        symbol: order.symbol,
        side: 'BUY',
        qty,
        entryPrice,
        exitPrice: null,
        openedAt: now,
        closedAt: null,
        realizedPnl: null,
        status: 'OPEN',
        source: 'manual',
      }, ...trades];
    }

    if (side === 'SELL' && position.hasPosition && currentTradeId) {
      const exitPrice = Number(order.price || markPrice || position.entryPrice);
      const pnl = (exitPrice - position.entryPrice) * position.qty;
      realizedPnl += pnl;
      trades = trades.map((trade) => {
        if (trade.id !== currentTradeId || trade.status !== 'OPEN') {
          return trade;
        }
        return {
          ...trade,
          exitPrice,
          closedAt: now,
          realizedPnl: pnl,
          status: 'CLOSED',
        };
      });
      currentTradeId = null;
      position = { ...emptyPosition };
    }

    return {
      trades,
      position,
      realizedPnl,
      currentTradeId,
      unrealizedPnl: pnlFromPosition(position, markPrice),
    };
  }),
}));
