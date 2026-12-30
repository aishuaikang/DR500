import { COMB_MODE, NOISE_FM_MODE, specialRequest } from "./output-bands.js";

// Submit one complete configuration. Device sequencing belongs to the Go service.
export function buildOutputRequest({ defense, waveform, band, draft, durationSeconds,
  narrowChannels, noise, centerMHz, offsetKHz }) {
  const narrow = narrowChannels.map(Number);
  if (narrow.length > 1 || narrow.some((address) => address !== 1)) {
    throw new Error("窄带仅支持 PA1");
  }
  const mode = defense === "comb" ? COMB_MODE : waveform;
  const hasSignal = defense && defense !== "comb" ||
    (mode === NOISE_FM_MODE ? noise.length > 0 : !!mode && !!band);
  // A selected waveform button alone does not select a signal output.
  const narrowOnly = narrow.length > 0 && !hasSignal;
  const request = {
    kind: narrowOnly ? "narrow" : defense ? "defense" : waveform ? "waveform" : "narrow",
    name: narrowOnly ? "" : defense || "",
    waveform: defense || narrowOnly ? 0 : Number(waveform || 0),
    durationSeconds: Number(durationSeconds),
    narrowChannels: narrow,
    noise: [],
  };
  if (narrowOnly) return request;
  if (defense && defense !== "comb") {
    if (defense === "aimed") request.centerMHz = Number(centerMHz);
    return request;
  }
  if (mode === NOISE_FM_MODE) {
    request.noise = noise.map(({ address, startMHz, stopMHz }) => ({
      address: Number(address), startMHz: Number(startMHz), stopMHz: Number(stopMHz),
    }));
    return request;
  }
  if (!band) return request;
  const special = specialRequest(mode, band, draft, durationSeconds, offsetKHz);
  if (!defense) request.waveform = mode;
  request.source = special.source;
  for (const key of ["centerMHz", "offsetKHz", "frequenciesText", "bandwidthsText"]) {
    if (Object.hasOwn(special, key)) request[key] = special[key];
  }
  return request;
}
