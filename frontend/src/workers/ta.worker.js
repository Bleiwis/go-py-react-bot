// Technical Analysis Math Helpers
function calculateSMA(closes, window) {
  const sma = [];
  for (let i = 0; i < closes.length; i++) {
    if (i < window - 1) {
      sma.push(NaN);
      continue;
    }
    let sum = 0;
    for (let j = 0; j < window; j++) {
      sum += closes[i - j];
    }
    sma.push(sum / window);
  }
  return sma;
}

function calculateEMA(closes, window) {
  const ema = [];
  if (closes.length === 0) return [];
  const k = 2 / (window + 1);
  let prevEma = closes[0];
  ema.push(prevEma);
  for (let i = 1; i < closes.length; i++) {
    const curEma = closes[i] * k + prevEma * (1 - k);
    ema.push(curEma);
    prevEma = curEma;
  }
  return ema;
}

function calculateRSI(data, window = 14) {
  if (data.length < window + 1) return Array(data.length).fill(NaN);
  const rsi = [];
  let gains = 0;
  let losses = 0;
  for (let i = 1; i <= window; i++) {
    const diff = data[i].close - data[i - 1].close;
    if (diff > 0) gains += diff;
    else losses -= diff;
  }
  let avgGain = gains / window;
  let avgLoss = losses / window;
  rsi.push(avgLoss === 0 ? 100 : 100 - 100 / (1 + avgGain / avgLoss));
  for (let i = window + 1; i < data.length; i++) {
    const diff = data[i].close - data[i - 1].close;
    const gain = diff > 0 ? diff : 0;
    const loss = diff < 0 ? -diff : 0;
    avgGain = (avgGain * (window - 1) + gain) / window;
    avgLoss = (avgLoss * (window - 1) + loss) / window;
    rsi.push(avgLoss === 0 ? 100 : 100 - 100 / (1 + avgGain / avgLoss));
  }
  const prefix = Array(window).fill(NaN);
  return prefix.concat(rsi);
}

function calculateWMA(values, window) {
  const wma = [];
  const denom = (window * (window + 1)) / 2;
  for (let i = 0; i < values.length; i++) {
    if (i < window - 1) {
      wma.push(NaN);
      continue;
    }
    let sum = 0;
    for (let j = 0; j < window; j++) {
      sum += values[i - j] * (window - j);
    }
    wma.push(sum / denom);
  }
  return wma;
}

function calculateHMA(values, window = 9) {
  const halfLen = Math.floor(window / 2);
  const sqrtLen = Math.floor(Math.sqrt(window));
  const wmaHalf = calculateWMA(values, halfLen);
  const wmaFull = calculateWMA(values, window);
  const diff = [];
  for (let i = 0; i < values.length; i++) {
    if (isNaN(wmaHalf[i]) || isNaN(wmaFull[i])) {
      diff.push(NaN);
    } else {
      diff.push(2 * wmaHalf[i] - wmaFull[i]);
    }
  }
  return calculateWMA(diff, sqrtLen);
}

function calculateStochastic(data, kWindow = 14, dWindow = 3, smoothK = 3) {
  const rawK = [];
  for (let i = 0; i < data.length; i++) {
    if (i < kWindow - 1) {
      rawK.push(NaN);
      continue;
    }
    let low = Infinity;
    let high = -Infinity;
    for (let j = 0; j < kWindow; j++) {
      const item = data[i - j];
      if (item.low < low) low = item.low;
      if (item.high > high) high = item.high;
    }
    const close = data[i].close;
    if (high === low) {
      rawK.push(50);
    } else {
      rawK.push((100 * (close - low)) / (high - low));
    }
  }
  const k = calculateSMA(rawK.map(v => isNaN(v) ? 0 : v), smoothK);
  for (let i = 0; i < k.length; i++) {
    if (i < kWindow - 1 + smoothK - 1) k[i] = NaN;
  }
  const d = calculateSMA(k.map(v => isNaN(v) ? 0 : v), dWindow);
  for (let i = 0; i < d.length; i++) {
    if (i < kWindow - 1 + smoothK - 1 + dWindow - 1) d[i] = NaN;
  }
  return { k, d };
}

