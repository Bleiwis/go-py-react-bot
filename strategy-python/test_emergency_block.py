import sys
import os
import time
import grpc

sys.path.append(os.path.join(os.path.dirname(__file__), 'grpc'))
import trading_pb2
import trading_pb2_grpc

def test_emergency_block():
    target = "localhost:50051"
    channel = grpc.insecure_channel(target)
    stub = trading_pb2_grpc.TradingServiceStub(channel)
    
    # Try to send a BUY trade signal
    signal = trading_pb2.TradeSignal(
        signal_id=f"test_emerg_{int(time.time())}",
        symbol="AVNTUSDT",
        action=trading_pb2.TradeSignal.Action.BUY,
        price=0.1530,
        quantity=1.0,
        type=trading_pb2.TradeSignal.OrderType.LIMIT,
        timestamp_ns=time.time_ns()
    )
    
    print("\n🚨 Transmitting BUY order signal while bot is STOPPED via Web UI...")
    try:
        response = stub.SendTradeSignal(signal, timeout=2.0)
        print(f"✓ Response: Status={trading_pb2.OrderState.Status.Name(response.status)}")
        print(f"✓ Message: {response.message}\n")
        
        if response.status == trading_pb2.OrderState.Status.REJECTED and "blocked" in response.message:
            print("🎉 SUCCESS: Go correctly blocked the trade signal during Emergency Stop! Risk protocol is certified.\n")
        else:
            print("❌ FAIL: Order was not rejected with the expected block message.\n")
            sys.exit(1)
    except Exception as e:
        print(f"❌ RPC error: {e}")
        sys.exit(1)

if __name__ == "__main__":
    test_emergency_block()
