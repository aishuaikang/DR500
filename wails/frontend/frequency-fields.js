export const MIN_NOISE_BANDWIDTH_MHZ = 20;
export const NOISE_BANDWIDTH_HINT = `带宽至少 ${MIN_NOISE_BANDWIDTH_MHZ} MHz`;

export function integerError({ value, min, max }) {
  const text = String(value ?? "").trim();
  if (!text) return "请填写数值";
  if (!/^\d+$/.test(text) || !Number.isSafeInteger(Number(text))) return "请填写整数";
  if (Number(text) < min || Number(text) > max) return `范围为 ${min}–${max}`;
  return "";
}

export function noiseBandwidthError(start, stop) {
  if (integerError(start) || integerError(stop)) return "";
  const width = Number(stop.value) - Number(start.value);
  if (width < 0) return "不能小于起始频率";
  return width < MIN_NOISE_BANDWIDTH_MHZ ? `当前 ${width} MHz，${NOISE_BANDWIDTH_HINT}` : "";
}

export function frequencyError(input) {
  const error = integerError(input);
  if (error && input.matches(".point-frequency, .noise-start, .noise-stop, [id^=center-frequency-]")) {
    const displayHighMHz = Number(input.dataset?.displayHighMHz);
    if (displayHighMHz > Number(input.max)) return `请填 ${input.min} ≤ 频点 < ${displayHighMHz} MHz 的整数`;
    return `请填 ${input.min}–${input.max} MHz 的整数`;
  }
  if (error || !input.matches(".noise-stop")) return error;
  const start = input.parentElement.querySelector(".noise-start");
  return noiseBandwidthError(start, input);
}

export function setFieldError(input, message = "") {
  input.hint = message;
  if (message) input.setAttribute("aria-invalid", "true");
  else input.removeAttribute("aria-invalid");
}

export function focusField(input) {
  input.updateComplete.then(() => {
    if (!input.isConnected) return;
    input.focus({ preventScroll: true });
    input.scrollIntoView({ block: "nearest" });
  });
}

export function validateFields(inputs, errorFor = frequencyError) {
  let first;
  for (const input of inputs) {
    const message = errorFor(input);
    setFieldError(input, message);
    if (message) first ??= input;
  }
  if (first) focusField(first);
  return !first;
}

export function bindFieldChecks(container, errorFor = frequencyError) {
  function check({ target, type }) {
    if (!target.matches("wa-number-input.frequency-input")) return;
    if (type === "focusout" || target.hasAttribute("aria-invalid") || Number(target.value) > target.max ||
        (target.matches(".noise-stop") && !integerError(target))) {
      setFieldError(target, errorFor(target));
    }
    if (target.matches(".noise-start")) {
      const stop = target.parentElement.querySelector(".noise-stop");
      if (stop.hasAttribute("aria-invalid") || type === "focusout" || !integerError(stop)) setFieldError(stop, errorFor(stop));
    }
  }
  container.addEventListener("input", check);
  container.addEventListener("focusout", check);
}
