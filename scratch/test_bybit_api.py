import os
import time
import hmac
import hashlib
import json
import urllib.request
import ssl

ssl._create_default_https_context = ssl._create_unverified_context

# Manual dotenv parsing
api_key = None
api_secret = None
if os.path.exists(".env"):
    with open(".env", "r") as f:
        for line in f:
            if "=" in line:
                k, v = line.strip().split("=", 1)
                k = k.strip()
                v = v.strip()
                if k == "API_KEY":
                    api_key = v
                elif k == "API_SECRET":
                    api_secret = v

print(f"Parsed API_KEY: '{api_key}' (len={len(api_key) if api_key else 0})")
print(f"Parsed API_SECRET: '{api_secret}' (len={len(api_secret) if api_secret else 0})")

if not api_key or not api_secret:
    print("Error: Could not find API_KEY or API_SECRET in .env file.")
    exit(1)

# Function to test Bybit API
def test_bybit(base_url, name):
    url = f"{base_url}/v5/account/wallet-balance"
    timestamp = str(int(time.time() * 1000))
    recv_window = "5000"
    query_string = "accountType=UNIFIED"

    val = timestamp + api_key + recv_window + query_string
    signature = hmac.new(api_secret.encode('utf-8'), val.encode('utf-8'), hashlib.sha256).hexdigest()

    headers = {
        "Content-Type": "application/json",
        "X-BAPI-API-KEY": api_key,
        "X-BAPI-SIGN": signature,
        "X-BAPI-TIMESTAMP": timestamp,
        "X-BAPI-RECV-WINDOW": recv_window
    }

    req = urllib.request.Request(f"{url}?{query_string}", headers=headers, method="GET")
    try:
        with urllib.request.urlopen(req) as response:
            res_body = response.read().decode('utf-8')
            print(f"{name} RESPONSE:")
            print(json.dumps(json.loads(res_body), indent=2))
    except Exception as e:
        print(f"{name} ERROR: {e}")
        if hasattr(e, 'read'):
            print(e.read().decode('utf-8'))

test_bybit("https://api-testnet.bybit.com", "TESTNET")
test_bybit("https://api.bybit.com", "MAINNET")
