package lob

import (
	"sort"
	"strconv"
	"sync"

	pb "github.com/lewisbernal/trading-bot/backend-go/grpc/trading"
)

// OrderBook represents a Limit Order Book maintained in RAM.
type OrderBook struct {
	Symbol string
	bids   map[float64]float64 // price -> quantity
	asks   map[float64]float64 // price -> quantity
	mu     sync.RWMutex
}

// NewOrderBook initializes an empty OrderBook.
func NewOrderBook(symbol string) *OrderBook {
	return &OrderBook{
		Symbol: symbol,
		bids:   make(map[float64]float64),
		asks:   make(map[float64]float64),
	}
}

// Update applies orderbook snapshot/delta price levels received from the exchange.
func (ob *OrderBook) Update(bids [][]string, asks [][]string, isSnapshot bool) {
	ob.mu.Lock()
	defer ob.mu.Unlock()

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
}

// GetSnapshot returns the top N bids (sorted descending) and asks (sorted ascending) as pb.LimitLevel elements.
func (ob *OrderBook) GetSnapshot(depth int) ([]*pb.LimitLevel, []*pb.LimitLevel) {
	ob.mu.RLock()
	defer ob.mu.RUnlock()

	// Extract and sort Bid prices (highest to lowest)
	bidPrices := make([]float64, 0, len(ob.bids))
	for p := range ob.bids {
		bidPrices = append(bidPrices, p)
	}
	sort.Slice(bidPrices, func(i, j int) bool {
		return bidPrices[i] > bidPrices[j]
	})

	// Extract and sort Ask prices (lowest to highest)
	askPrices := make([]float64, 0, len(ob.asks))
	for p := range ob.asks {
		askPrices = append(askPrices, p)
	}
	sort.Float64s(askPrices)

	// Build the Bid slices up to target depth
	nBids := depth
	if len(bidPrices) < nBids {
		nBids = len(bidPrices)
	}
	pbBids := make([]*pb.LimitLevel, nBids)
	for i := 0; i < nBids; i++ {
		p := bidPrices[i]
		pbBids[i] = &pb.LimitLevel{
			Price:    p,
			Quantity: ob.bids[p],
		}
	}

	// Build the Ask slices up to target depth
	nAsks := depth
	if len(askPrices) < nAsks {
		nAsks = len(askPrices)
	}
	pbAsks := make([]*pb.LimitLevel, nAsks)
	for i := 0; i < nAsks; i++ {
		p := askPrices[i]
		pbAsks[i] = &pb.LimitLevel{
			Price:    p,
			Quantity: ob.asks[p],
		}
	}

	return pbBids, pbAsks
}

// Reset clears the bids/asks map and changes the symbol.
func (ob *OrderBook) Reset(symbol string) {
	ob.mu.Lock()
	defer ob.mu.Unlock()
	ob.Symbol = symbol
	clear(ob.bids)
	clear(ob.asks)
}

// GetShmSnapshot returns the top N bids (sorted descending) and asks (sorted ascending) as ShmLimitLevel elements.
func (ob *OrderBook) GetShmSnapshot(depth int) ([]ShmLimitLevel, []ShmLimitLevel) {
	ob.mu.RLock()
	defer ob.mu.RUnlock()

	// Extract and sort Bid prices (highest to lowest)
	bidPrices := make([]float64, 0, len(ob.bids))
	for p := range ob.bids {
		bidPrices = append(bidPrices, p)
	}
	sort.Slice(bidPrices, func(i, j int) bool {
		return bidPrices[i] > bidPrices[j]
	})

	// Extract and sort Ask prices (lowest to highest)
	askPrices := make([]float64, 0, len(ob.asks))
	for p := range ob.asks {
		askPrices = append(askPrices, p)
	}
	sort.Float64s(askPrices)

	// Build the Bid slices up to target depth
	nBids := depth
	if len(bidPrices) < nBids {
		nBids = len(bidPrices)
	}
	shmBids := make([]ShmLimitLevel, nBids)
	for i := 0; i < nBids; i++ {
		p := bidPrices[i]
		shmBids[i] = ShmLimitLevel{
			Price:    p,
			Quantity: ob.bids[p],
		}
	}

	// Build the Ask slices up to target depth
	nAsks := depth
	if len(askPrices) < nAsks {
		nAsks = len(askPrices)
	}
	shmAsks := make([]ShmLimitLevel, nAsks)
	for i := 0; i < nAsks; i++ {
		p := askPrices[i]
		shmAsks[i] = ShmLimitLevel{
			Price:    p,
			Quantity: ob.asks[p],
		}
	}

	return shmBids, shmAsks
}


