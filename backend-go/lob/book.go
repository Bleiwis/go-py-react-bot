package lob

import (
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	pb "github.com/lewisbernal/trading-bot/backend-go/grpc/trading"
)

// OrderBook represents a Limit Order Book maintained in RAM.
type OrderBook struct {
	Symbol       string
	bids         map[float64]float64 // price -> quantity
	asks         map[float64]float64 // price -> quantity
	seq          uint64
	mu           sync.RWMutex
	lastUpdateNs int64
}

// NewOrderBook initializes an empty OrderBook.
func NewOrderBook(symbol string) *OrderBook {
	return &OrderBook{
		Symbol: symbol,
		bids:   make(map[float64]float64),
		asks:   make(map[float64]float64),
		seq:    0,
	}
}

// Update applies orderbook snapshot/delta price levels received from the exchange.
func (ob *OrderBook) Update(bids [][]string, asks [][]string, isSnapshot bool, seqOpt ...uint64) {
	ob.mu.Lock()
	defer ob.mu.Unlock()

	if len(seqOpt) > 0 {
		ob.seq = seqOpt[0]
	}

	if isSnapshot {
		clear(ob.bids)
		clear(ob.asks)
	}

	// Update Bids
	for _, bid := range bids {
		if len(bid) < 2 {
			continue
		}
		price, _ := strconv.ParseFloat(bid[0], 64)
		qty, _ := strconv.ParseFloat(bid[1], 64)

		if qty == 0.0 {
			delete(ob.bids, price)
		} else {
			ob.bids[price] = qty
		}
	}

	// Update Asks
	for _, ask := range asks {
		if len(ask) < 2 {
			continue
		}
		price, _ := strconv.ParseFloat(ask[0], 64)
		qty, _ := strconv.ParseFloat(ask[1], 64)

		if qty == 0.0 {
			delete(ob.asks, price)
		} else {
			ob.asks[price] = qty
		}
	}

	atomic.StoreInt64(&ob.lastUpdateNs, time.Now().UnixNano())
}

// GetSequence returns the latest exchange sequence applied to the order book.
func (ob *OrderBook) GetSequence() uint64 {
	ob.mu.RLock()
	defer ob.mu.RUnlock()
	return ob.seq
}

// GetSnapshot returns the top N bids (sorted descending) and asks (sorted ascending) as pb.LimitLevel elements.
func (ob *OrderBook) GetSnapshot(depth int) ([]*pb.LimitLevel, []*pb.LimitLevel) {
	type level struct {
		price float64
		qty   float64
	}

	ob.mu.RLock()
	bidLevels := make([]level, 0, len(ob.bids))
	for p, q := range ob.bids {
		bidLevels = append(bidLevels, level{price: p, qty: q})
	}
	askLevels := make([]level, 0, len(ob.asks))
	for p, q := range ob.asks {
		askLevels = append(askLevels, level{price: p, qty: q})
	}
	ob.mu.RUnlock()

	// Sort Bid levels (highest to lowest)
	sort.Slice(bidLevels, func(i, j int) bool {
		return bidLevels[i].price > bidLevels[j].price
	})

	// Sort Ask levels (lowest to highest)
	sort.Slice(askLevels, func(i, j int) bool {
		return askLevels[i].price < askLevels[j].price
	})

	// Build the Bid slices up to target depth
	nBids := depth
	if len(bidLevels) < nBids {
		nBids = len(bidLevels)
	}
	pbBids := make([]*pb.LimitLevel, nBids)
	for i := 0; i < nBids; i++ {
		l := bidLevels[i]
		pbBids[i] = &pb.LimitLevel{
			Price:    l.price,
			Quantity: l.qty,
		}
	}

	// Build the Ask slices up to target depth
	nAsks := depth
	if len(askLevels) < nAsks {
		nAsks = len(askLevels)
	}
	pbAsks := make([]*pb.LimitLevel, nAsks)
	for i := 0; i < nAsks; i++ {
		l := askLevels[i]
		pbAsks[i] = &pb.LimitLevel{
			Price:    l.price,
			Quantity: l.qty,
		}
	}

	return pbBids, pbAsks
}

// Reset clears the bids/asks map and changes the symbol.
func (ob *OrderBook) Reset(symbol string) {
	ob.mu.Lock()
	defer ob.mu.Unlock()
	ob.Symbol = symbol
	ob.seq = 0
	clear(ob.bids)
	clear(ob.asks)
	atomic.StoreInt64(&ob.lastUpdateNs, time.Now().UnixNano())
}

// LastUpdateNs returns the timestamp (ns) of the latest book mutation.
func (ob *OrderBook) LastUpdateNs() int64 {
	return atomic.LoadInt64(&ob.lastUpdateNs)
}

// GetShmSnapshot returns the top N bids (sorted descending) and asks (sorted ascending) as ShmLimitLevel elements.
func (ob *OrderBook) GetShmSnapshot(depth int) ([]ShmLimitLevel, []ShmLimitLevel) {
	type level struct {
		price float64
		qty   float64
	}

	ob.mu.RLock()
	bidLevels := make([]level, 0, len(ob.bids))
	for p, q := range ob.bids {
		bidLevels = append(bidLevels, level{price: p, qty: q})
	}
	askLevels := make([]level, 0, len(ob.asks))
	for p, q := range ob.asks {
		askLevels = append(askLevels, level{price: p, qty: q})
	}
	ob.mu.RUnlock()

	// Sort Bid levels (highest to lowest)
	sort.Slice(bidLevels, func(i, j int) bool {
		return bidLevels[i].price > bidLevels[j].price
	})

	// Sort Ask levels (lowest to highest)
	sort.Slice(askLevels, func(i, j int) bool {
		return askLevels[i].price < askLevels[j].price
	})

	// Build the Bid slices up to target depth
	nBids := depth
	if len(bidLevels) < nBids {
		nBids = len(bidLevels)
	}
	shmBids := make([]ShmLimitLevel, nBids)
	for i := 0; i < nBids; i++ {
		l := bidLevels[i]
		shmBids[i] = ShmLimitLevel{
			Price:    l.price,
			Quantity: l.qty,
		}
	}

	// Build the Ask slices up to target depth
	nAsks := depth
	if len(askLevels) < nAsks {
		nAsks = len(askLevels)
	}
	shmAsks := make([]ShmLimitLevel, nAsks)
	for i := 0; i < nAsks; i++ {
		l := askLevels[i]
		shmAsks[i] = ShmLimitLevel{
			Price:    l.price,
			Quantity: l.qty,
		}
	}

	return shmBids, shmAsks
}
