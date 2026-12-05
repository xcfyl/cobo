import {basename} from 'node:path';

export type AtMatch = {
  start: number;
  end: number;
  query: string;
};

const imageExtensions = new Set(['.png', '.jpg', '.jpeg', '.webp', '.gif']);

export function isImagePath(filePath: string): boolean {
  const lower = filePath.trim().toLowerCase();
  for (const ext of imageExtensions) {
    if (lower.endsWith(ext)) return true;
  }
  return false;
}

export function activeAtQuery(text: string, position: number): AtMatch | undefined {
  const chars = Array.from(text);
  const end = Math.max(0, Math.min(chars.length, position));
  let start = end;
  while (start > 0 && !/\s/.test(chars[start - 1])) {
    start--;
  }
  if (start >= end || chars[start] !== '@') return undefined;
  // Require start of line or whitespace before '@' so emails like a@b.com are ignored.
  if (start > 0 && !/\s/.test(chars[start - 1])) return undefined;
  const query = chars.slice(start + 1, end).join('');
  if (query.includes('@')) return undefined;
  return {start, end, query};
}

export function applyAtCompletion(
  draft: {text: string; position: number},
  match: AtMatch,
  filePath: string,
): {text: string; position: number} {
  const chars = Array.from(draft.text);
  const needsSpace = match.end >= chars.length || !/\s/.test(chars[match.end]);
  const inserted = Array.from('@' + filePath + (needsSpace ? ' ' : ''));
  chars.splice(match.start, match.end - match.start, ...inserted);
  return {
    text: chars.join(''),
    position: match.start + inserted.length,
  };
}

function scoreFile(candidate: string, query: string): number | undefined {
  if (!query) return 0;
  const lower = candidate.toLowerCase();
  const base = basename(lower);
  if (base === query) return 1000;
  if (base.startsWith(query)) return 800 - candidate.length;
  if (base.includes(query)) return 600 - candidate.length;
  if (lower.includes(query)) return 400 - candidate.length;
  let qi = 0;
  for (let i = 0; i < lower.length && qi < query.length; i++) {
    if (lower[i] === query[qi]) qi++;
  }
  if (qi === query.length) return 200 - candidate.length;
  return undefined;
}

export function fuzzyMatchFiles(files: readonly string[], query: string, limit = 5): string[] {
  const q = query.trim().toLowerCase();
  const scored: Array<{file: string; score: number}> = [];
  for (const file of files) {
    const score = scoreFile(file, q);
    if (score !== undefined) scored.push({file, score});
  }
  scored.sort((a, b) => (b.score - a.score) || a.file.localeCompare(b.file));
  return scored.slice(0, limit).map(item => item.file);
}

export function extractImageAttachments(input: string): string[] {
  const found: string[] = [];
  const seen = new Set<string>();
  const regex = /(?:^|\s)@([^\s]+)/g;
  let m: RegExpExecArray | null;
  while ((m = regex.exec(input)) !== null) {
    const raw = m[1].replace(/[),.;:!?]+$/, '');
    if (raw && isImagePath(raw) && !seen.has(raw)) {
      seen.add(raw);
      found.push(raw);
      if (found.length >= 4) break;
    }
  }
  return found;
}
