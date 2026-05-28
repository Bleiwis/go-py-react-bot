"""
Paso 4: Test Mock Exchange — PostOnly Rejection Verification

This test launches the Go Mock Exchange (via a Go test binary), then sends
aggressive buy orders directly via HTTP to verify that PostOnly orders
crossing the spread are correctly rejected with Bybit error code 110007.

Usage:
    1. Start the Go Mock Exchange in a separate terminal:
       cd backend-go && go test ./exchange/ -run TestMockExchangePostOnlyRejection -v
    
    OR just run this script while the Mock Exchange is already running on :8091
"""
import json
import requests
import sys

MOCK_URL = "http://localhost:8091"

def test_health():
    """Verify the mock exchange is reachable."""
    try:
        resp = requests.get(f"{MOCK_URL}/health", timeout=2)
        assert resp.status_code == 200, f"Health check failed: {resp.status_code}"
        print("✅ Mock Exchange is reachable")
        return True
    except requests.ConnectionError:
        print("❌ Mock Exchange is NOT running on :8091")
        print("   Start it with: cd backend-go && go test ./exchange/ -run TestMockExchangePostOnlyRejection -v")
        return False

def place_order(side, price, qty, time_in_force="PostOnly"):
    """Send an order to the Mock Exchange and return the parsed response."""
    payload = {
        "category": "linear",
        "symbol": "AVNTUSDT",
        "side": side,
        "orderType": "Limit",
        "qty": str(qty),
        "price": str(price),
        "timeInForce": time_in_force,
    }
    resp = requests.post(f"{MOCK_URL}/v5/order/create", json=payload, timeout=2)
    return resp.json()

def run_tests():
    print("\n" + "="*60)
    print("  Paso 4: Mock Exchange PostOnly Rejection Test (Python)")
    print("="*60 + "\n")
    
    if not test_health():
        sys.exit(1)
    
    passed = 0
    failed = 0
    
    # Test 1: PostOnly BUY at bestAsk → REJECTED
    print("\n--- Test 1: PostOnly BUY @ 0.1540 (= bestAsk) ---")
    resp = place_order("Buy", "0.1540", 1000)
    if resp["retCode"] == 110007:
        print(f"  ✅ PASS: Correctly rejected (retCode={resp['retCode']})")
        passed += 1
    else:
        print(f"  ❌ FAIL: Expected 110007, got {resp['retCode']}: {resp['retMsg']}")
        failed += 1
    
    # Test 2: PostOnly BUY above bestAsk → REJECTED
    print("\n--- Test 2: PostOnly BUY @ 0.1550 (above bestAsk) ---")
    resp = place_order("Buy", "0.1550", 500)
    if resp["retCode"] == 110007:
        print(f"  ✅ PASS: Correctly rejected (retCode={resp['retCode']})")
        passed += 1
    else:
        print(f"  ❌ FAIL: Expected 110007, got {resp['retCode']}: {resp['retMsg']}")
        failed += 1
    
    # Test 3: PostOnly BUY below bestAsk → ACCEPTED (Maker order)
    print("\n--- Test 3: PostOnly BUY @ 0.1535 (below bestAsk) ---")
    resp = place_order("Buy", "0.1535", 200)
    if resp["retCode"] == 0:
        print(f"  ✅ PASS: Correctly accepted (retCode={resp['retCode']})")
        passed += 1
    else:
        print(f"  ❌ FAIL: Expected 0, got {resp['retCode']}: {resp['retMsg']}")
        failed += 1
    
    # Test 4: Non-PostOnly BUY above bestAsk → ACCEPTED (no PostOnly guard)
    print("\n--- Test 4: GTC BUY @ 0.1550 (no PostOnly protection) ---")
    resp = place_order("Buy", "0.1550", 100, time_in_force="GTC")
    if resp["retCode"] == 0:
        print(f"  ✅ PASS: Correctly accepted (retCode={resp['retCode']})")
        passed += 1
    else:
        print(f"  ❌ FAIL: Expected 0, got {resp['retCode']}: {resp['retMsg']}")
        failed += 1
    
    # Summary
    print("\n" + "="*60)
    print(f"  Results: {passed} passed, {failed} failed out of {passed + failed} tests")
    print("="*60)
    
    if failed > 0:
        sys.exit(1)
    else:
        print("\n🎉 All PostOnly rejection tests passed! Taker fee evasion is certified.\n")

if __name__ == "__main__":
    run_tests()
