"""
EventRecorder — Fases 2 y 3 del Replay Engine.

Graba eventos de decisión del algoritmo (BUY, SELL, KILL_SWITCH, FILL)
en archivos JSONL separados de los logs habituales y del market recorder.

- Formato de salida: replay/{SYMBOL}/events_{YYYYMMDD_HHMMSS}.jsonl
- Cada evento tiene un `type` y los campos específicos de esa acción.
- record_audit_snapshot() captura el estado completo del algoritmo antes de
  cualquier salida (Fase 3 — Audit Black Box).

Schema por tipo de evento:

BUY:
{
    "type": "BUY",
    "timestamp": <int, epoch ms>,
    "symbol": <str>,
    "price": <float>,
    "obi": <float>,
    "ofi": <float>,
    "wall_price": <float>,
    "wall_qty": <float>,
    "wall_age_s": <float>,
    "entry_offset": <float>
}

SELL:
{
    "type": "SELL",
    "timestamp": <int, epoch ms>,
    "symbol": <str>,
    "price": <float>,
    "reason": <str>
}

KILL_SWITCH:
{
    "type": "KILL_SWITCH",
    "timestamp": <int, epoch ms>,
    "symbol": <str>,
    "obi": <float>,
    "ofi": <float>,
    "wall_price": <float>,
    "wall_qty": <float>,
    "wall_initial": <float>,
    "elapsed_s": <float>
}

FILL:
{
    "type": "FILL",
    "timestamp": <int, epoch ms>,
    "symbol": <str>,
    "side": <str>,
    "price": <float>,
    "quantity": <float>
}

AUDIT:
{
    "type": "AUDIT",
    "timestamp": <int, epoch ms>,
    "symbol": <str>,
    "obi": <float>,
    "ofi": <float>,
    "wall_price": <float>,
    "wall_qty": <float>,
    "wall_initial_qty": <float>,
    "kill_switch_candidate": <bool>,
    "elapsed_s": <float>,
    "hold_time_s": <float>,
    "active_position_side": <str | null>,
    "active_position_qty": <float>,
    "wall_sensitivity": <float>,
    "is_simulated_vacuum": <bool>
}
"""

import json
import os
import queue
import threading
import time
from datetime import datetime
from typing import Optional

# Base dir: strategy-python/replay/ (relative to this module file)
_DEFAULT_BASE_DIR = os.path.join(os.path.dirname(os.path.abspath(__file__)))
EVENT_QUEUE_MAX = 2048


