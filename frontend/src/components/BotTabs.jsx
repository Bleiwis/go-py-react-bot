import { useBotStore } from '../store/useBotStore';

export default function BotTabs() {
  const bots = useBotStore((s) => s.bots);
  const selectedSymbol = useBotStore((s) => s.selectedSymbol);
  const selectSymbol = useBotStore((s) => s.selectSymbol);

  const symbols = Object.keys(bots);

  if (symbols.length === 0) {
    return null;
  }

  return (
    <div className="bot-tabs">
      {symbols.map((sym) => {
        const bot = bots[sym];
        const isSelected = sym === selectedSymbol;
        const hasPosition = bot?.position?.hasPosition;

        let dotClass = 'tab-dot monitoring'; // blue
        if (bot?.isActive && hasPosition) {
          dotClass = 'tab-dot trading'; // green pulsing
        } else if (bot?.isActive) {
          dotClass = 'tab-dot active'; // green
        } else if (!bot?.isActive) {
          dotClass = 'tab-dot idle'; // gray
        }

        return (
          <button
            key={sym}
            className={`bot-tab ${isSelected ? 'active' : ''}`}
            onClick={() => selectSymbol(sym)}
          >
            <span className={dotClass} />
            <span className="tab-symbol">{sym}</span>
            {hasPosition && <span className="tab-badge">POS</span>}
          </button>
        );
      })}
    </div>
  );
}
