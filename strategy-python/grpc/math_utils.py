import numpy as np
from numba import njit

@njit(cache=True)
def calculate_weighted_obi(bids_prices: np.ndarray, bids_qtys: np.ndarray, 
                             asks_prices: np.ndarray, asks_qtys: np.ndarray) -> float:
    """
    Calculates the Weighted Order Book Imbalance (OBI).
    Levels closer to the mid-price are given higher weights.
    """
    if len(bids_prices) == 0 or len(asks_prices) == 0:
        return 0.0
        
    mid_price = (bids_prices[0] + asks_prices[0]) / 2.0
    
    weighted_bids_sum = 0.0
    weighted_asks_sum = 0.0
    
    # Calculate weighted bids
    for i in range(len(bids_prices)):
        dist = max(0.01, mid_price - bids_prices[i])
        weight = 1.0 / dist
        weighted_bids_sum += bids_qtys[i] * weight
        
    # Calculate weighted asks
    for i in range(len(asks_prices)):
        dist = max(0.01, asks_prices[i] - mid_price)
        weight = 1.0 / dist
        weighted_asks_sum += asks_qtys[i] * weight
        
    total_weight = weighted_bids_sum + weighted_asks_sum
    if total_weight == 0.0:
        return 0.0
        
    return (weighted_bids_sum - weighted_asks_sum) / total_weight

@njit(cache=True)
def detect_walls(prices: np.ndarray, qtys: np.ndarray, std_threshold: float = 3.0):
    """
    Scans the order book side (bids or asks) to detect price levels with extreme volumes
    exceeding (mean + std_threshold * std_dev).
    Returns list of indices that represent walls.
    """
    if len(qtys) < 2:
        return np.empty(0, dtype=np.int64)
        
    mean_val = np.mean(qtys)
    std_val = np.std(qtys)
    
    limit = mean_val + std_threshold * std_val
    
    wall_indices = []
    for i in range(len(qtys)):
        if qtys[i] >= limit and qtys[i] > 0.0:
            wall_indices.append(i)
            
    return np.array(wall_indices, dtype=np.int64)

@njit(cache=True)
def calculate_wall_mid(buy_wall_prices: np.ndarray, buy_wall_qtys: np.ndarray,
                       sell_wall_prices: np.ndarray, sell_wall_qtys: np.ndarray,
                       nominal_mid: float) -> float:
    """
    Calculates the asymmetric Wall Mid price by averaging the strongest buy and sell walls.
    Falls back to nominal mid if no walls are detected.
    """
    has_buy = len(buy_wall_prices) > 0
    has_sell = len(sell_wall_prices) > 0
    
    if not has_buy and not has_sell:
        return nominal_mid
        
    largest_buy_price = 0.0
    largest_buy_qty = -1.0
    for i in range(len(buy_wall_prices)):
        if buy_wall_qtys[i] > largest_buy_qty:
            largest_buy_qty = buy_wall_qtys[i]
            largest_buy_price = buy_wall_prices[i]
            
    largest_sell_price = 0.0
    largest_sell_qty = -1.0
    for i in range(len(sell_wall_prices)):
        if sell_wall_qtys[i] > largest_sell_qty:
            largest_sell_qty = sell_wall_qtys[i]
            largest_sell_price = sell_wall_prices[i]
            
    if has_buy and has_sell:
        # Average of strongest walls
        return (largest_buy_price + largest_sell_price) / 2.0
    elif has_buy:
        # Bias mid price towards the buy wall
        return (largest_buy_price + nominal_mid) / 2.0
    else:
        # Bias mid price towards the sell wall
        return (largest_sell_price + nominal_mid) / 2.0

@njit(cache=True)
def calculate_ofi(prev_bid_price: float, prev_bid_qty: float, curr_bid_price: float, curr_bid_qty: float,
                  prev_ask_price: float, prev_ask_qty: float, curr_ask_price: float, curr_ask_qty: float) -> float:
    """
    Calculates Level 1 Order Flow Imbalance (OFI) between consecutive states.
    """
    # Bid side change
    if curr_bid_price > prev_bid_price:
        delta_v_b = curr_bid_qty
    elif curr_bid_price == prev_bid_price:
        delta_v_b = curr_bid_qty - prev_bid_qty
    else:
        delta_v_b = -prev_bid_qty

    # Ask side change
    if curr_ask_price > prev_ask_price:
        delta_v_a = -prev_ask_qty
    elif curr_ask_price == prev_ask_price:
        delta_v_a = curr_ask_qty - prev_ask_qty
    else:
        delta_v_a = curr_ask_qty

    return delta_v_b - delta_v_a
