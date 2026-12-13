// Snapshots must use the last committed search, even while an IME or timer is active.
export function bindLogSearch(input, logCount, commit) {
  let composing = false;
  let timer;
  function schedule() {
    clearTimeout(timer);
    const term = (input.value ?? "").trim().toLowerCase();
    if (term && logCount() > 250) {
      timer = setTimeout(() => commit(term), 120);
    } else {
      commit(term);
    }
  }
  input.addEventListener("compositionstart", () => {
    composing = true;
    clearTimeout(timer);
  });
  input.addEventListener("compositionend", () => {
    composing = false;
    // Chromium may dispatch the final input with isComposing still true.
    schedule();
  });
  input.addEventListener("input", (event) => {
    if (composing || event.isComposing) return;
    schedule();
  });
  input.addEventListener("keydown", (event) => {
    if (event.key !== "Escape" || composing || event.isComposing || !input.value) return;
    input.value = "";
    schedule();
  });
}

// Rows have variable heights. Find the first visible record before changing them.
export function logPosition(scroll, list) {
  if (!scroll.clientHeight) return;
  const top = scroll.getBoundingClientRect().top;
  const items = list.children;
  let low = 0;
  let high = items.length;
  while (low < high) {
    const mid = Math.floor((low + high) / 2);
    // A subpixel strip of the previous row can remain after scrollTop rounding.
    if (items[mid].getBoundingClientRect().bottom <= top + 1) low = mid + 1;
    else high = mid;
  }
  const row = items[low];
  if (row) return { id: Number(row.dataset.id), offset: Math.max(0, top - row.getBoundingClientRect().top) };
}

export function restoreLogPosition(scroll, rows, position) {
  if (!position || !scroll.clientHeight) return;
  // Hiding frames may remove a hex-only match, or shrink an expanded row.
  let record = rows.get(position.id);
  if (!record) {
    for (const [id, candidate] of rows) {
      record = candidate;
      if (id > position.id) break;
    }
  }
  if (!record) return;
  const rect = record.row.getBoundingClientRect();
  const offset = rows.has(position.id) && position.offset < rect.height - 1 ? position.offset : 0;
  const y = scroll.scrollTop + rect.top - scroll.getBoundingClientRect().top;
  scroll.scrollTop = offset ? y + offset : Math.ceil(y);
}
