import { signalPowerRows } from "./interface-view.js";

export function createPowerAmplifierDisplay(container) {
  const cards = [1, 2, 3, 4, 5, 6].map(() => {
    const card = document.createElement("article");
    card.className = "power-amplifier-card";
    const heading = document.createElement("div");
    heading.className = "power-amplifier-heading";
    const name = document.createElement("h3");
    const status = document.createElement("span");
    status.className = "power-amplifier-status";
    heading.append(name, status);
    const values = document.createElement("div");
    values.className = "power-amplifier-values";
    const power = document.createElement("strong");
    const watts = document.createElement("span");
    const unit = document.createElement("small");
    unit.textContent = " W";
    power.append(watts, unit);
    const electrical = document.createElement("span");
    electrical.className = "power-amplifier-electrical";
    const volts = document.createElement("span");
    const amps = document.createElement("span");
    electrical.append(volts, amps);
    values.append(power, electrical);
    const footer = document.createElement("div");
    footer.className = "power-amplifier-updated";
    const time = document.createElement("span");
    const enabled = document.createElement("span");
    footer.append(time, enabled);
    card.append(heading, values, footer);
    container.append(card);
    return { card, name, status, watts, volts, amps, time, enabled };
  });
  return (device) => {
    for (const [index, reading] of signalPowerRows(device).entries()) {
      const nodes = cards[index];
      nodes.name.textContent = reading.name;
      const routeHistory = reading.routeState === "last-known";
      nodes.status.textContent = routeHistory ? reading.status.includes("错误") ? "错·旧路由" : reading.status.includes("离线") ? "离线·旧" : reading.status.includes("待") ? "待·旧路由" : "历史路由"
        : ({ "已确认": "确认", "历史 · 未确认": "历史", "查询待确认": "待查询", "查询错误": "错误",
        "待确认 · 历史": "待·历史", "错误 · 历史": "错·历史", "离线 · 历史": "离线·旧", "离线 · 未知": "离线", "已确认 · 故障": "故障" })[reading.status]
        || reading.status.replaceAll(" · ", "·");
      nodes.card.dataset.source = String(reading.source);
      nodes.status.dataset.tone = reading.tone;
      nodes.card.dataset.history = String(reading.history);
      const route = reading.powerAmplifier ? `物理功放 PA${reading.powerAmplifier}${routeHistory ? "（上次确认路由）" : ""}` : "功放路由未知";
      const shared = [4, 5].includes(reading.source) ? "\nSignal04 与 Signal05 共用 PA4，此处是同一物理功放的读数。" : "";
      const description = `${reading.name} · ${route} · ${reading.status}\n电功率 ${reading.watts} W · 电压 ${reading.volts} V · 电流 ${reading.amps} A\n更新 ${reading.updatedAt}\n功放开关反馈：${reading.enabled}${reading.detail ? "\n" + reading.detail : ""}${shared}`;
      nodes.card.title = description;
      nodes.card.setAttribute("aria-label", description);
      nodes.watts.textContent = reading.watts;
      nodes.volts.textContent = reading.volts + "V";
      nodes.amps.textContent = reading.amps + "A";
      nodes.time.textContent = "更新 " + reading.updatedAt;
      nodes.time.title = reading.updatedAt;
      nodes.enabled.textContent = reading.enabled;
    }
  };
}