function calculateCCI(data, window = 20) {
  const cci = [];
  const typicalPrices = data.map(item => (item.high + item.low + item.close) / 3);
  const tpSma = calculateSMA(typicalPrices, window);
  for (let i = 0; i < data.length; i++) {
    if (i < window - 1) {
      cci.push(NaN);
      continue;
    }
    const smaVal = tpSma[i];
    let meanDev = 0;
    for (let j = 0; j < window; j++) {
      meanDev += Math.abs(typicalPrices[i - j] - smaVal);
    }
    meanDev /= window;
    if (meanDev === 0) {
      cci.push(0);
    } else {
      cci.push((typicalPrices[i] - smaVal) / (0.015 * meanDev));
    }
  }
  return cci;
}

function calculateADX(data, window = 14) {
  if (data.length < window * 2) {
    return {
      adx: Array(data.length).fill(NaN),
      plusDI: Array(data.length).fill(NaN),
      minusDI: Array(data.length).fill(NaN),
    };
  }
  const tr = [];
  const plusDM = [];
  const minusDM = [];
  for (let i = 0; i < data.length; i++) {
    if (i === 0) {
      tr.push(data[i].high - data[i].low);
      plusDM.push(0);
      minusDM.push(0);
      continue;
    }
    const prev = data[i - 1];
    const cur = data[i];
    const trVal = Math.max(
      cur.high - cur.low,
      Math.abs(cur.high - prev.close),
      Math.abs(cur.low - prev.close)
    );
    tr.push(trVal);
    const up = cur.high - prev.high;
    const down = prev.low - cur.low;
    if (up > down && up > 0) plusDM.push(up);
    else plusDM.push(0);
    if (down > up && down > 0) minusDM.push(down);
    else minusDM.push(0);
  }
  const plusDI = [];
  const minusDI = [];
  let smoothedTR = 0;
  let smoothedPlusDM = 0;
  let smoothedMinusDM = 0;
  for (let i = 0; i < window; i++) {
    smoothedTR += tr[i];
    smoothedPlusDM += plusDM[i];
    smoothedMinusDM += minusDM[i];
    plusDI.push(NaN);
    minusDI.push(NaN);
  }
  plusDI.push(smoothedTR === 0 ? 0 : (100 * smoothedPlusDM) / smoothedTR);
  minusDI.push(smoothedTR === 0 ? 0 : (100 * smoothedMinusDM) / smoothedTR);
  const dx = [];
  for (let i = 0; i < window; i++) dx.push(NaN);
  const calcDX = (p, m) => (p + m === 0 ? 0 : (100 * Math.abs(p - m)) / (p + m));
  dx.push(calcDX(plusDI[window], minusDI[window]));
  for (let i = window + 1; i < data.length; i++) {
    smoothedTR = smoothedTR - smoothedTR / window + tr[i];
    smoothedPlusDM = smoothedPlusDM - smoothedPlusDM / window + plusDM[i];
    smoothedMinusDM = smoothedMinusDM - smoothedMinusDM / window + minusDM[i];
    const pDI = smoothedTR === 0 ? 0 : (100 * smoothedPlusDM) / smoothedTR;
    const mDI = smoothedTR === 0 ? 0 : (100 * smoothedMinusDM) / smoothedTR;
    plusDI.push(pDI);
    minusDI.push(mDI);
    dx.push(calcDX(pDI, mDI));
  }
  const adx = [];
  let sumDX = 0;
  for (let i = 0; i < window * 2; i++) {
    adx.push(NaN);
    if (i >= window && i < window * 2) {
      sumDX += dx[i];
    }
  }
  adx.push(sumDX / window);
  for (let i = window * 2 + 1; i < data.length; i++) {
    sumDX = sumDX - dx[i - window] + dx[i];
    adx.push(sumDX / window);
  }
  return { adx, plusDI, minusDI };
}