class EventRecorder:
    """
    Graba eventos de decisión del algoritmo en archivos JSONL dedicados.
    Completamente separado del logger principal y del MarketRecorder.
    """

    def __init__(self, symbol: str, base_dir: Optional[str] = None):
        self.symbol = symbol
        if base_dir is None:
            base_dir = _DEFAULT_BASE_DIR
        self.base_dir = os.path.join(base_dir, symbol)
        os.makedirs(self.base_dir, exist_ok=True)

        self._file = None
        self._dropped_count = 0
        self._queue: "queue.Queue[dict]" = queue.Queue(maxsize=EVENT_QUEUE_MAX)
        self._stop_event = threading.Event()
        self._open_new_file()
        self._writer_thread = threading.Thread(
            target=self._writer_loop,
            name=f"EventRecorder-{symbol}",
            daemon=True,
        )
        self._writer_thread.start()

    def _open_new_file(self):
        """Abre un nuevo archivo JSONL de eventos con timestamp en el nombre."""
        if self._file:
            try:
                self._file.close()
            except Exception:
                pass

        ts = datetime.now().strftime("%Y%m%d_%H%M%S")
        file_path = os.path.join(self.base_dir, f"events_{ts}.jsonl")
        self._file = open(file_path, "a", buffering=1)  # line-buffered

    def _write(self, event: dict):
        """Escribe un evento en el archivo JSONL. Nunca lanza excepciones."""
        try:
            self._queue.put_nowait(event)
        except queue.Full:
            self._dropped_count += 1

    def _writer_loop(self):
        while not self._stop_event.is_set() or not self._queue.empty():
            try:
                event = self._queue.get(timeout=0.2)
            except queue.Empty:
                continue

            try:
                self._file.write(json.dumps(event) + "\n")
            except Exception:
                pass
            finally:
                self._queue.task_done()

    def record_buy(
        self,
        symbol: str,
        price: float,
        obi: float,
        ofi: float,
        wall_price: float,
        wall_qty: float,
        wall_age_s: float,
        entry_offset: float,
    ):
        """Graba una señal BUY con el contexto completo del order book."""
        self._write({
            "type": "BUY",
            "timestamp": int(time.time() * 1000),
            "symbol": symbol,
            "price": round(price, 8),
            "obi": round(obi, 6),
            "ofi": round(ofi, 4),
            "wall_price": round(wall_price, 8),
            "wall_qty": round(wall_qty, 4),
            "wall_age_s": round(wall_age_s, 3),
            "entry_offset": round(entry_offset, 8),
        })

    def record_sell(
        self,
        symbol: str,
        price: float,
        reason: str,
    ):
        """Graba una señal SELL."""
        self._write({
            "type": "SELL",
            "timestamp": int(time.time() * 1000),
            "symbol": symbol,
            "price": round(price, 8),
            "reason": reason,
        })

    def record_kill_switch(
        self,
        symbol: str,
        obi: float,
        ofi: float,
        wall_price: float,
        wall_qty: float,
        wall_initial: float,
        elapsed_s: float,
    ):
        """Graba un evento KILL_SWITCH con el estado del muro en el momento del disparo."""
        self._write({
            "type": "KILL_SWITCH",
            "timestamp": int(time.time() * 1000),
            "symbol": symbol,
            "obi": round(obi, 6),
            "ofi": round(ofi, 4),
            "wall_price": round(wall_price, 8),
            "wall_qty": round(wall_qty, 4),
            "wall_initial": round(wall_initial, 4),
            "elapsed_s": round(elapsed_s, 3),
        })

    def record_fill(
        self,
        symbol: str,
        side: str,
        price: float,
        quantity: float,
    ):
        """Graba un evento de fill recibido desde Go via WebSocket."""
        self._write({
            "type": "FILL",
            "timestamp": int(time.time() * 1000),
            "symbol": symbol,
            "side": side,
            "price": round(price, 8),
            "quantity": round(quantity, 8),
        })

    def record_audit_snapshot(
        self,
        symbol: str,
        obi: float,
        ofi: float,
        wall_price: float,
        wall_qty: float,
        wall_initial_qty: float,
        kill_switch_candidate: bool,
        elapsed_s: float,
        hold_time_s: float,
        active_position_side: Optional[str],
        active_position_qty: float,
        wall_sensitivity: float,
        is_simulated_vacuum: bool,
    ):
        """
        Fase 3 — Audit Black Box.

        Captura el estado completo del algoritmo antes de cualquier salida.
        Responde a la pregunta: '¿Qué vio exactamente el algoritmo en ese momento?'
        """
        self._write({
            "type": "AUDIT",
            "timestamp": int(time.time() * 1000),
            "symbol": symbol,
            "obi": round(obi, 6),
            "ofi": round(ofi, 4),
            "wall_price": round(wall_price, 8),
            "wall_qty": round(wall_qty, 4),
            "wall_initial_qty": round(wall_initial_qty, 4),
            "kill_switch_candidate": kill_switch_candidate,
            "elapsed_s": round(elapsed_s, 3),
            "hold_time_s": round(hold_time_s, 3),
            "active_position_side": active_position_side,
            "active_position_qty": round(active_position_qty, 8),
            "wall_sensitivity": round(wall_sensitivity, 4),
            "is_simulated_vacuum": is_simulated_vacuum,
        })

    def close(self):
        """Cierra el archivo de eventos."""
        self._stop_event.set()
        if hasattr(self, "_writer_thread") and self._writer_thread.is_alive():
            self._writer_thread.join(timeout=1.0)

        if self._file:
            try:
                self._file.close()
            except Exception:
                pass
            self._file = None
