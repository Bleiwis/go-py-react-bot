#!/usr/bin/env python3
import sys
import os
import argparse
import logging
import json

# Configurar logging antes de importar módulos locales
logging.basicConfig(
    level=logging.INFO,
    format='%(asctime)s [%(levelname)s] %(message)s'
)
logger = logging.getLogger("RunReplay")

# Agregar paths para resolver imports
_replay_dir = os.path.dirname(os.path.abspath(__file__))
if _replay_dir not in sys.path:
    sys.path.insert(0, _replay_dir)

from replay_engine import ReplayEngine

def main():
    parser = argparse.ArgumentParser(description="Replay Engine CLI para reproducir y testear el algoritmo offline.")
    parser.add_argument("market_file", type=str, help="Ruta al archivo .jsonl de snapshots de mercado.")
    parser.add_argument("--speed", type=str, default="inf", help="Velocidad de reproducción ('inf' para velocidad máxima, o multiplicadores como 1, 5, 20).")
    parser.add_argument("--initial-capital", type=float, default=1000.0, help="Capital inicial para métricas de equity/drawdown.")
    parser.add_argument(
        "--win-threshold-pct",
        type=float,
        default=None,
        help="Umbral dinámico para clasificar un trade como ganador (en % neto, después de fees). "
             "Si no se define, usa REPLAY_WIN_THRESHOLD_PCT o fees roundtrip (maker+taker).",
    )
    parser.add_argument(
        "--order-latency-ms",
        type=float,
        default=35.0,
        help="Latencia simulada entre señal y entrada de orden al mercado (ms).",
    )
    parser.add_argument(
        "--market-slippage-bps",
        type=float,
        default=1.5,
        help="Slippage adverso para ejecuciones MARKET/KILL_SWITCH, en bps.",
    )
    parser.add_argument(
        "--limit-ttl-s",
        type=float,
        default=90.0,
        help="Tiempo máximo de vida para órdenes LIMIT pendientes (segundos). 0 desactiva expiración.",
    )
    parser.add_argument("--summary-out", type=str, default="", help="Ruta opcional para guardar el summary JSON final.")
    
    args = parser.parse_args()

    market_file = args.market_file
    if not os.path.exists(market_file):
        logger.error(f"El archivo especificado no existe: {market_file}")
        sys.exit(1)

    # Autodetectar símbolo del path (directorio padre inmediato)
    symbol = os.path.basename(os.path.dirname(os.path.abspath(market_file)))
    logger.info(f"Símbolo detectado: {symbol}")

    engine = ReplayEngine(
        symbol=symbol,
        market_file=market_file,
        speed=args.speed,
        initial_capital=args.initial_capital,
        win_threshold_pct=args.win_threshold_pct,
        order_latency_ms=args.order_latency_ms,
        market_slippage_bps=args.market_slippage_bps,
        limit_ttl_s=args.limit_ttl_s,
    )
    summary = engine.start()

    if args.summary_out and summary is not None:
        out_path = os.path.abspath(args.summary_out)
        os.makedirs(os.path.dirname(out_path), exist_ok=True)
        with open(out_path, "w") as f:
            json.dump(summary, f, indent=2)
        logger.info(f"Summary guardado en: {out_path}")

if __name__ == "__main__":
    main()
