import { explainLogFrame } from "./api.js";
import { frameSearchTerm } from "./log-format.js";

// Only colour fixed columns in the compact view. The Go decoder supplies the
// actual field boundaries, descriptions and values when the operator expands it.
const columns = ["start", "fixed", "address", "function", "ack", "length"];

export function renderLogBytes(code, frame, query = "") {
  const bytes = frame.split(" ");
  const term = frameSearchTerm(query).toUpperCase();
  const match = term ? frame.toUpperCase().indexOf(term) : -1;
  return bytes.map((hex, i) => {
    const span = document.createElement("span");
    span.textContent = hex;
    if (bytes.length >= 8) {
      span.dataset.kind = columns[i] ?? (i === bytes.length - 2 ? "checksum" : i === bytes.length - 1 ? "end" : "param");
    }
    if (match >= 0 && i * 3 < match + term.length && i * 3 + 2 > match) span.className = "log-match";
    if (i) code.append(" ");
    code.append(span);
    return span;
  });
}

export function renderLogFields(details, fields, spans, numbered = false) {
  let selected;
  function highlight(field) {
    if (selected === field) return;
    selected?.item.classList.remove("is-selected");
    selected?.spans.forEach((span) => span.classList.remove("is-selected"));
    selected = field;
    if (!field) return;
    field.item.classList.add("is-selected");
    field.spans.forEach((span) => span.classList.add("is-selected"));
  }

  const heading = document.createElement("div");
  heading.className = "log-field-heading";
  heading.innerHTML = "<span>原始字节</span><span>字段</span><span>含义</span>";
  if (numbered) {
    heading.setAttribute("role", "row");
    const position = document.createElement("span");
    position.textContent = "字节位置";
    heading.prepend(position);
    for (const cell of heading.children) cell.setAttribute("role", "columnheader");
  }
  const rows = fields.map(({ offset, size, name, value, kind }) => {
    const item = document.createElement("div");
    item.className = "log-field";
    const raw = document.createElement("code");
    const field = { item, spans: spans.slice(offset, offset + size) };
    raw.dataset.kind = kind;
    raw.textContent = field.spans.map((span) => span.textContent).join(" ");
    const label = document.createElement("span");
    label.textContent = name;
    const description = document.createElement("span");
    description.textContent = value;
    item.append(raw, label, description);
    const position = size === 1 ? String(offset + 1) : `${offset + 1}–${offset + size}`;
    if (numbered) {
      const index = document.createElement("span");
      index.textContent = position;
      item.prepend(index);
      item.setAttribute("role", "row");
      for (const cell of item.children) cell.setAttribute("role", "cell");
      item.tabIndex = 0;
      item.addEventListener("focus", () => highlight(field));
      item.addEventListener("click", () => highlight(field));
    }
    // Expanding the table can move a different byte under a stationary pointer.
    // Keep the clicked field selected until the user actually moves again.
    const preview = (event) => {
      if (event.movementX || event.movementY) highlight(field);
    };
    item.addEventListener("pointermove", preview);
    for (const span of field.spans) {
      span.title = `第 ${position} 字节 · ${name} · ${value}`;
      span.dataset.kind = kind;
      span.addEventListener("pointermove", (event) => { if (!details.hidden) preview(event); });
    }
    return field;
  });
  details.replaceChildren(heading, ...rows.map(({ item }) => item));
  return { rows, highlight };
}

export function createLogFrame(id, frame, query) {
  const panel = document.createElement("div");
  panel.className = "log-frame";
  const bar = document.createElement("div");
  bar.className = "log-frame-bar";
  const toggle = document.createElement("button");
  toggle.type = "button";
  toggle.className = "log-frame-toggle";
  toggle.title = "点击字节查看对应字段，点击解析查看全部";
  toggle.setAttribute("aria-expanded", "false");
  toggle.setAttribute("aria-controls", `log-fields-${id}`);
  const code = document.createElement("code");
  code.className = "log-wire";
  const spans = renderLogBytes(code, frame, query);
  if (spans.length > 40) bar.classList.add("log-frame-bar--long");
  const action = document.createElement("span");
  action.className = "log-frame-action";
  action.textContent = "解析";
  toggle.append(code, action);
  const copy = document.createElement("button");
  copy.className = "log-copy-frame";
  copy.type = "button";
  copy.title = "只复制十六进制字节";
  copy.setAttribute("aria-label", "复制原始十六进制报文");
  copy.textContent = "复制";
  bar.append(toggle, copy);
  const details = document.createElement("div");
  details.id = `log-fields-${id}`;
  details.className = "log-fields";
  details.hidden = true;
  panel.append(bar, details);

  let loading = false;
  let table;
  toggle.addEventListener("click", async ({ target }) => {
    if (loading) return;
    const index = spans.indexOf(target);
    if (!details.hidden && (index < 0 || !table)) {
      details.hidden = true;
      toggle.setAttribute("aria-expanded", "false");
      action.textContent = "解析";
      table?.highlight(undefined);
      return;
    }
    if (!table) {
      loading = true;
      action.textContent = "读取中";
      try {
        const fields = await explainLogFrame(id);
        table = renderLogFields(details, fields, spans);
      } catch (error) {
        details.textContent = `无法解析，已保留原文。${error instanceof Error ? error.message : error}`;
      } finally {
        loading = false;
      }
    }
    if (!panel.isConnected) return;
    toggle.setAttribute("aria-expanded", "true");
    action.textContent = "收起";
    details.hidden = false;
    const field = table?.rows.find((row) => row.spans.includes(target));
    table?.highlight(field);
    const scroll = panel.closest(".log-scroll");
    const rect = scroll.getBoundingClientRect();
    const focus = field?.item ?? table?.rows[3]?.item ?? details;
    const bounds = focus.getBoundingClientRect();
    const top = Math.max(rect.top, bar.getBoundingClientRect().bottom);
    if (bounds.top < top) scroll.scrollTop -= top - bounds.top;
    else if (bounds.bottom > rect.bottom) {
      const distance = bounds.bottom - rect.bottom;
      scroll.scrollTop += field ? distance : Math.min(distance, panel.getBoundingClientRect().top - rect.top);
    }
  });
  return panel;
}