function calculateAwesomeOscillator(data) {
  const ao = [];
  const medians = data.map(item => (item.high + item.low) / 2);
  const sma5 = calculateSMA(medians, 5);
  const sma34 = calculateSMA(medians, 34);
  for (let i = 0; i < data.length; i++) {
    if (isNaN(sma5[i]) || isNaN(sma34[i])) {
      ao.push(NaN);
    } else {
      ao.push(sma5[i] - sma34[i]);
    }
  }
  return ao;
}

function calculateMomentum(closes, window = 10) {
  const mom = [];
  for (let i = 0; i < closes.length; i++) {
    if (i < window) {
      mom.push(NaN);
    } else {
      mom.push(closes[i] - closes[i - window]);
    }
  }
  return mom;
}

function calculateStochasticRSI(rsiValues, kWindow = 14, dWindow = 3, smoothK = 3) {
  const rawStochRsi = [];
  for (let i = 0; i < rsiValues.length; i++) {
    if (i < kWindow - 1 || isNaN(rsiValues[i])) {
      rawStochRsi.push(NaN);
      continue;
    }
    let minVal = Infinity;
    let maxVal = -Infinity;
    let hasNaN = false;
    for (let j = 0; j < kWindow; j++) {
      const val = rsiValues[i - j];
      if (isNaN(val)) {
        hasNaN = true;
        break;
      }
      if (val < minVal) minVal = val;
      if (val > maxVal) maxVal = val;
    }
    if (hasNaN) {
      rawStochRsi.push(NaN);
    } else if (maxVal === minVal) {
      rawStochRsi.push(50);
    } else {
      rawStochRsi.push((100 * (rsiValues[i] - minVal)) / (maxVal - minVal));
    }
  }
  const k = calculateSMA(rawStochRsi.map(v => isNaN(v) ? 0 : v), smoothK);
  for (let i = 0; i < k.length; i++) {
    if (isNaN(rawStochRsi[i])) k[i] = NaN;
  }
  const d = calculateSMA(k.map(v => isNaN(v) ? 0 : v), dWindow);
  for (let i = 0; i < d.length; i++) {
    if (isNaN(k[i])) d[i] = NaN;
  }
  return { k, d };
}

function calculateWilliamsR(data, window = 14) {
  const r = [];
  for (let i = 0; i < data.length; i++) {
    if (i < window - 1) {
      r.push(NaN);
      continue;
    }
    let low = Infinity;
    let high = -Infinity;
    for (let j = 0; j < window; j++) {
      const item = data[i - j];
      if (item.low < low) low = item.low;
      if (item.high > high) high = item.high;
    }
    const close = data[i].close;
    if (high === low) {
      r.push(-50);
    } else {
      r.push((-100 * (high - close)) / (high - low));
    }
  }
  return r;
}

function calculateBullBearPower(closes, highs, lows, window = 13) {
  const ema = calculateEMA(closes, window);
  const bbp = [];
  for (let i = 0; i < closes.length; i++) {
    if (isNaN(ema[i])) {
      bbp.push(NaN);
    } else {
      const bull = highs[i] - ema[i];
      const bear = lows[i] - ema[i];
      bbp.push(bull + bear);
    }
  }
  return bbp;
}

function calculateUltimateOscillator(data, w1 = 7, w2 = 14, w3 = 28) {
  const uo = [];
  if (data.length < w3 + 1) return Array(data.length).fill(NaN);
  const bp = [];
  const tr = [];
  for (let i = 0; i < data.length; i++) {
    if (i === 0) {
      bp.push(0);
      tr.push(data[i].high - data[i].low);
      continue;
    }
    const cur = data[i];
    const prev = data[i - 1];
    const minLClose = Math.min(cur.low, prev.close);
    const maxHClose = Math.max(cur.high, prev.close);
    bp.push(cur.close - minLClose);
    tr.push(maxHClose - minLClose);
  }
  const getSum = (arr, startIdx, w) => {
    let sum = 0;
    for (let j = 0; j < w; j++) {
      sum += arr[startIdx - j];
    }
    return sum;
  };
  for (let i = 0; i < data.length; i++) {
    if (i < w3) {
      uo.push(NaN);
      continue;
    }
    const bp7 = getSum(bp, i, w1);
    const tr7 = getSum(tr, i, w1);
    const bp14 = getSum(bp, i, w2);
    const tr14 = getSum(tr, i, w2);
    const bp28 = getSum(bp, i, w3);
    const tr28 = getSum(tr, i, w3);
    const avg7 = tr7 === 0 ? 0 : bp7 / tr7;
    const avg14 = tr14 === 0 ? 0 : bp14 / tr14;
    const avg28 = tr28 === 0 ? 0 : bp28 / tr28;
    uo.push((100 * (4 * avg7 + 2 * avg14 + avg28)) / (4 + 2 + 1));
  }
  return uo;
}

