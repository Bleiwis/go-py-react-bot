import { useState, useEffect } from 'react';
import { useBotStore } from '../store/useBotStore';

export default function AddBotModal({ onClose }) {
  const [symbol, setSymbol] = useState('');
  const [capital, setCapital] = useState('100');
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const addSystemLog = useBotStore((s) => s.addSystemLog);

  // Autocomplete state
  const [symbols, setSymbols] = useState([]);
  const [filteredSymbols, setFilteredSymbols] = useState([]);
  const [showSuggestions, setShowSuggestions] = useState(false);
  const [activeSuggestionIndex, setActiveSuggestionIndex] = useState(-1);
  const [isFocused, setIsFocused] = useState(false);

  useEffect(() => {
    const fetchSymbols = async () => {
      try {
        const resp = await fetch('/api/symbols');
        if (resp.ok) {
          const list = await resp.json();
          setSymbols(list);
        }
      } catch (err) {
        console.error('Failed to fetch symbols:', err);
      }
    };
    fetchSymbols();
  }, []);

  const handleInputChange = (val) => {
    const upperVal = val.toUpperCase().replace(/\s/g, '');
    setSymbol(upperVal);
    setError('');

    if (upperVal) {
      const filtered = symbols.filter((sym) =>
        sym.includes(upperVal)
      ).slice(0, 8); // Top 8 suggestions
      setFilteredSymbols(filtered);
      setShowSuggestions(true);
      setActiveSuggestionIndex(0);
    } else {
      setFilteredSymbols([]);
      setShowSuggestions(false);
      setActiveSuggestionIndex(-1);
    }
  };

  const handleKeyDown = (e) => {
    if (!showSuggestions || filteredSymbols.length === 0) return;

    if (e.key === 'ArrowDown') {
      e.preventDefault();
      setActiveSuggestionIndex((prev) =>
        prev < filteredSymbols.length - 1 ? prev + 1 : 0
      );
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      setActiveSuggestionIndex((prev) =>
        prev > 0 ? prev - 1 : filteredSymbols.length - 1
      );
    } else if (e.key === 'Enter') {
      e.preventDefault();
      if (activeSuggestionIndex >= 0 && activeSuggestionIndex < filteredSymbols.length) {
        selectSymbol(filteredSymbols[activeSuggestionIndex]);
      }
    } else if (e.key === 'Escape') {
      setShowSuggestions(false);
    }
  };

  const selectSymbol = (sym) => {
    setSymbol(sym);
    setShowSuggestions(false);
    setActiveSuggestionIndex(-1);
  };

  // Blur with slight delay so click event goes through on suggestions
  const handleBlur = () => {
    setTimeout(() => {
      setShowSuggestions(false);
      setIsFocused(false);
    }, 200);
  };

  const isSymbolValid = !symbol || symbols.length === 0 || symbols.includes(symbol.trim());

  const handleSubmit = async (e) => {
    e.preventDefault();
    const cleanSymbol = symbol.toUpperCase().trim();
    if (!cleanSymbol) return;

    if (symbols.length > 0 && !symbols.includes(cleanSymbol)) {
      setError('Selected symbol is not available for Spot trading on Bybit.');
      return;
    }

    setLoading(true);
    setError('');

    try {
      const resp = await fetch('/api/bots', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          symbol: cleanSymbol,
          capital: parseFloat(capital) || 100,
        }),
      });

      if (!resp.ok) {
        const text = await resp.text();
        throw new Error(text || `HTTP ${resp.status}`);
      }

      addSystemLog(`Bot added: ${cleanSymbol}`);
      onClose();
    } catch (err) {
      setError(err.message);
    } finally {
      setLoading(false);
    }
  };

  return (
    <div className="modal-overlay" onClick={onClose}>
      <div className="modal-content" onClick={(e) => e.stopPropagation()}>
        <div className="modal-header">
          <h3>Add New Bot</h3>
          <button className="modal-close" onClick={onClose}>×</button>
        </div>

        <form onSubmit={handleSubmit} autocomplete="off" onSubmit={(e) => e.preventDefault()}>
          <label style={{ position: 'relative' }}>
            Symbol
            <input
              type="text"
              value={symbol}
              onChange={(e) => handleInputChange(e.target.value)}
              onKeyDown={handleKeyDown}
              onFocus={() => {
                setIsFocused(true);
                if (symbol) setShowSuggestions(true);
              }}
              onBlur={handleBlur}
              placeholder="e.g. BTCUSDT"
              autoFocus
              style={{
                borderColor: !isSymbolValid ? 'rgba(239, 68, 68, 0.6)' : isFocused ? 'rgba(87, 184, 255, 0.85)' : 'rgba(255, 255, 255, 0.14)',
                boxShadow: !isSymbolValid ? '0 0 0 1px rgba(239, 68, 68, 0.2)' : 'none',
                width: '100%'
              }}
            />

            {/* Premium Autocomplete Dropdown */}
            {showSuggestions && filteredSymbols.length > 0 && (
              <ul style={{
                position: 'absolute',
                top: '100%',
                left: 0,
                right: 0,
                zIndex: 100,
                maxHeight: '180px',
                overflowY: 'auto',
                background: '#071022',
                border: '1px solid rgba(255, 255, 255, 0.15)',
                borderRadius: '10px',
                marginTop: '6px',
                padding: '4px 0',
                listStyle: 'none',
                boxShadow: '0 10px 25px -5px rgba(0, 0, 0, 0.5), 0 8px 10px -6px rgba(0, 0, 0, 0.5)',
                scrollbarWidth: 'thin'
              }}>
                {filteredSymbols.map((sym, idx) => {
                  const isActive = idx === activeSuggestionIndex;
                  return (
                    <li
                      key={sym}
                      onClick={() => selectSymbol(sym)}
                      onMouseEnter={() => setActiveSuggestionIndex(idx)}
                      style={{
                        padding: '10px 14px',
                        cursor: 'pointer',
                        background: isActive ? 'rgba(14, 165, 233, 0.2)' : 'transparent',
                        color: isActive ? '#57b8ff' : '#dde9ff',
                        fontFamily: "'IBM Plex Mono', monospace",
                        fontSize: '13px',
                        fontWeight: isActive ? '600' : '400',
                        display: 'flex',
                        justifyContent: 'space-between',
                        alignItems: 'center',
                        transition: 'background 0.15s ease, color 0.15s ease'
                      }}
                    >
                      <span>{sym}</span>
                      {isActive && <span style={{ fontSize: '10px', opacity: 0.8 }}>⏎ Select</span>}
                    </li>
                  );
                })}
              </ul>
            )}

            {!isSymbolValid && (
              <span style={{
                color: '#f87171',
                fontSize: '11px',
                marginTop: '4px',
                display: 'block',
                fontWeight: '500'
              }}>
                ⚠️ Invalid or non-existent spot symbol
              </span>
            )}
          </label>

          <label style={{ marginTop: '4px' }}>
            Initial Capital (USDT)
            <input
              type="number"
              value={capital}
              onChange={(e) => setCapital(e.target.value)}
              placeholder="100"
              min="1"
              style={{ width: '100%' }}
            />
          </label>

          {error && <div className="modal-error">{error}</div>}

          <div className="modal-actions" style={{ marginTop: '12px' }}>
            <button type="button" className="soft-btn" onClick={onClose}>Cancel</button>
            <button
              onClick={handleSubmit}
              className="primary-btn"
              disabled={loading || !symbol.trim() || !isSymbolValid}
              style={{
                opacity: (loading || !symbol.trim() || !isSymbolValid) ? 0.5 : 1,
                cursor: (loading || !symbol.trim() || !isSymbolValid) ? 'not-allowed' : 'pointer'
              }}
            >
              {loading ? 'Adding...' : 'Add Bot'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
