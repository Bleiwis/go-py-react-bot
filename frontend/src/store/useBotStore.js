import { create } from 'zustand';

const emptyPosition = {
  hasPosition: false,
  side: '',
  entryPrice: 0,
  qty: 0,
  tpPrice: 0,
  peakPrice: 0,
};

const emptyBotState = () => ({
  bids: [],
  asks: [],
  priceSeries: [],
  trades: [],
  orders: [],
  position: { ...emptyPosition },
  realizedPnl: 0,
  unrealizedPnl: 0,
  capital: 100.0,
  wallSensitivity: 0.20,
  stdThreshold: 2.5,
  riskThreshold: 2.5,
  isActive: false,
  supportWall: 0,
  resistanceWall: 0,
  currentTradeId: null,
  processedFills: {},
});

function pnlFromPosition(position, markPrice) {
  if (!position.hasPosition || !markPrice || !position.entryPrice || !position.qty) {
    return 0;
  }
  if (position.side === 'SELL') {
    return (position.entryPrice - markPrice) * position.qty;
  }
  return (markPrice - position.entryPrice) * position.qty;
}

export const useBotStore = create((set, get) => ({
  // Global state
  selectedSymbol: '',
  wsStatus: 'DISCONNECTED',
  isSimulated: false,
  isStopped: false,
  logs: [],
  balances: {},

  // Per-bot state map: { AVNTUSDT: {...}, BTCUSDT: {...} }
  bots: {},

  // Metrics (global)
  bybitLatencyMs: 0,
  grpcLatencyMs: 0,
  goCpu: 0.0,
  goMem: 0.0,
  pyCpu: 0.0,
  pyMem: 0.0,

  // Backtest
  backtestDone: false,
  backtestSummary: null,

  setWsStatus: (status) => set({ wsStatus: status }),

  selectSymbol: (symbol) => set({ selectedSymbol: symbol }),

  addSystemLog: (message) => set((state) => {
    const ts = new Date().toLocaleTimeString();
    const nextLogs = [`${ts} ${message}`, ...state.logs].slice(0, 150);
    return { logs: nextLogs };
  }),

  // Get the currently selected bot's state
  getSelectedBot: () => {
    const state = get();
    return state.bots[state.selectedSymbol] || emptyBotState();
  },

  // Get all symbol names
  getSymbols: () => {
    return Object.keys(get().bots);
  },

  // Unified P&L across all bots
  getTotalPnl: () => {
    const state = get();
    let totalRealized = 0;
    let totalUnrealized = 0;
    for (const sym of Object.keys(state.bots)) {
      totalRealized += state.bots[sym].realizedPnl || 0;
      totalUnrealized += state.bots[sym].unrealizedPnl || 0;
    }
    return { totalRealized, totalUnrealized };
  },

  // Apply multi-bot telemetry from the new payload format
  applyMultiTelemetry: (payload) => set((state) => {
    const nextBots = { ...state.bots };

    // Process each bot's telemetry
    const botsPayload = payload.bots || {};
    for (const [sym, botData] of Object.entries(botsPayload)) {
      const existing = nextBots[sym] || emptyBotState();

      const bids = Array.isArray(botData.bids) ? botData.bids : existing.bids;
      const asks = Array.isArray(botData.asks) ? botData.asks : existing.asks;
      const bestBid = bids[0]?.[0] || 0;
      const bestAsk = asks[0]?.[0] || 0;
      const midPrice = bestBid && bestAsk ? (bestBid + bestAsk) / 2 : 0;
      const eventTimeSec = Math.floor(Date.now() / 1000);

      // Position from telemetry
      const hasPositionInPayload = typeof botData.hasPosition === 'boolean';
      const nextPosition = hasPositionInPayload
        ? {
          hasPosition: Boolean(botData.hasPosition),
          side: botData.positionSide || '',
          entryPrice: Number(botData.positionEntry || 0),
          qty: Number(botData.positionQty || 0),
          tpPrice: Number(botData.tpPrice || 0),
          peakPrice: Number(botData.peakPrice || 0),
        }
        : existing.position;

      const hadPosition = existing.position.hasPosition;
      const hasPosition = nextPosition.hasPosition;

      let trades = [...existing.trades];
      let realizedPnl = existing.realizedPnl;
      let currentTradeId = existing.currentTradeId;
      let processedFills = existing.processedFills;
      let usedExplicitFill = false;

      // Check for fill events (global lastFill matching this symbol)
      const fill = payload.lastFill;
      if (fill?.orderId && fill?.symbol === sym && !processedFills[fill.orderId]) {
        usedExplicitFill = true;
        processedFills = { ...processedFills, [fill.orderId]: true };
        const fillTimeMs = fill.timestampNs
          ? Math.floor(Number(fill.timestampNs) / 1_000_000)
          : Date.now();

        if (String(fill.side || '').toUpperCase() === 'BUY') {
          const id = `trade_${fill.orderId}`;
          currentTradeId = id;
          trades = [{
            id,
            symbol: sym,
            side: 'BUY',
            qty: Number(fill.quantity || 0),
            entryPrice: Number(fill.price || 0),
            exitPrice: null,
            openedAt: fillTimeMs,
            closedAt: null,
            realizedPnl: null,
            status: 'OPEN',
            source: 'fill',
          }, ...trades];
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

      // Detect position open via telemetry
      if (!usedExplicitFill && !hadPosition && hasPosition) {
        const eventTimeMs = Date.now();
        const id = `trade_${eventTimeMs}`;
        currentTradeId = id;
        trades = [{
          id,
          symbol: sym,
          side: nextPosition.side || 'BUY',
          qty: nextPosition.qty,
          entryPrice: nextPosition.entryPrice,
          exitPrice: null,
          openedAt: eventTimeMs,
          closedAt: null,
          realizedPnl: null,
          status: 'OPEN',
          source: 'telemetry',
        }, ...trades];
      }

      // Detect position close via telemetry
      if (!usedExplicitFill && hadPosition && !hasPosition && currentTradeId) {
        trades = trades.map((trade) => {
          if (trade.id !== currentTradeId || trade.status !== 'OPEN') return trade;
          const exitPrice = midPrice || trade.entryPrice;
          const side = trade.side || 'BUY';
          const pnl = side === 'SELL'
            ? (trade.entryPrice - exitPrice) * trade.qty
            : (exitPrice - trade.entryPrice) * trade.qty;
          realizedPnl += pnl;
          return {
            ...trade,
            exitPrice,
            closedAt: Date.now(),
            realizedPnl: pnl,
            status: 'CLOSED',
          };
        });
        currentTradeId = null;
      }

      const unrealizedPnl = pnlFromPosition(nextPosition, midPrice);

      // Price series
      let priceSeries = [...existing.priceSeries];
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

      nextBots[sym] = {
        bids,
        asks,
        priceSeries,
        trades,
        orders: Array.isArray(botData.orders) ? botData.orders : existing.orders,
        position: nextPosition,
        realizedPnl,
        unrealizedPnl,
        capital: botData.capital ?? existing.capital,
        wallSensitivity: botData.wallSensitivity ?? existing.wallSensitivity,
        stdThreshold: botData.stdThreshold ?? existing.stdThreshold,
        riskThreshold: botData.riskThreshold ?? existing.riskThreshold,
        isActive: botData.isActive ?? existing.isActive,
        supportWall: botData.supportWall ?? existing.supportWall,
        resistanceWall: botData.resistanceWall ?? existing.resistanceWall,
        currentTradeId,
        processedFills,
      };
    }

    // Auto-select first symbol if none selected
    let selectedSymbol = state.selectedSymbol;
    const symbols = Object.keys(nextBots);
    if ((!selectedSymbol || !nextBots[selectedSymbol]) && symbols.length > 0) {
      selectedSymbol = symbols[0];
    }

    return {
      bots: nextBots,
      selectedSymbol,
      balances: payload.balances ?? state.balances,
      isSimulated: payload.isSimulated ?? state.isSimulated,
      isStopped: payload.isStopped ?? state.isStopped,
      logs: Array.isArray(payload.logs) ? payload.logs : state.logs,
      bybitLatencyMs: payload.bybitLatencyMs ?? state.bybitLatencyMs,
      grpcLatencyMs: payload.grpcLatencyMs ?? state.grpcLatencyMs,
      goCpu: payload.goCpu ?? state.goCpu,
      goMem: payload.goMem ?? state.goMem,
      pyCpu: payload.pyCpu ?? state.pyCpu,
      pyMem: payload.pyMem ?? state.pyMem,
      backtestDone: payload.backtestDone ?? state.backtestDone,
      backtestSummary: payload.backtestSummary || state.backtestSummary,
    };
  }),

  addOrder: (order) => set((state) => {
    const sym = order.symbol || state.selectedSymbol;
    const bot = state.bots[sym];
    if (!bot) return {};
    return {
      bots: {
        ...state.bots,
        [sym]: {
          ...bot,
          orders: [{
            id: `order_${Date.now()}`,
            createdAt: Date.now(),
            status: 'SUBMITTED',
            ...order,
          }, ...bot.orders].slice(0, 100),
        },
      },
    };
  }),

  applyManualSpotOrder: (order) => set((state) => {
    const sym = order.symbol || state.selectedSymbol;
    const bot = state.bots[sym];
    if (!bot) return {};

    const side = order.side.toUpperCase();
    const markPrice = bot.bids[0]?.[0] && bot.asks[0]?.[0]
      ? (bot.bids[0][0] + bot.asks[0][0]) / 2
      : Number(order.price || 0);

    let trades = [...bot.trades];
    let position = { ...bot.position };
    let realizedPnl = bot.realizedPnl;
    let currentTradeId = bot.currentTradeId;
    const now = Date.now();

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
        symbol: sym,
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
        if (trade.id !== currentTradeId || trade.status !== 'OPEN') return trade;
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
      bots: {
        ...state.bots,
        [sym]: {
          ...bot,
          trades,
          position,
          realizedPnl,
          currentTradeId,
          unrealizedPnl: pnlFromPosition(position, markPrice),
        },
      },
    };
  }),

  // Remove a bot from frontend state
  removeBot: (symbol) => set((state) => {
    const nextBots = { ...state.bots };
    delete nextBots[symbol];
    let selectedSymbol = state.selectedSymbol;
    if (selectedSymbol === symbol) {
      const remaining = Object.keys(nextBots);
      selectedSymbol = remaining.length > 0 ? remaining[0] : '';
    }
    return { bots: nextBots, selectedSymbol };
  }),
}));
