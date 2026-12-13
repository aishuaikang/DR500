import * as api from "./api.js";
import { LOG_LEVELS, logLine, matchesLog, splitLogMessage } from "./log-format.js";
import { createLogFrame } from "./log-frame.js";
import { bindLogSearch, logPosition, restoreLogPosition } from "./log-interactions.js";

function cell(className, text, query = "") {
  const span = document.createElement("span");
  span.className = "log-entry__" + className;
  const index = query ? text.toLowerCase().indexOf(query) : -1;
  if (index < 0) {
    span.textContent = text;
  } else {
    const mark = document.createElement("mark");
    mark.textContent = text.slice(index, index + query.length);
    span.append(text.slice(0, index), mark, text.slice(index + query.length));
  }
  return span;
}

function logRecord(entry, id, query) {
  const row = document.createElement("li");
  row.className = "log-entry";
  row.dataset.level = entry.level;
  row.dataset.id = id;
  const { message, address, ack, frame } = splitLogMessage(entry.message);
  const level = cell("level", LOG_LEVELS[entry.level] ?? entry.level);
  level.title = entry.level;
  const meta = [address && `ADDR=${address}`, ack && `ACK=${ack}`].filter(Boolean).join("  ");
  const copy = document.createElement("button");
  copy.className = "log-copy";
  copy.type = "button";
  copy.title = "复制整条原始日志";
  copy.setAttribute("aria-label", `复制 ${entry.time} 的原始日志`);
  const tools = document.createElement("div");
  tools.className = "log-entry__tools";
  if (frame) {
    const open = document.createElement("button");
    open.type = "button";
    open.className = "log-open-detail";
    open.title = "在独立窗口查看报文详情";
    open.setAttribute("aria-label", `在独立窗口查看 ${entry.time} 的报文详情`);
    open.textContent = "详情";
    tools.append(open);
  }
  tools.append(copy);
  row.append(level, cell("time", entry.time, query), cell("meta", meta, query), tools, cell("message", message, query));
  return { entry, row, frame };
}

