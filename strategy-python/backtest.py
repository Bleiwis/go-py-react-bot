import numpy as np
import hftbacktest as hbt
from hftbacktest import BacktestAsset, HashMapMarketDepthBacktest, GTX, LIMIT
from numba import njit
import sys
import os

# Adjust path to find grpc/math_utils avoiding collision with system grpc package
sys.path.append(os.path.join(os.path.dirname(os.path.abspath(__file__)), 'grpc'))
from math_utils import calculate_weighted_obi, detect_walls, calculate_wall_mid

@njit
def run_strategy(hbt_inst):
    # Initialize strategy state
    active_buy_id = np.uint64(0)
    active_buy_price = 0.0
    active_sell_id = np.uint64(0)
    active_sell_price = 0.0
    
    next_order_id = np.uint64(1)
    
    tick_size = hbt_inst.depth(0).tick_size
    lot_size = hbt_inst.depth(0).lot_size
    
    # Preallocate buffers for depth
    max_levels = 20
    bids_prices = np.zeros(max_levels, dtype=np.float64)
    bids_qtys = np.zeros(max_levels, dtype=np.float64)
    asks_prices = np.zeros(max_levels, dtype=np.float64)
    asks_qtys = np.zeros(max_levels, dtype=np.float64)
    
    total_steps = 0
    fills_count = 0
    cancellations_count = 0
    submissions_count = 0
    
    print("Starting strategy simulation loop...")
    
    # Run backtest loop
    # elapse advances the time. If it returns 1, we reached the end of the data.
    # We step by 100ms (100,000,000 ns)
    while hbt_inst.elapse(100_000_000) == 0:
        total_steps += 1
        
        depth = hbt_inst.depth(0)
        best_bid = depth.best_bid
        best_ask = depth.best_ask
        
        if np.isnan(best_bid) or np.isnan(best_ask):
            continue
            
        # Extract top levels of the book for bids
        i = 0
        price_tick = depth.best_bid_tick
        while i < max_levels and price_tick >= 0:
            qty = depth.bid_qty_at_tick(price_tick)
            if qty > 0:
                bids_prices[i] = price_tick * tick_size
                bids_qtys[i] = qty
                i += 1
            price_tick -= 1
        bids_len = i
        
        # Extract top levels of the book for asks
        i = 0
        price_tick = depth.best_ask_tick
        # Limit search space to 1000 ticks to avoid any potential infinite loop
        while i < max_levels and price_tick <= depth.best_ask_tick + 1000:
            qty = depth.ask_qty_at_tick(price_tick)
            if qty > 0:
                asks_prices[i] = price_tick * tick_size
                asks_qtys[i] = qty
                i += 1
            price_tick += 1
        asks_len = i
        
        if bids_len == 0 or asks_len == 0:
            continue
            
        # Slice views
        b_prices = bids_prices[:bids_len]
        b_qtys = bids_qtys[:bids_len]
        a_prices = asks_prices[:asks_len]
        a_qtys = asks_qtys[:asks_len]
        
        # Run quantitative math functions
        obi = calculate_weighted_obi(b_prices, b_qtys, a_prices, a_qtys)
        buy_walls = detect_walls(b_prices, b_qtys, 2.5) # Using 2.5 std dev threshold
        sell_walls = detect_walls(a_prices, a_qtys, 2.5)
        
        nominal_mid = (best_bid + best_ask) / 2.0
        wall_mid = calculate_wall_mid(
            b_prices[buy_walls], b_qtys[buy_walls],
            a_prices[sell_walls], a_qtys[sell_walls],
            nominal_mid
        )
        
        # Current position
        position = hbt_inst.position(0)
        
        # Determine target entry prices based on walls (Penny Jumping)
        target_buy_price = 0.0
        if len(buy_walls) > 0:
            # Jump ahead of the strongest or nearest buy wall
            target_buy_price = b_prices[buy_walls[0]] + tick_size
        else:
            target_buy_price = best_bid
            
        target_sell_price = 0.0
        if len(sell_walls) > 0:
            # Jump ahead of the strongest or nearest sell wall
            target_sell_price = a_prices[sell_walls[0]] - tick_size
        else:
            target_sell_price = best_ask
            
        # Ensure our limit orders do not cross the spread (Taker evasion assertion)
        if target_buy_price >= best_ask:
            target_buy_price = best_bid
        if target_sell_price <= best_bid:
            target_sell_price = best_ask
            
        # Clean target prices to tick grid precision
        target_buy_price = round(target_buy_price / tick_size) * tick_size
        target_sell_price = round(target_sell_price / tick_size) * tick_size
        
        # Check active order statuses
        orders_dict = hbt_inst.orders(0)
        
        # Check Buy Order
        if active_buy_id > np.uint64(0):
            ord_obj = orders_dict.get(active_buy_id)
            if ord_obj is None:
                # Order filled or cancelled — no longer in book
                active_buy_id = np.uint64(0)
            elif not ord_obj.cancellable:
                # Filled or inactive
                active_buy_id = np.uint64(0)
            elif abs(active_buy_price - target_buy_price) > 0.00001:
                # Price moved, cancel it to replace/trail
                hbt_inst.cancel(0, active_buy_id, False)
                cancellations_count += 1
                active_buy_id = np.uint64(0)
                    
        # Check Sell Order
        if active_sell_id > np.uint64(0):
            ord_obj = orders_dict.get(active_sell_id)
            if ord_obj is None:
                active_sell_id = np.uint64(0)
            elif not ord_obj.cancellable:
                active_sell_id = np.uint64(0)
            elif abs(active_sell_price - target_sell_price) > 0.00001:
                hbt_inst.cancel(0, active_sell_id, False)
                cancellations_count += 1
                active_sell_id = np.uint64(0)
                    
        # Submit new orders if OBI indicates imbalance and position is within bounds
        # Max position size = 10,000 units
        trade_qty = 1000.0
        
        # Placing BUY order if OBI indicates buying interest
        if active_buy_id == np.uint64(0) and obi > 0.25 and position < 10000.0:
            active_buy_id = next_order_id
            active_buy_price = target_buy_price
            next_order_id += np.uint64(1)
            hbt_inst.submit_buy_order(
                0,
                active_buy_id,
                active_buy_price,
                trade_qty,
                GTX, # PostOnly (Maker-only)
                LIMIT,
                False # Asynchronous execution
            )
            submissions_count += 1
            
        # Placing SELL order if OBI indicates selling interest
        if active_sell_id == np.uint64(0) and obi < -0.25 and position > -10000.0:
            active_sell_id = next_order_id
            active_sell_price = target_sell_price
            next_order_id += np.uint64(1)
            hbt_inst.submit_sell_order(
                0,
                active_sell_id,
                active_sell_price,
                trade_qty,
                GTX, # PostOnly
                LIMIT,
                False
            )
            submissions_count += 1
            
    print("Simulation finished. Steps processed:", total_steps)
    return submissions_count, cancellations_count

