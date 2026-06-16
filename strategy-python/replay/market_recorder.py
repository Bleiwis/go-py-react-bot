"""
MarketRecorder — Fase 1 del Replay Engine.

Graba snapshots del order book en archivos JSONL separados de los logs habituales.
- Frecuencia: 100ms (throttle interno, sin sleeps propios).
- Formato de salida: replay/{SYMBOL}/{YYYYMMDD_HHMMSS}.jsonl
- Rotación automática al superar MAX_FILE_SIZE_BYTES (50 MB por defecto).

Cada línea del archivo JSONL tiene el siguiente schema:
{
    "timestamp": <int, epoch ms>,
    "symbol": <str>,
    "best_bid": <float>,
    "best_ask": <float>,
    "bids": [[price, qty], ...],
    "asks": [[price, qty], ...],
    "obi": <float>,
    "ofi": <float>,
    "highest_buy_wall": <float | null>,
    "highest_buy_wall_qty": <float | null>,
    "highest_sell_wall": <float | null>,
    "highest_sell_wall_qty": <float | null>
}
"""

import json
import os
import queue
import threading
import time
from datetime import datetime
from typing import Optional

import numpy as np


MAX_FILE_SIZE_BYTES = 50 * 1024 * 1024  # 50 MB
SNAPSHOT_INTERVAL_S = 0.100  # 100ms
RECORD_QUEUE_MAX = 4096

# Base dir: strategy-python/replay/ (relative to this module file)
_DEFAULT_BASE_DIR = os.path.join(os.path.dirname(os.path.abspath(__file__)))


class MarketRecorder:
    """
    Graba snapshots del order book en archivos JSONL dedicados.

    No crea hilos ni sleeps propios. El throttle se aplica internamente
    usando el timestamp recibido en cada llamada a `record()`.
    """

    def __init__(self, symbol: str, base_dir: Optional[str] = None):
        self.symbol = symbol
        if base_dir is None:
            base_dir = _DEFAULT_BASE_DIR
        self.base_dir = os.path.join(base_dir, symbol)
        os.makedirs(self.base_dir, exist_ok=True)

        self._file = None
        self._file_path: Optional[str] = None
        self._last_snapshot_time: float = 0.0
        self._dropped_count = 0

        self._queue: "queue.Queue[dict]" = queue.Queue(maxsize=RECORD_QUEUE_MAX)
        self._stop_event = threading.Event()

        self._open_new_file()
        self._writer_thread = threading.Thread(
            target=self._writer_loop,
            name=f"MarketRecorder-{symbol}",
            daemon=True,
        )
        self._writer_thread.start()

    def _open_new_file(self):
        """Abre un nuevo archivo JSONL con timestamp en el nombre."""
        if self._file:
            try:
                self._file.close()
            except Exception:
                pass

        ts = datetime.now().strftime("%Y%m%d_%H%M%S")
        self._file_path = os.path.join(self.base_dir, f"{ts}.jsonl")
        self._file = open(self._file_path, "a", buffering=1)  # line-buffered

    def _rotate_if_needed(self):
        """Rota el archivo si supera MAX_FILE_SIZE_BYTES."""
        try:
            if self._file_path and os.path.getsize(self._file_path) >= MAX_FILE_SIZE_BYTES:
                self._open_new_file()
        except OSError:
            pass

    def _writer_loop(self):
        while not self._stop_event.is_set() or not self._queue.empty():
            try:
                snapshot = self._queue.get(timeout=0.2)
            except queue.Empty:
                continue

            try:
                self._file.write(json.dumps(snapshot) + "\n")
                self._rotate_if_needed()
            except Exception:
                pass
            finally:
                self._queue.task_done()

    def record(
        self,
        bids_prices: np.ndarray,
        bids_qtys: np.ndarray,
        asks_prices: np.ndarray,
        asks_qtys: np.ndarray,
        obi: float,
        ofi: float,
        buy_wall_prices: np.ndarray,
        buy_wall_qtys: np.ndarray,
        sell_wall_prices: np.ndarray,
        sell_wall_qtys: np.ndarray,
    ):
        """
        Graba un snapshot si han pasado al menos SNAPSHOT_INTERVAL_S desde el último.

        Args:
            bids_prices: Array de precios de bids (ordenado descendente).
            bids_qtys:   Array de cantidades de bids.
            asks_prices: Array de precios de asks (ordenado ascendente).
            asks_qtys:   Array de cantidades de asks.
            obi:         Order Book Imbalance calculado.
            ofi:         Order Flow Imbalance calculado.
            buy_wall_prices:  Precios de los muros de compra detectados.
            buy_wall_qtys:    Cantidades de los muros de compra detectados.
            sell_wall_prices: Precios de los muros de venta detectados.
            sell_wall_qtys:   Cantidades de los muros de venta detectados.
        """
        now = time.monotonic()
        if now - self._last_snapshot_time < SNAPSHOT_INTERVAL_S:
            return
        self._last_snapshot_time = now

        # Calcular el muro más grande de cada lado
        highest_buy_wall: Optional[float] = None
        highest_buy_wall_qty: Optional[float] = None
        if len(buy_wall_prices) > 0:
            idx = int(np.argmax(buy_wall_qtys))
            highest_buy_wall = float(buy_wall_prices[idx])
            highest_buy_wall_qty = float(buy_wall_qtys[idx])

        highest_sell_wall: Optional[float] = None
        highest_sell_wall_qty: Optional[float] = None
        if len(sell_wall_prices) > 0:
            idx = int(np.argmax(sell_wall_qtys))
            highest_sell_wall = float(sell_wall_prices[idx])
            highest_sell_wall_qty = float(sell_wall_qtys[idx])

        snapshot = {
            "timestamp": int(time.time() * 1000),  # epoch ms
            "symbol": self.symbol,
            "best_bid": float(bids_prices[0]) if len(bids_prices) > 0 else None,
            "best_ask": float(asks_prices[0]) if len(asks_prices) > 0 else None,
            "bids": [[float(p), float(q)] for p, q in zip(bids_prices[:50], bids_qtys[:50])],
            "asks": [[float(p), float(q)] for p, q in zip(asks_prices[:50], asks_qtys[:50])],
            "obi": round(float(obi), 6),
            "ofi": round(float(ofi), 4),
            "highest_buy_wall": highest_buy_wall,
            "highest_buy_wall_qty": highest_buy_wall_qty,
            "highest_sell_wall": highest_sell_wall,
            "highest_sell_wall_qty": highest_sell_wall_qty,
        }

        try:
            self._queue.put_nowait(snapshot)
        except queue.Full:
            # Priorizamos no bloquear el hilo principal de procesamiento.
            self._dropped_count += 1

    def close(self):
        """Cierra el archivo de grabación."""
        self._stop_event.set()
        if hasattr(self, "_writer_thread") and self._writer_thread.is_alive():
            self._writer_thread.join(timeout=1.0)

        if self._file:
            try:
                self._file.close()
            except Exception:
                pass
            self._file = None
