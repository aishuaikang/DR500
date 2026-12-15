export const MAX_COMB_SPAN_MHZ = 40;

// 按实际边带外沿计算占用；只有多点受总跨度限制。
export function combSpan(ranges, pointCount = ranges.length) {
  if (!ranges.length) return null;
  const low = Math.min(...ranges.map((r) => r.low));
  const high = Math.max(...ranges.map((r) => r.high));
  const width = high - low;
  return { low, high, width, exceeded: pointCount > 1 && width > MAX_COMB_SPAN_MHZ };
}

// 两个区间仅相接时交集长度为 0。比较未排序的全部行，含同一次提交中的不同信号源。
export function combOverlaps(ranges) {
  const overlaps = [];
  for (const [i, a] of ranges.entries()) {
    for (const b of ranges.slice(i + 1)) {
      const low = Math.max(a.low, b.low);
      const high = Math.min(a.high, b.high);
      if (low < high) overlaps.push({ a, b, low, high });
    }
  }
  return overlaps;
}

// 保持原有频率顺序。先从右向左给后面的行预留空间，再按最小间距向右调整。
// 各行只限制中心频点；另一组频段在本段以外，只作为固定边界。
function fitInOrder(rows, movable, others, { lowMHz, highMHz }, span = {}) {
  const ordered = [...rows].sort((a, b) => a.center - b.center);
  const latest = new Map();
  let right = Math.min(span.high ?? Infinity, ...others.filter((r) => r.center > highMHz).map((r) => r.low));
  for (const row of [...ordered].reverse()) {
    const limit = Math.min(highMHz, Math.floor(right - row.width));
    const center = movable.has(row) ? limit : row.center;
    if (center > limit || center < lowMHz) return null;
    latest.set(row, center);
    right = center - row.width;
  }

  let left = Math.max(span.low ?? -Infinity, ...others.filter((r) => r.center < lowMHz).map((r) => r.high));
  const result = new Map();
  for (const row of ordered) {
    const start = Math.max(lowMHz, Math.ceil(left + row.width));
    const center = Math.min(latest.get(row), Math.max(start, row.center));
    if (center < start) return null;
    if (center !== row.center) result.set(row.index, center);
    left = center + row.width;
  }
  return result;
}

// 两侧都有固定行且中间放不下时，允许冲突行移到其他空隙，表单行号不变。
function fitInGaps(rows, movable, others, { lowMHz, highMHz }) {
  const fixed = [...others, ...rows.filter((row) => !movable.has(row))];
  const result = new Map();
  for (const row of rows) {
    if (!movable.has(row)) continue;
    const positions = [row.center, lowMHz, highMHz];
    for (const r of fixed) {
      positions.push(Math.floor(r.low - row.width), Math.ceil(r.high + row.width));
    }
    positions.sort((a, b) => Math.abs(a - row.center) - Math.abs(b - row.center) || b - a);
    const center = positions.find((x) => x >= lowMHz && x <= highMHz &&
      fixed.every((r) => x + row.width <= r.low || x - row.width >= r.high));
    if (center === undefined) return null;
    fixed.push({ low: center - row.width, high: center + row.width });
    if (center !== row.center) result.set(row.index, center);
  }
  return result;
}

export function spaceCombRanges(rows, limits, others = []) {
  // 只按调整前的区间确定一次冲突行，避免调整过程中继续推走无关行。
  const overlaps = combOverlaps([...rows, ...others]);
  const movable = new Set(overlaps.flatMap(({ a, b }) => [a, b]));
  if (!rows.some((row) => movable.has(row))) return new Map();
  let plan = fitInOrder(rows, movable, others, limits);
  if (!plan) return fitInGaps(rows, movable, others, limits) ?? new Map();

  // 最多五行。按表单顺序尝试保留冲突行的原值，已经保留的行不再挪动。
  for (const row of rows) {
    if (!movable.delete(row)) continue;
    if (!plan.has(row.index)) continue;
    const pinned = fitInOrder(rows, movable, others, limits);
    if (pinned) plan = pinned;
    else movable.add(row);
  }
  return plan;
}

// 仅用于主动整理。以现有边带为左右边界试排，优先少改行，再比较移动距离。
function fitCombSpan(group, others) {
  const rows = group.ranges;
  const movable = new Set(rows);
  const starts = new Set(rows.flatMap((r) => [r.low, r.high - MAX_COMB_SPAN_MHZ]));
  let best = null;
  let bestDistance = Infinity;
  for (const low of starts) {
    const plan = fitInOrder(rows, movable, others, group, { low, high: low + MAX_COMB_SPAN_MHZ });
    if (!plan) continue;
    const distance = rows.reduce((sum, r) => sum + Math.abs((plan.get(r.index) ?? r.center) - r.center), 0);
    if (!best || plan.size < best.size || (plan.size === best.size && distance < bestDistance)) {
      best = plan;
      bestDistance = distance;
    }
  }
  return best;
}

function movedRanges(rows, moves) {
  return rows.map((row) => {
    const center = moves.get(row.index);
    if (center === undefined) return row;
    return { ...row, center, low: center - row.width, high: center + row.width };
  });
}

// 先在副本上逐组整理，后处理的组要避开已经调整过的频点。
// 所有组一起通过检查后才交给表单写入，保留原始行和带宽。
export function planCombCleanup(groups, { allowCompression = true } = {}) {
  const changes = [];
  const arranged = [];
  for (const [index, group] of groups.entries()) {
    const remaining = groups.slice(index + 1).flatMap((other) => other.ranges);
    const others = [...arranged, ...remaining];
    let moves = spaceCombRanges(group.ranges, group, others);
    let placed = movedRanges(group.ranges, moves);
    if (combSpan(placed)?.exceeded) {
      if (!allowCompression) return null;
      moves = fitCombSpan(group, others);
      if (!moves) return null;
      placed = movedRanges(group.ranges, moves);
    }
    for (const row of group.ranges) {
      if (moves.has(row.index)) changes.push({ row, center: moves.get(row.index) });
    }
    arranged.push(...placed);
  }
  return combOverlaps(arranged).length ? null : changes;
}
