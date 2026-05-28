from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class LimitLevel(_message.Message):
    __slots__ = ("price", "quantity")
    PRICE_FIELD_NUMBER: _ClassVar[int]
    QUANTITY_FIELD_NUMBER: _ClassVar[int]
    price: float
    quantity: float
    def __init__(self, price: _Optional[float] = ..., quantity: _Optional[float] = ...) -> None: ...

class OrderBookDelta(_message.Message):
    __slots__ = ("symbol", "timestamp_ns", "bids", "asks", "sequence_number")
    SYMBOL_FIELD_NUMBER: _ClassVar[int]
    TIMESTAMP_NS_FIELD_NUMBER: _ClassVar[int]
    BIDS_FIELD_NUMBER: _ClassVar[int]
    ASKS_FIELD_NUMBER: _ClassVar[int]
    SEQUENCE_NUMBER_FIELD_NUMBER: _ClassVar[int]
    symbol: str
    timestamp_ns: int
    bids: _containers.RepeatedCompositeFieldContainer[LimitLevel]
    asks: _containers.RepeatedCompositeFieldContainer[LimitLevel]
    sequence_number: int
    def __init__(self, symbol: _Optional[str] = ..., timestamp_ns: _Optional[int] = ..., bids: _Optional[_Iterable[_Union[LimitLevel, _Mapping]]] = ..., asks: _Optional[_Iterable[_Union[LimitLevel, _Mapping]]] = ..., sequence_number: _Optional[int] = ...) -> None: ...

class TradeSignal(_message.Message):
    __slots__ = ("signal_id", "symbol", "action", "price", "quantity", "type", "timestamp_ns")
    class Action(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
        __slots__ = ()
        ACTION_UNSPECIFIED: _ClassVar[TradeSignal.Action]
        BUY: _ClassVar[TradeSignal.Action]
        SELL: _ClassVar[TradeSignal.Action]
        KILL_SWITCH: _ClassVar[TradeSignal.Action]
    ACTION_UNSPECIFIED: TradeSignal.Action
    BUY: TradeSignal.Action
    SELL: TradeSignal.Action
    KILL_SWITCH: TradeSignal.Action
    class OrderType(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
        __slots__ = ()
        ORDER_TYPE_UNSPECIFIED: _ClassVar[TradeSignal.OrderType]
        LIMIT: _ClassVar[TradeSignal.OrderType]
        MARKET: _ClassVar[TradeSignal.OrderType]
    ORDER_TYPE_UNSPECIFIED: TradeSignal.OrderType
    LIMIT: TradeSignal.OrderType
    MARKET: TradeSignal.OrderType
    SIGNAL_ID_FIELD_NUMBER: _ClassVar[int]
    SYMBOL_FIELD_NUMBER: _ClassVar[int]
    ACTION_FIELD_NUMBER: _ClassVar[int]
    PRICE_FIELD_NUMBER: _ClassVar[int]
    QUANTITY_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    TIMESTAMP_NS_FIELD_NUMBER: _ClassVar[int]
    signal_id: str
    symbol: str
    action: TradeSignal.Action
    price: float
    quantity: float
    type: TradeSignal.OrderType
    timestamp_ns: int
    def __init__(self, signal_id: _Optional[str] = ..., symbol: _Optional[str] = ..., action: _Optional[_Union[TradeSignal.Action, str]] = ..., price: _Optional[float] = ..., quantity: _Optional[float] = ..., type: _Optional[_Union[TradeSignal.OrderType, str]] = ..., timestamp_ns: _Optional[int] = ...) -> None: ...

class OrderState(_message.Message):
    __slots__ = ("signal_id", "order_id", "symbol", "status", "average_filled_price", "filled_quantity", "remaining_quantity", "message", "timestamp_ns")
    class Status(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
        __slots__ = ()
        STATUS_UNSPECIFIED: _ClassVar[OrderState.Status]
        PENDING: _ClassVar[OrderState.Status]
        FILLED: _ClassVar[OrderState.Status]
        PARTIALLY_FILLED: _ClassVar[OrderState.Status]
        CANCELLED: _ClassVar[OrderState.Status]
        REJECTED: _ClassVar[OrderState.Status]
    STATUS_UNSPECIFIED: OrderState.Status
    PENDING: OrderState.Status
    FILLED: OrderState.Status
    PARTIALLY_FILLED: OrderState.Status
    CANCELLED: OrderState.Status
    REJECTED: OrderState.Status
    SIGNAL_ID_FIELD_NUMBER: _ClassVar[int]
    ORDER_ID_FIELD_NUMBER: _ClassVar[int]
    SYMBOL_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    AVERAGE_FILLED_PRICE_FIELD_NUMBER: _ClassVar[int]
    FILLED_QUANTITY_FIELD_NUMBER: _ClassVar[int]
    REMAINING_QUANTITY_FIELD_NUMBER: _ClassVar[int]
    MESSAGE_FIELD_NUMBER: _ClassVar[int]
    TIMESTAMP_NS_FIELD_NUMBER: _ClassVar[int]
    signal_id: str
    order_id: str
    symbol: str
    status: OrderState.Status
    average_filled_price: float
    filled_quantity: float
    remaining_quantity: float
    message: str
    timestamp_ns: int
    def __init__(self, signal_id: _Optional[str] = ..., order_id: _Optional[str] = ..., symbol: _Optional[str] = ..., status: _Optional[_Union[OrderState.Status, str]] = ..., average_filled_price: _Optional[float] = ..., filled_quantity: _Optional[float] = ..., remaining_quantity: _Optional[float] = ..., message: _Optional[str] = ..., timestamp_ns: _Optional[int] = ...) -> None: ...

class MarketDataRequest(_message.Message):
    __slots__ = ("symbol",)
    SYMBOL_FIELD_NUMBER: _ClassVar[int]
    symbol: str
    def __init__(self, symbol: _Optional[str] = ...) -> None: ...
