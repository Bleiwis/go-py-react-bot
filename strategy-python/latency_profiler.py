import sys
import os
import time
import logging
import grpc
import numpy as np
import queue

# Set up logging format
logging.basicConfig(
    level=logging.INFO,
    format='%(asctime)s [%(levelname)s] %(message)s'
)
logger = logging.getLogger("LatencyProfiler")

# Append directories for imports
sys.path.append(os.path.join(os.path.dirname(__file__), 'grpc'))
import trading_pb2
import trading_pb2_grpc
import math_utils

def run_latency_profiler():
    target = "localhost:50051"
    max_message_length = 150 * 1024 * 1024
    channel_options = [
        ('grpc.max_send_message_length', max_message_length),
        ('grpc.max_receive_message_length', max_message_length)
    ]
    
    logger.info(f"Connecting to Latency Profiler gRPC server at {target}...")
    channel = grpc.insecure_channel(target, options=channel_options)
    stub = trading_pb2_grpc.TradingServiceStub(channel)
    
    q = queue.Queue()
    q.put(trading_pb2.MarketDataRequest(symbol="AVNTUSDT"))

    def request_generator():
        while True:
            req = q.get()
            if req is None:
                break
            yield req
    
    try:
        stream = stub.StreamMarketData(request_generator())
        logger.info("Subscribed to historical stream. Profiling latencies...")
        
        count = 0
        for event in stream:
            if event.WhichOneof('event') != 'delta':
                continue

            delta = event.delta
            python_recv_time = time.time_ns()
            count += 1
            
            # Convert incoming lists to arrays
            bids_prices = np.array([b.price for b in delta.bids], dtype=np.float64)
            bids_qtys = np.array([b.quantity for b in delta.bids], dtype=np.float64)
            asks_prices = np.array([a.price for a in delta.asks], dtype=np.float64)
            asks_qtys = np.array([a.quantity for a in delta.asks], dtype=np.float64)
            
            # Run JIT math models (simulates normal decision pipeline workload)
            obi = math_utils.calculate_weighted_obi(bids_prices, bids_qtys, asks_prices, asks_qtys)
            buy_wall_idx = math_utils.detect_walls(bids_prices, bids_qtys, std_threshold=2.5)
            sell_wall_idx = math_utils.detect_walls(asks_prices, asks_qtys, std_threshold=2.5)
            
            # Send a profiling signal every 10 frames to sample latencies frequently
            if count % 10 == 0 and len(bids_prices) > 0 and len(asks_prices) > 0:
                signal_id = f"{delta.sequence_number}:{delta.timestamp_ns}:{python_recv_time}"
                
                signal = trading_pb2.TradeSignal(
                    signal_id=signal_id,
                    symbol=delta.symbol,
                    action=trading_pb2.TradeSignal.BUY,
                    price=bids_prices[0],
                    quantity=1.0,
                    type=trading_pb2.TradeSignal.LIMIT,
                    timestamp_ns=time.time_ns() # Python send timestamp
                )
                
                # Synchronous round-trip call
                order_state = stub.SendTradeSignal(signal)
                logger.info(f"📊 Seq {delta.sequence_number} | {order_state.message}")

            # Keep bidi stream active and allow server-side receive loop to drain.
            q.put(trading_pb2.MarketDataRequest(symbol=delta.symbol))

            if count >= 300:
                logger.info("Reached sample limit (300 frames). Stopping profiler.")
                q.put(None)
                break
                
    except grpc.RpcError as e:
        logger.error(f"gRPC stream failed: {e.code()} - {e.details()}")
        sys.exit(1)
    except Exception as e:
        logger.error(f"Unexpected error: {e}")
        sys.exit(1)

if __name__ == "__main__":
    run_latency_profiler()
