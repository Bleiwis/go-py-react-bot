#!/usr/bin/env python3
import argparse
import json
import os
from typing import Dict, List, Tuple


def apply_side_updates(side_book: Dict[float, float], updates: List[List[str]]) -> None:
    for price_str, qty_str in updates:
        price = float(price_str)
        qty = float(qty_str)
        if qty <= 0.0:
            side_book.pop(price, None)
        else:
            side_book[price] = qty


def top_levels(
    bids_book: Dict[float, float],
    asks_book: Dict[float, float],
    depth: int,
) -> Tuple[List[Tuple[float, float]], List[Tuple[float, float]]]:
    bids = sorted(bids_book.items(), key=lambda x: x[0], reverse=True)[:depth]
    asks = sorted(asks_book.items(), key=lambda x: x[0])[:depth]
    return bids, asks


def calc_obi(bids: List[Tuple[float, float]], asks: List[Tuple[float, float]], depth: int) -> float:
    bid_sum = sum(q for _, q in bids[:depth])
    ask_sum = sum(q for _, q in asks[:depth])
    den = bid_sum + ask_sum
    if den <= 0:
        return 0.0
    return (bid_sum - ask_sum) / den


def strongest_wall(levels: List[Tuple[float, float]]) -> Tuple[float, float]:
    if not levels:
        return 0.0, 0.0
    price, qty = max(levels, key=lambda x: x[1])
    return price, qty


def convert_files(
    input_files: List[str],
    output_file: str,
    depth: int,
    obi_depth: int,
    symbol_filter: str,
) -> None:
    bids_book: Dict[float, float] = {}
    asks_book: Dict[float, float] = {}

    prev_bid_sum = 0.0
    prev_ask_sum = 0.0

    in_lines = 0
    out_lines = 0

    os.makedirs(os.path.dirname(os.path.abspath(output_file)), exist_ok=True)

    with open(output_file, "w") as out:
        for in_path in input_files:
            with open(in_path, "r") as src:
                for raw in src:
                    raw = raw.strip()
                    if not raw:
                        continue

                    in_lines += 1
                    msg = json.loads(raw)

                    data = msg.get("data", {})
                    symbol = data.get("s", "")
                    if symbol_filter and symbol != symbol_filter:
                        continue

                    msg_type = msg.get("type", "")
                    bids_upd = data.get("b", [])
                    asks_upd = data.get("a", [])

                    if msg_type == "snapshot":
                        bids_book.clear()
                        asks_book.clear()

                    apply_side_updates(bids_book, bids_upd)
                    apply_side_updates(asks_book, asks_upd)

                    bids, asks = top_levels(bids_book, asks_book, depth)
                    if not bids or not asks:
                        continue

                    best_bid = bids[0][0]
                    best_ask = asks[0][0]

                    cur_bid_sum = sum(q for _, q in bids[:obi_depth])
                    cur_ask_sum = sum(q for _, q in asks[:obi_depth])
                    ofi = (cur_bid_sum - prev_bid_sum) - (cur_ask_sum - prev_ask_sum)
                    prev_bid_sum = cur_bid_sum
                    prev_ask_sum = cur_ask_sum

                    obi = calc_obi(bids, asks, obi_depth)
                    buy_wall_price, buy_wall_qty = strongest_wall(bids)
                    sell_wall_price, sell_wall_qty = strongest_wall(asks)

                    snap = {
                        "timestamp": int(msg.get("ts", 0)),
                        "symbol": symbol,
                        "best_bid": best_bid,
                        "best_ask": best_ask,
                        "bids": [[p, q] for p, q in bids],
                        "asks": [[p, q] for p, q in asks],
                        "obi": round(obi, 6),
                        "ofi": round(ofi, 4),
                        "highest_buy_wall": buy_wall_price,
                        "highest_buy_wall_qty": buy_wall_qty,
                        "highest_sell_wall": sell_wall_price,
                        "highest_sell_wall_qty": sell_wall_qty,
                    }

                    out.write(json.dumps(snap) + "\n")
                    out_lines += 1

                    if in_lines % 50000 == 0:
                        print(f"Processed {in_lines} input lines, emitted {out_lines} snapshots...")

    print(f"Done. Input lines: {in_lines}. Output snapshots: {out_lines}. File: {output_file}")


def main() -> None:
    parser = argparse.ArgumentParser(
        description="Convert raw Bybit orderbook JSONL (snapshot/delta) into project replay snapshot JSONL."
    )
    parser.add_argument(
        "inputs",
        nargs="+",
        help="One or more raw Bybit orderbook files (.data) in chronological order.",
    )
    parser.add_argument("--output", required=True, help="Output replay JSONL file path.")
    parser.add_argument("--depth", type=int, default=50, help="Depth to keep in bids/asks output.")
    parser.add_argument("--obi-depth", type=int, default=40, help="Depth used for OBI/OFI sums.")
    parser.add_argument("--symbol", default="", help="Optional symbol filter, e.g. AVNTUSDT.")

    args = parser.parse_args()

    convert_files(
        input_files=args.inputs,
        output_file=args.output,
        depth=max(args.depth, 1),
        obi_depth=max(args.obi_depth, 1),
        symbol_filter=args.symbol,
    )


if __name__ == "__main__":
    main()
