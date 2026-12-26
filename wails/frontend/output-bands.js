export const NOISE_FM_MODE = 52;
export const COMB_MODE = 40;
export const SPECIAL_SOURCES = [6, 5];
export const hasEditableOffset = (mode) => mode === 50;
export const sourceName = (source) => `Signal${String(source).padStart(2, "0")}`;

export function specialBandDisplayHighMHz({ source, highMHz }) {
  return source === 6 && highMHz % 1000 === 999 ? highMHz + 1 : highMHz;
}

export function createBands(state) {
  const centers = [500, 1500, 3000, 4500, 7000];
  const special = state.special.bands.map((band, index) => ({
    ...band, displayHighMHz: specialBandDisplayHighMHz(band), defaultMHz: centers[index],
  }));
  const noise = state.legacy.map(({ address, lowMHz, highMHz, startMHz, stopMHz }) => ({
    source: address, lowMHz, highMHz, startMHz, stopMHz,
  }));
  return { special, noise };
}

export function specialBandHint(band, mode) {
  const hint = "仅可单选　·　单位 MHz" + (band?.source === 6 ? "　·　上限归下一频段" : "");
  const preset = mode === COMB_MODE ? band?.combPreset : band;
  if (!preset?.startupAttenuationDB) return hint;
  const note = preset.powerNoteW ? `　·　功率备注 ${preset.powerNoteW} W` : "";
  return `${hint}　·　启动前自动衰减 ${preset.startupAttenuationDB} dB${note}`;
}

// Signal05 和 Signal06 共用一个选择，噪声调频各路独立。
export function toggleBand(selected, band) {
  if (selected.get(band.source) === band) {
    selected.delete(band.source);
    return;
  }
  if (SPECIAL_SOURCES.includes(band.source)) {
    for (const source of SPECIAL_SOURCES) selected.delete(source);
  }
  selected.set(band.source, band);
}

export function selectedBands(bands, selected, mode) {
  if (!mode) return [];
  const options = mode === NOISE_FM_MODE ? bands.noise : bands.special;
  return options.filter((band) => selected.get(band.source) === band);
}

export function centerFields(mode, centerMHz, offsetKHz) {
  const fields = { centerMHz: Number(centerMHz) };
  if (mode === 49) fields.offsetKHz = 0;
  else if (hasEditableOffset(mode)) fields.offsetKHz = Number(offsetKHz);
  return fields;
}

export function specialRequest(mode, band, draft, durationSeconds, offsetKHz) {
  const { source } = band;
  const request = { source, mode, durationSeconds: Number(durationSeconds) };
  if (mode !== COMB_MODE) {
    return { ...request, ...centerFields(mode, draft.centerMHz, offsetKHz) };
  }
  request.frequenciesText = draft.points.map((point) => point.frequencyMHz).join(", ");
  request.bandwidthsText = draft.points.map((point) => point.bandwidth).join(", ");
  return request;
}