function calculateIchimokuBaseLine(data, window = 26) {
  const baseLine = [];
  for (let i = 0; i < data.length; i++) {
    if (i < window - 1) {
      baseLine.push(NaN);
      continue;
    }
    let low = Infinity;
    let high = -Infinity;
    for (let j = 0; j < window; j++) {
      const item = data[i - j];
      if (item.low < low) low = item.low;
      if (item.high > high) high = item.high;
    }
    baseLine.push((high + low) / 2);
  }
  return baseLine;
}

function calculateVWMA(data, window = 20) {
  const vwma = [];
  for (let i = 0; i < data.length; i++) {
    if (i < window - 1) {
      vwma.push(NaN);
      continue;
    }
    let sumPV = 0;
    let sumV = 0;
    for (let j = 0; j < window; j++) {
      const item = data[i - j];
      const vol = Number(item.volume) || 1;
      sumPV += item.close * vol;
      sumV += vol;
    }
    vwma.push(sumPV / (sumV || 1));
  }
  return vwma;
}

self.onmessage = (e) => {
  const { candleData } = e.data;
  if (!candleData || candleData.length < 35) {
    self.postMessage({
      oscillators: { buy: 0, sell: 0, neutral: 11 },
      movingAverages: { buy: 0, sell: 0, neutral: 15 },
      summary: { buy: 0, sell: 0, neutral: 26 }
    });
    return;
  }

  const closes = candleData.map(c => c.close);
  const highs = candleData.map(c => c.high);
  const lows = candleData.map(c => c.low);
  const latestClose = closes[closes.length - 1];

  let maBuy = 0;
  let maSell = 0;
  let maNeutral = 0;

  // 15 Moving Averages: Close vs EMA/SMA (10, 20, 30, 50, 100, 200), plus Ichimoku, VWMA, and Hull MA.
  const maPeriods = [10, 20, 30, 50, 100, 200];
  
  for (const p of maPeriods) {
    const ema = calculateEMA(closes, p);
    const emaVal = ema[ema.length - 1];
    if (!isNaN(emaVal)) {
      if (latestClose > emaVal) maBuy++;
      else maSell++;
    } else {
      maNeutral++;
    }

    const sma = calculateSMA(closes, p);
    const smaVal = sma[sma.length - 1];
    if (!isNaN(smaVal)) {
      if (latestClose > smaVal) maBuy++;
      else maSell++;
    } else {
      maNeutral++;
    }
  }

  const ichi = calculateIchimokuBaseLine(candleData, 26);
  const ichiVal = ichi[ichi.length - 1];
  if (!isNaN(ichiVal)) {
    if (latestClose > ichiVal) maBuy++;
    else maSell++;
  } else {
    maNeutral++;
  }

  const vwma = calculateVWMA(candleData, 20);
  const vwmaVal = vwma[vwma.length - 1];
  if (!isNaN(vwmaVal)) {
    if (latestClose > vwmaVal) maBuy++;
    else maSell++;
  } else {
    maNeutral++;
  }

  const hma = calculateHMA(closes, 9);
  const hmaVal = hma[hma.length - 1];
  if (!isNaN(hmaVal)) {
    if (latestClose > hmaVal) maBuy++;
    else maSell++;
  } else {
    maNeutral++;
  }

  // 11 Oscillators:
  let oscBuy = 0;
  let oscSell = 0;
  let oscNeutral = 0;

  // 1. RSI (14)
  const rsi = calculateRSI(candleData, 14);
  const rsiVal = rsi[rsi.length - 1];
  if (!isNaN(rsiVal)) {
    if (rsiVal < 30) oscBuy++;
    else if (rsiVal > 70) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 2. Stochastic %K (14, 3, 3)
  const stoch = calculateStochastic(candleData, 14, 3, 3);
  const stochK = stoch.k[stoch.k.length - 1];
  if (!isNaN(stochK)) {
    if (stochK < 20) oscBuy++;
    else if (stochK > 80) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 3. Commodity Channel Index (CCI) (20)
  const cci = calculateCCI(candleData, 20);
  const cciVal = cci[cci.length - 1];
  if (!isNaN(cciVal)) {
    if (cciVal < -100) oscBuy++;
    else if (cciVal > 100) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 4. Average Directional Index (ADX) (14)
  const adxData = calculateADX(candleData, 14);
  const adxVal = adxData.adx[adxData.adx.length - 1];
  const plusDIVal = adxData.plusDI[adxData.plusDI.length - 1];
  const minusDIVal = adxData.minusDI[adxData.minusDI.length - 1];
  if (!isNaN(adxVal) && !isNaN(plusDIVal) && !isNaN(minusDIVal)) {
    if (plusDIVal > minusDIVal && adxVal > 20) oscBuy++;
    else if (minusDIVal > plusDIVal && adxVal > 20) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 5. Awesome Oscillator (AO)
  const ao = calculateAwesomeOscillator(candleData);
  const aoVal = ao[ao.length - 1];
  const aoPrev = ao[ao.length - 2];
  if (!isNaN(aoVal) && !isNaN(aoPrev)) {
    if (aoVal > 0 && aoVal > aoPrev) oscBuy++;
    else if (aoVal < 0 && aoVal < aoPrev) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 6. Momentum (10)
  const mom = calculateMomentum(closes, 10);
  const momVal = mom[mom.length - 1];
  if (!isNaN(momVal)) {
    if (momVal > 0) oscBuy++;
    else if (momVal < 0) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 7. MACD Level (12, 26)
  const ema12 = calculateEMA(closes, 12);
  const ema26 = calculateEMA(closes, 26);
  const macdLine = ema12.map((val, idx) => val - ema26[idx]);
  const signalLine = calculateEMA(macdLine, 9);
  const macdVal = macdLine[macdLine.length - 1];
  const sigVal = signalLine[signalLine.length - 1];
  if (!isNaN(macdVal) && !isNaN(sigVal)) {
    if (macdVal > sigVal) oscBuy++;
    else if (macdVal < sigVal) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 8. Stochastic RSI Fast (3, 3, 14, 14)
  const stochRsi = calculateStochasticRSI(rsi, 14, 3, 3);
  const stochRsiK = stochRsi.k[stochRsi.k.length - 1];
  if (!isNaN(stochRsiK)) {
    if (stochRsiK < 20) oscBuy++;
    else if (stochRsiK > 80) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 9. Williams Percent Range (14)
  const wr = calculateWilliamsR(candleData, 14);
  const wrVal = wr[wr.length - 1];
  if (!isNaN(wrVal)) {
    if (wrVal < -80) oscBuy++;
    else if (wrVal > -20) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 10. Bull Bear Power
  const bbp = calculateBullBearPower(closes, highs, lows, 13);
  const bbpVal = bbp[bbp.length - 1];
  if (!isNaN(bbpVal)) {
    if (bbpVal > 0) oscBuy++;
    else if (bbpVal < 0) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  // 11. Ultimate Oscillator (7, 14, 28)
  const uo = calculateUltimateOscillator(candleData, 7, 14, 28);
  const uoVal = uo[uo.length - 1];
  if (!isNaN(uoVal)) {
    if (uoVal > 50) oscBuy++;
    else if (uoVal < 50) oscSell++;
    else oscNeutral++;
  } else {
    oscNeutral++;
  }

  self.postMessage({
    oscillators: { buy: oscBuy, sell: oscSell, neutral: oscNeutral },
    movingAverages: { buy: maBuy, sell: maSell, neutral: maNeutral },
    summary: {
      buy: oscBuy + maBuy,
      sell: oscSell + maSell,
      neutral: oscNeutral + maNeutral
    }
  });
};
