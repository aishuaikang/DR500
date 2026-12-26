import { COMB_MODE, NOISE_FM_MODE } from "./output-bands.js";

export const DEFENSE_MODES = Object.freeze([
  { id: "aimed", label: "定频瞄准防御", waveform: NOISE_FM_MODE },
  { id: "barrage", label: "宽带拦阻防御", waveform: NOISE_FM_MODE },
  { id: "sweep", label: "扫频防御", waveform: NOISE_FM_MODE },
  { id: "comb", label: "梳状防御", waveform: COMB_MODE },
].map((mode) => Object.freeze(mode)));

export const DEFENSE_NOISE_PRESETS = Object.freeze([
  { source: 1, startMHz: 860, stopMHz: 915 },
  { source: 2, startMHz: 1550, stopMHz: 1650 },
  { source: 3, startMHz: 2400, stopMHz: 2485 },
  { source: 4, startMHz: 5725, stopMHz: 5850 },
].map((preset) => Object.freeze(preset)));

const AIMED_BANDWIDTH_MHZ = 80;

export function aimedNoiseRange(noiseBands, centerText) {
  if (centerText == null || (typeof centerText === "string" && !centerText.trim())) {
    throw new Error("请填写中心频点");
  }
  const text = String(centerText).trim();
  if (!["string", "number"].includes(typeof centerText) || !/^\d+$/.test(text) || !Number.isSafeInteger(Number(text))) {
    throw new Error("中心频点需为 MHz 整数");
  }
  const centerMHz = Number(text);
  // At a shared endpoint, keep the center assigned to the higher signal band.
  const band = [...noiseBands].sort((a, b) => b.lowMHz - a.lowMHz)
    .find(({ lowMHz, highMHz }) => centerMHz >= lowMHz && centerMHz <= highMHz);
  if (!band) throw new Error("中心频点不在可用信号源频段内");
  const { source, lowMHz, highMHz } = band;
  if (highMHz - lowMHz < AIMED_BANDWIDTH_MHZ) {
    throw new Error("信号源频段不足 80 MHz，无法设置定频范围");
  }
  const startMHz = Math.max(lowMHz, Math.min(centerMHz - AIMED_BANDWIDTH_MHZ / 2, highMHz - AIMED_BANDWIDTH_MHZ));
  return { source, startMHz, stopMHz: startMHz + AIMED_BANDWIDTH_MHZ };
}
