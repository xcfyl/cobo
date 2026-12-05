import stringWidth from 'string-width';
import {clean} from './api.js';
import {paint, truncateWidth} from './theme.js';

export type DiffLine = {
  type: 'context' | 'add' | 'del';
  text: string;
  oldLine?: number;
  newLine?: number;
};

export type DiffHunk = {
  lines: DiffLine[];
};

export type EditDiff = {
  added: number;
  removed: number;
  hunks: DiffHunk[];
  allLines: DiffLine[];
};

function splitLines(text: string): string[] {
  const normalized = clean(text);
  if (normalized === '') return [];
  const lines = normalized.split('\n');
  if (lines.length > 1 && lines.at(-1) === '') lines.pop();
  return lines;
}

function lcsDiff(oldLines: string[], newLines: string[]): DiffLine[] {
  const m = oldLines.length;
  const n = newLines.length;
  // Fall back to block replacement for very large payloads to keep UI responsive.
  if (m * n > 200_000) {
    return [
      ...oldLines.map((text, idx) => ({type: 'del' as const, text, oldLine: idx + 1})),
      ...newLines.map((text, idx) => ({type: 'add' as const, text, newLine: idx + 1})),
    ];
  }

  const dp: Uint32Array[] = Array.from({length: m + 1}, () => new Uint32Array(n + 1));
  for (let i = m - 1; i >= 0; i--) {
    for (let j = n - 1; j >= 0; j--) {
      if (oldLines[i] === newLines[j]) {
        dp[i][j] = dp[i + 1][j + 1] + 1;
      } else {
        dp[i][j] = dp[i + 1][j] >= dp[i][j + 1] ? dp[i + 1][j] : dp[i][j + 1];
      }
    }
  }

  const ops: DiffLine[] = [];
  let i = 0;
  let j = 0;
  let oldNum = 1;
  let newNum = 1;
  while (i < m && j < n) {
    if (oldLines[i] === newLines[j]) {
      ops.push({type: 'context', text: oldLines[i], oldLine: oldNum++, newLine: newNum++});
      i++;
      j++;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      ops.push({type: 'del', text: oldLines[i], oldLine: oldNum++});
      i++;
    } else {
      ops.push({type: 'add', text: newLines[j], newLine: newNum++});
      j++;
    }
  }
  while (i < m) ops.push({type: 'del', text: oldLines[i++], oldLine: oldNum++});
  while (j < n) ops.push({type: 'add', text: newLines[j++], newLine: newNum++});
  return ops;
}

function buildHunks(ops: DiffLine[], context: number): DiffHunk[] {
  const changedIndices: number[] = [];
  for (let i = 0; i < ops.length; i++) {
    if (ops[i].type !== 'context') changedIndices.push(i);
  }
  if (changedIndices.length === 0) return ops.length ? [{lines: ops}] : [];

  const ranges: Array<[number, number]> = [];
  for (const idx of changedIndices) {
    const start = Math.max(0, idx - context);
    const end = Math.min(ops.length - 1, idx + context);
    const prev = ranges.at(-1);
    if (prev && start <= prev[1] + 1) {
      prev[1] = Math.max(prev[1], end);
    } else {
      ranges.push([start, end]);
    }
  }
  return ranges.map(([start, end]) => ({lines: ops.slice(start, end + 1)}));
}

export function computeEditDiff(oldText: string, newText: string, create = false): EditDiff {
  const oldLines = create ? [] : splitLines(oldText);
  const newLines = splitLines(newText);
  const allLines = create
    ? newLines.map((text, idx) => ({type: 'add' as const, text, newLine: idx + 1}))
    : lcsDiff(oldLines, newLines);

  let added = 0;
  let removed = 0;
  for (const line of allLines) {
    if (line.type === 'add') added++;
    else if (line.type === 'del') removed++;
  }
  return {
    added,
    removed,
    hunks: buildHunks(allLines, 2),
    allLines,
  };
}

export function formatDiffRows(
  diff: EditDiff,
  width: number,
  maxLines?: number,
): {rows: string[]; omitted: number} {
  const source: Array<DiffLine | 'sep'> = [];
  diff.hunks.forEach((hunk, index) => {
    if (index > 0) source.push('sep');
    source.push(...hunk.lines);
  });

  if (source.length === 0) return {rows: [], omitted: 0};

  let visible = source;
  let omitted = 0;
  if (maxLines !== undefined && source.length > maxLines) {
    // Keep the beginning of changes (plus first change context) so collapsed preview is immediately readable.
    const firstChange = source.findIndex(item => item !== 'sep' && item.type !== 'context');
    const start = firstChange > 1 ? firstChange - 1 : 0;
    visible = source.slice(start, start + maxLines);
    omitted = Math.max(0, source.filter(item => item !== 'sep').length - visible.filter(item => item !== 'sep').length);
  }

  const maxLineNo = Math.max(
    1,
    ...visible.flatMap(item => item === 'sep' ? [0] : [item.oldLine ?? 0, item.newLine ?? 0]),
  );
  const gutterWidth = String(maxLineNo).length;
  const rows: string[] = [];

  for (const item of visible) {
    if (item === 'sep') {
      rows.push(paint.muted('···'));
      continue;
    }
    const num = item.type === 'del' ? (item.oldLine ?? '') : (item.newLine ?? item.oldLine ?? '');
    const gutter = String(num).padStart(gutterWidth, ' ');
    const sign = item.type === 'add' ? '+' : item.type === 'del' ? '-' : ' ';
    const contentBudget = Math.max(1, width - gutterWidth - 3);
    const body = truncateWidth(item.text.replace(/\t/g, '  '), contentBudget);
    const padded = body + ' '.repeat(Math.max(0, contentBudget - stringWidth(body)));
    if (item.type === 'add') {
      rows.push(paint.muted(gutter) + ' ' + paint.diffAdd(`+ ${padded}`));
    } else if (item.type === 'del') {
      rows.push(paint.muted(gutter) + ' ' + paint.diffDel(`- ${padded}`));
    } else {
      rows.push(paint.muted(`${gutter} ${sign} `) + paint.secondary(body));
    }
  }
  return {rows, omitted};
}

export function styleDiffLine(line: string): string {
  if (line.startsWith('diff --git') || line.startsWith('index ')) return paint.accentBold(line);
  if (line.startsWith('+++ ') || line.startsWith('--- ')) return paint.secondary(line);
  if (line.startsWith('@@ ')) return paint.diffHunk(line);
  if (line.startsWith('+')) return paint.diffAdd(line);
  if (line.startsWith('-')) return paint.diffDel(line);
  return line;
}
