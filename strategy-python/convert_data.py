import json
import numpy as np
import hftbacktest as hbt
import sys
import os

def convert_data(input_path, output_path):
    print(f"Reading raw data from {input_path}...")
    
    events_list = []
    
    # We pre-define the flags for efficiency
    # hftbacktest v2 requires BOTH EXCH_EVENT and LOCAL_EVENT copies of each event
    EXCH = hbt.EXCH_EVENT
    LOCAL = hbt.LOCAL_EVENT
    BUY = hbt.BUY_EVENT
    SELL = hbt.SELL_EVENT
    SNAP = hbt.DEPTH_SNAPSHOT_EVENT
    DELTA = hbt.DEPTH_EVENT
    CLEAR = hbt.DEPTH_CLEAR_EVENT
    
    line_count = 0
    is_first_snapshot = True
    
    with open(input_path, 'r') as f:
        for line in f:
            line_count += 1
            if line_count % 50000 == 0:
                print(f"  Processed {line_count} lines...")
                
            try:
                msg = json.loads(line)
            except Exception as e:
                print(f"  Skipping malformed JSON line {line_count}: {e}")
                continue
                
            msg_type = msg.get('type')
            ts = msg.get('ts', 0)
            cts = msg.get('cts', ts)
            
            # Convert milliseconds to nanoseconds
            exch_ts = int(cts) * 1_000_000
            local_ts = int(ts) * 1_000_000
            
            # Enforce local_ts >= exch_ts
            if local_ts < exch_ts:
                local_ts = exch_ts
            
            data = msg.get('data', {})
            bids = data.get('b', [])
            asks = data.get('a', [])
            
            if msg_type == 'snapshot':
                base_flag = SNAP
                # Add DEPTH_CLEAR events before the first snapshot
                if is_first_snapshot:
                    is_first_snapshot = False
                    clear_ts = exch_ts - 1
                    clear_lts = local_ts - 1
                    # EXCH clear
                    events_list.append((EXCH | CLEAR, clear_ts, clear_lts, 0.0, 0.0, 0, 0, 0.0))
                    # LOCAL clear
                    events_list.append((LOCAL | CLEAR, clear_ts, clear_lts, 0.0, 0.0, 0, 0, 0.0))
            else:
                base_flag = DELTA
                
            # Add bids (both EXCH and LOCAL copies)
            for p_str, q_str in bids:
                px = float(p_str)
                qty = float(q_str)
                # EXCH event
                events_list.append((EXCH | base_flag | BUY, exch_ts, local_ts, px, qty, 0, 0, 0.0))
                # LOCAL event (same data, slightly delayed local_ts to simulate feed latency)
                events_list.append((LOCAL | base_flag | BUY, exch_ts, local_ts, px, qty, 0, 0, 0.0))
                
            # Add asks (both EXCH and LOCAL copies)
            for p_str, q_str in asks:
                px = float(p_str)
                qty = float(q_str)
                # EXCH event
                events_list.append((EXCH | base_flag | SELL, exch_ts, local_ts, px, qty, 0, 0, 0.0))
                # LOCAL event
                events_list.append((LOCAL | base_flag | SELL, exch_ts, local_ts, px, qty, 0, 0, 0.0))
                
    print(f"  Parsed {len(events_list)} total events from {line_count} lines.")
    print("  Converting to numpy structured array...")
    
    events_arr = np.array(events_list, dtype=hbt.event_dtype)
    
    # Sort by local_ts (primary), then exch_ts (secondary)
    sort_idx = np.lexsort((events_arr['exch_ts'], events_arr['local_ts']))
    events_arr = events_arr[sort_idx]
    
    print(f"  Saving compressed npz to: {output_path}")
    np.savez_compressed(output_path, data=events_arr)
    print(f"  Done! {len(events_arr)} events written.")

if __name__ == '__main__':
    input_file = '/Users/lewisbernal/Documents/develop/personal/go-py-react-bot/historicals/extracted/2026-05-26_AVNTUSDT_ob200.data'
    output_file = '/Users/lewisbernal/Documents/develop/personal/go-py-react-bot/historicals/extracted/2026-05-26_AVNTUSDT_ob200.npz'
    convert_data(input_file, output_file)