def run_backtest_simulation():
    npz_file = '/Users/lewisbernal/Documents/develop/personal/go-py-react-bot/historicals/extracted/2026-05-26_AVNTUSDT_ob200.npz'
    if not os.path.exists(npz_file):
        print(f"Error: npz file not found at {npz_file}")
        return
        
    asset = (
        BacktestAsset()
        .data([npz_file])
        .linear_asset(1.0)
        .constant_order_latency(10_000_000, 10_000_000) # 10ms
        .tick_size(0.0001)
        .lot_size(0.1)
        .risk_adverse_queue_model()
        .trading_value_fee_model(0.0002, 0.0005) # Maker fee 0.02%, Taker fee 0.05%
    )
    
    hbt_inst = HashMapMarketDepthBacktest([asset])
    
    sub, canc = run_strategy(hbt_inst)
    
    # Retrieve performance results
    state = hbt_inst.state_values(0)
    print("\n========= BACKTEST RESULTS =========")
    print(f"Final Balance:    ${state.balance:.2f}")
    print(f"Final Position:   {state.position:.2f}")
    print(f"Total Fee Paid:   ${state.fee:.4f}")
    print(f"Total Trades:     {state.num_trades}")
    print(f"Submissions:      {sub}")
    print(f"Cancellations:    {canc}")
    
    # Calculate Max Drawdown (MDD) based on equity curve
    # Note: hftbacktest v2 does not automatically keep the historical equity curve unless we record it.
    # But we can calculate final net profit:
    # Net Profit = Balance - Initial Balance (assuming Initial Balance is 0)
    # We can print standard metrics:
    print(f"Net Profit:       ${state.balance:.2f}")

if __name__ == '__main__':
    run_backtest_simulation()
