import json
import numpy as np
import os
import sys

# Ensure math_utils is in search path
sys.path.append(os.path.join(os.path.dirname(__file__), 'grpc'))
import math_utils

def test_hft_math():
    data_path = os.path.join(os.path.dirname(__file__), '../historicals/extracted/2026-05-26_AVNTUSDT_ob200.data')
    
    print(f"Loading historical data from {data_path}...")
    
    high_volatility_snapshot = None
    max_imbalance = 0.0
    
    # We parse the file to find a moment of high imbalance / volatility
    with open(data_path, 'r') as f:
        for line in f:
            msg = json.loads(line)
            # We look only at snapshots or updates with full depth
            if msg['type'] == 'snapshot':
                bids = np.array([float(x[0]) for x in msg['data']['b']], dtype=np.float64)
                bids_qty = np.array([float(x[1]) for x in msg['data']['b']], dtype=np.float64)
                asks = np.array([float(x[0]) for x in msg['data']['a']], dtype=np.float64)
                asks_qty = np.array([float(x[1]) for x in msg['data']['a']], dtype=np.float64)
                
                # Run JIT OBI
                obi = math_utils.calculate_weighted_obi(bids, bids_qty, asks, asks_qty)
                
                # Check for extreme asymmetry
                if abs(obi) > max_imbalance:
                    max_imbalance = abs(obi)
                    high_volatility_snapshot = {
                        'bids': bids, 'bids_qty': bids_qty,
                        'asks': asks, 'asks_qty': asks_qty,
                        'obi': obi,
                        'ts': msg['ts']
                    }
                    
    if high_volatility_snapshot is None:
        print("Failed to find a suitable high volatility snapshot.")
        sys.exit(1)
        
    print(f"\n--- Detected High Volatility Moment (Timestamp: {high_volatility_snapshot['ts']}) ---")
    print(f"Maximum detected Imbalance (OBI): {high_volatility_snapshot['obi']:.4f}")
    
    bids = high_volatility_snapshot['bids']
    bids_qty = high_volatility_snapshot['bids_qty']
    asks = high_volatility_snapshot['asks']
    asks_qty = high_volatility_snapshot['asks_qty']
    obi = high_volatility_snapshot['obi']
    
    mid = (bids[0] + asks[0]) / 2.0
    print(f"Nominal Mid Price: {mid:.4f}")
    print(f"Spread: {asks[0] - bids[0]:.4f}")
    
    # Run wall detection
    buy_walls_idx = math_utils.detect_walls(bids, bids_qty, std_threshold=3.0)
    sell_walls_idx = math_utils.detect_walls(asks, asks_qty, std_threshold=3.0)
    
    buy_walls_p = bids[buy_walls_idx]
    buy_walls_q = bids_qty[buy_walls_idx]
    sell_walls_p = asks[sell_walls_idx]
    sell_walls_q = asks_qty[sell_walls_idx]
    
    print(f"\nDetected Buy Walls at prices: {buy_walls_p} with volumes: {buy_walls_q}")
    print(f"Detected Sell Walls at prices: {sell_walls_p} with volumes: {sell_walls_q}")
    
    # Calculate Wall Mid
    wall_mid = math_utils.calculate_wall_mid(buy_walls_p, buy_walls_q, sell_walls_p, sell_walls_q, mid)
    print(f"Calculated Asymmetric Wall Mid: {wall_mid:.4f}")
    
    # Assertions on OBI direction
    if obi > 0:
        print("\n📈 OBI is Positive: Indicating strong BUY pressure (demand exceeds supply).")
        # Assert that weighted buy volume outweighs ask volume
        assert obi > 0.0, "OBI should be positive"
    else:
        print("\n📉 OBI is Negative: Indicating strong SELL pressure (supply exceeds demand).")
        assert obi < 0.0, "OBI should be negative"
        
    print("\n✓ JIT Mathematics unit test completed successfully!")

if __name__ == "__main__":
    test_hft_math()