export function createLogView(root, perform) {
  root.innerHTML = `
    <div class="log-actions">
      <wa-input id="log-search" size="s" label="搜索日志" placeholder="搜索内容、时间或报文" with-clear autocomplete="off" spellcheck="false">
        <wa-icon slot="start" src="./assets/icons/search.svg" aria-hidden="true"></wa-icon>
      </wa-input>
      <wa-button type="button" size="s" appearance="plain" id="log-save" title="保存全部日志（包括已隐藏的记录）" disabled><wa-icon src="./assets/icons/download.svg" aria-hidden="true"></wa-icon><span class="sr-only">保存全部日志</span></wa-button>
      <wa-button type="button" size="s" appearance="plain" variant="danger" id="log-clear" title="清空所有窗口的全部日志" disabled><wa-icon src="./assets/icons/trash-2.svg" aria-hidden="true"></wa-icon><span class="sr-only">清空全部日志</span></wa-button>
      <div class="log-types" role="group" aria-label="日志类型，可多选">
        ${Object.entries({ ALL: "全部", ...LOG_LEVELS }).map(([value, label]) =>
          `<wa-button type="button" size="s" appearance="plain" data-log-type="${value}" title="${value === "ALL" ? "全部类型" : label + " · " + value}" aria-pressed="false" disabled>${label}</wa-button>`
        ).join("")}
      </div>
      <div class="log-options">
        <wa-checkbox id="hide-heartbeats" size="s" disabled>隐藏心跳</wa-checkbox>
        <wa-checkbox id="show-log-frames" size="s" disabled>显示报文</wa-checkbox>
        <span class="log-count"></span>
        <wa-button type="button" size="s" variant="brand" appearance="plain" class="log-jump" hidden>
          <wa-icon slot="start" src="./assets/icons/arrow-down.svg" aria-hidden="true"></wa-icon><span></span>
        </wa-button>
      </div>
    </div>
    <div class="log-viewport">
      <div class="log-scroll" id="log-scroll" role="region" aria-label="通信记录" tabindex="0">
        <ol class="log-list" id="log-list"></ol>
        <p class="log-empty">暂无日志</p>
      </div>
      <span class="sr-only log-announcement" role="status"></span>
    </div>`;
  const scroll = root.querySelector("#log-scroll");
  const list = root.querySelector("#log-list");
  const count = root.querySelector(".log-count");
  const empty = root.querySelector(".log-empty");
  const hide = root.querySelector("#hide-heartbeats");
  const frames = root.querySelector("#show-log-frames");
  const save = root.querySelector("#log-save");
  const clear = root.querySelector("#log-clear");
  const filters = root.querySelectorAll("[data-log-type]");
  const search = root.querySelector("#log-search");
  const jump = root.querySelector(".log-jump");
  const announcement = root.querySelector(".log-announcement");
  const jumpLabel = jump.querySelector("span");
  let state;
  let revision;
  let filterKey;
  let query = "";
  let framesVisible;
  let rows = new Map();
  let following = true;
  let unread = 0;
  let readingPosition;
  let clampedTop;
  let restoreWhenVisible = false;

  function updateJump() {
    if (following) unread = 0;
    count.hidden = !following;
    jump.hidden = following;
    jump.title = `回到最新 · ${count.textContent}`;
    jumpLabel.textContent = unread ? `${unread} 条新记录` : "回到最新";
  }

  function scrollToLatest() {
    following = true;
    readingPosition = clampedTop = undefined;
    restoreWhenVisible = false;
    scroll.scrollTop = scroll.scrollHeight;
    updateJump();
  }

  jump.addEventListener("click", () => {
    scroll.focus({ preventScroll: true });
    scrollToLatest();
  });
  function atEnd() {
    return scroll.scrollTop + scroll.clientHeight >= scroll.scrollHeight - 4;
  }
  function restoreReadingPosition() {
    restoreWhenVisible = !scroll.clientHeight;
    if (restoreWhenVisible) return;
    restoreLogPosition(scroll, rows, readingPosition);
    // Shorter rows can force the viewport to the end. This isn't a user scroll.
    clampedTop = atEnd() ? scroll.scrollTop : undefined;
    if (clampedTop == null) readingPosition = logPosition(scroll, list);
  }
  function trackScroll() {
    if (!scroll.clientHeight) return;
    if (restoreWhenVisible) return restoreReadingPosition();
    if (clampedTop === scroll.scrollTop) return;
    clampedTop = undefined;
    const latest = atEnd();
    readingPosition = latest ? undefined : logPosition(scroll, list);
    if (latest === following) return;
    following = latest;
    updateJump();
  }
  scroll.addEventListener("scroll", trackScroll);
  // Expanding fields can move the end of the list without a scroll event.
  new ResizeObserver(trackScroll).observe(list);
  // Keep the reading position when the log window is resized or restored.
  new ResizeObserver(() => {
    if (following && scroll.clientHeight) scrollToLatest();
    else if (restoreWhenVisible) restoreReadingPosition();
  }).observe(scroll);

  for (const button of filters) {
    button.addEventListener("click", () => perform(() => api.toggleLogLevel(button.dataset.logType)));
  }
  function bindOption(input, set, current) {
    input.addEventListener("change", () => {
      const value = input.checked;
      perform(async () => {
        try {
          await set(value);
        } catch (error) {
          input.checked = current();
          throw error;
        }
      });
    });
  }
  bindOption(hide, api.setHideHeartbeatLogs, () => Boolean(state.hideHeartbeatLogs));
  bindOption(frames, api.setShowLogFrames, () => state.showLogFrames !== false);
  save.addEventListener("click", () => perform(api.saveLog));
  clear.addEventListener("click", () => perform(api.clearLog));
  let feedbackTimer;
  let copiedButton;
  function clearCopyFeedback() {
    clearTimeout(feedbackTimer);
    if (!copiedButton) return;
    copiedButton.classList.remove("is-copied");
    if (copiedButton.classList.contains("log-copy-frame")) copiedButton.textContent = "复制";
    copiedButton = undefined;
    announcement.textContent = "";
  }
  list.addEventListener("click", (event) => {
    const open = event.target.closest(".log-open-detail");
    if (open) {
      const id = Number(open.closest(".log-entry").dataset.id);
      if (rows.has(id)) perform(() => api.openLogDetail(id));
      return;
    }
    const copy = event.target.closest(".log-copy, .log-copy-frame");
    if (!copy) return;
    const row = copy.closest(".log-entry");
    const record = rows.get(Number(row.dataset.id));
    if (!record) return;
    const frameOnly = copy.classList.contains("log-copy-frame");
    const text = frameOnly ? record.frame : logLine(record.entry);
    clearCopyFeedback();
    perform(async () => {
      copy.disabled = true;
      try {
        await api.copyLogText(text);
      } finally {
        copy.disabled = false;
      }
      clearCopyFeedback();
      copiedButton = copy;
      copy.classList.add("is-copied");
      if (frameOnly) copy.textContent = "已复制";
      announcement.textContent = frameOnly ? "已复制十六进制报文" : "已复制整条日志";
      feedbackTimer = setTimeout(clearCopyFeedback, 1500);
    });
  });

  bindLogSearch(search, () => state?.logs?.length ?? 0, (term) => {
    query = term;
    if (state) renderLogs(state);
  });
  document.addEventListener("keydown", (event) => {
    if (!(event.ctrlKey || event.metaKey) || event.key.toLowerCase() !== "f" || !search.offsetHeight) return;
    event.preventDefault();
    search.focus();
    search.select();
  });

  function renderLogs(snapshot) {
    const hideHeartbeat = Boolean(snapshot.hideHeartbeatLogs);
    const showFrames = snapshot.showLogFrames !== false;
    const levels = snapshot.logLevels ?? [];
    const key = JSON.stringify([levels, hideHeartbeat, query]);
    const filtersChanged = filterKey !== key;
    const framesChanged = framesVisible !== showFrames;
    state = snapshot;
    if (!filtersChanged && !framesChanged && revision != null && revision === state.logRevision) return;

    if (filtersChanged) {
      for (const button of filters) {
        const type = button.dataset.logType;
        const selected = type === "ALL" ? !levels.length : levels.includes(type);
        button.setAttribute("aria-pressed", String(selected));
        button.disabled = false;
      }
      filterKey = key;
      hide.checked = hideHeartbeat;
      hide.disabled = false;
      following = true;
    }
    if (framesChanged) {
      framesVisible = showFrames;
      frames.checked = showFrames;
      frames.disabled = false;
      search.placeholder = showFrames ? "搜索内容、时间或报文" : "搜索内容或时间";
    }

    const entries = state.logs ?? [];
    const next = new Map();
    const added = document.createDocumentFragment();
    // The append revision, unlike time or array position, survives buffer rollover.
    const first = state.logRevision - entries.length + 1;
    if (filtersChanged || state.logRevision == null) {
      rows.clear();
      list.replaceChildren();
    }
    let matching = 0;
    entries.forEach((entry, index) => {
      if (!matchesLog(entry, query, showFrames, levels)) return;
      matching++;
      if (hideHeartbeat && entry.heartbeat) return;
      const id = state.logRevision == null ? index : first + index;
      const existing = rows.get(id);
      const record = existing ?? logRecord(entry, id, query);
      if (record.frame && (!existing || framesChanged)) {
        if (showFrames) {
          record.panel ??= createLogFrame(id, record.frame, query);
          record.row.append(record.panel);
        } else {
          record.panel?.remove();
        }
      }
      // A frame-only match can reappear between two retained text matches.
      if (!existing || (framesChanged && query)) added.append(record.row);
      if (!following && id > revision) unread++;
      next.set(id, record);
    });
    for (const [id, record] of rows) if (!next.has(id)) record.row.remove();
    list.append(added);
    rows = next;
    revision = state.logRevision;
    save.disabled = clear.disabled = entries.length === 0;
    count.textContent = rows.size === entries.length ? `${rows.size} 条` : `${rows.size} / ${entries.length} 条`;
    empty.hidden = rows.size > 0;
    empty.textContent = !entries.length ? "暂无日志" : matching ? "仅有心跳记录，已隐藏" :
      query ? "没有匹配的日志" : "没有符合筛选条件的记录";
    if (following || !rows.size) scrollToLatest();
    else {
      if (framesChanged) restoreReadingPosition();
      updateJump();
    }
  }
  return renderLogs;
}
