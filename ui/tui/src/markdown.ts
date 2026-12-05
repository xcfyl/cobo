import chalk from 'chalk';
import {Lexer, type Token, type Tokens} from 'marked';
import stringWidth from 'string-width';
import wrapAnsi from 'wrap-ansi';
import {clean} from './api.js';
import {styleDiffLine} from './diff.js';
import {paint} from './theme.js';

export function wrapText(text: string, width: number): string[] {
  return wrapAnsi(text.replace(/\t/g, '    '), Math.max(1, width), {hard:true, trim:false}).split('\n');
}

const codeKeywords = new Set([
  'as', 'async', 'await', 'break', 'case', 'catch', 'chan', 'class', 'const', 'continue',
  'def', 'default', 'defer', 'elif', 'else', 'enum', 'export', 'extends', 'false', 'finally',
  'fn', 'for', 'from', 'func', 'function', 'go', 'if', 'impl', 'import', 'in', 'interface',
  'let', 'match', 'new', 'nil', 'null', 'package', 'pass', 'pub', 'raise', 'return',
  'select', 'struct', 'switch', 'throw', 'trait', 'true', 'try', 'type', 'typeof',
  'undefined', 'var', 'void', 'while', 'with', 'yield',
]);

const tokenPattern = /("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`(?:\\.|[^`\\])*`|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g;

export function highlightCodeLine(line: string, lang: string): string {
  const lower = lang.toLowerCase();
  if (lower === 'diff' || lower === 'patch') return styleDiffLine(line);

  const hashComment = lower === 'sh' || lower === 'bash' || lower === 'zsh' || lower === 'shell' ||
    lower === 'py' || lower === 'python' || lower === 'yaml' || lower === 'yml' || lower === 'toml';
  const slashComment = lower !== 'py' && lower !== 'python' && lower !== 'yaml' && lower !== 'yml';

  let commentAt = -1;
  let quote: string | undefined;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (quote) {
      if (ch === '\\') {
        i++;
      } else if (ch === quote) {
        quote = undefined;
      }
      continue;
    }
    if (ch === '"' || ch === "'" || ch === '`') {
      quote = ch;
      continue;
    }
    if (slashComment && ch === '/' && line[i + 1] === '/') {
      commentAt = i;
      break;
    }
    if (hashComment && ch === '#') {
      commentAt = i;
      break;
    }
  }

  const head = commentAt >= 0 ? line.slice(0, commentAt) : line;
  const tail = commentAt >= 0 ? paint.comment(line.slice(commentAt)) : '';
  const coloredHead = head.replace(tokenPattern, match => {
    if (match.startsWith('"') || match.startsWith("'") || match.startsWith('`')) {
      return paint.string(match);
    }
    if (/^\d/.test(match)) return paint.number(match);
    if (codeKeywords.has(match)) return paint.keyword(match);
    return match;
  });
  return coloredHead + tail;
}

function inline(tokens: Token[]): string {
  return tokens.map(token => {
    switch (token.type) {
      case 'strong': return chalk.bold(inline(token.tokens ?? []));
      case 'em': return chalk.italic(inline(token.tokens ?? []));
      case 'del': return chalk.strikethrough(inline(token.tokens ?? []));
      case 'codespan': return paint.code(token.text);
      case 'link': {
        const label = inline(token.tokens ?? []);
        const href = 'href' in token && typeof token.href === 'string' ? clean(token.href) : '';
        if (href && !label.includes(href) && !href.startsWith('#')) {
          return paint.accent(chalk.underline(label)) + paint.muted(` (${href})`);
        }
        return paint.accent(chalk.underline(label));
      }
      case 'image': return paint.muted('[图片 ' + token.text + ']');
      case 'br': return '\n';
      case 'checkbox': return token.checked ? paint.success('☑ ') : paint.muted('☐ ');
      default: return 'tokens' in token && token.tokens?.length
        ? inline(token.tokens)
        : ('text' in token ? token.text : token.raw);
    }
  }).join('');
}

function withPrefix(prefix: string, lines: string[]): string[] {
  const pad = ' '.repeat(stringWidth(prefix));
  return lines.map((line, i) => (i === 0 ? prefix : pad) + line);
}

function table(token: Tokens.Table, width: number): string[] {
  const cells = [token.header, ...token.rows];
  const grid = cells.map(row => row.map(cell => inline(cell.tokens).replace(/\n/g, ' ')));
  const columns = token.header.length;
  if (columns === 0) return [];
  const available = width - (columns - 1) * 3;
  if (available < columns * 5) {
    return grid.slice(1).flatMap((row, i) => [
      ...(i === 0 ? [] : ['']),
      ...row.flatMap((value, j) => wrapText(paint.accentBold(grid[0][j]) + '  ' + value, width)),
    ]);
  }
  const natural = grid[0].map((_, col) => grid.reduce((max, row) => Math.max(max, stringWidth(row[col] ?? '')), 1));
  const widths = natural.map(size => Math.min(size, Math.max(4, Math.floor(available / columns))));
  let spare = available - widths.reduce((sum, n) => sum + n, 0);
  while (spare > 0) {
    let grown = false;
    for (let col = 0; col < columns && spare > 0; col++) {
      if (widths[col] < natural[col]) {
        widths[col]++;
        spare--;
        grown = true;
      }
    }
    if (!grown) break;
  }
  const rows: string[] = [];
  for (const [index, row] of grid.entries()) {
    const wrapped = widths.map((size, col) => wrapText(row[col] ?? '', size));
    const height = Math.max(...wrapped.map(cell => cell.length));
    for (let i = 0; i < height; i++) {
      const line = wrapped.map((cell, col) => {
        const text = cell[i] ?? '';
        const remaining = Math.max(0, widths[col] - stringWidth(text));
        const left = cells[index][col]?.align === 'right' ? remaining :
          cells[index][col]?.align === 'center' ? Math.floor(remaining / 2) : 0;
        const cellText = ' '.repeat(left) + text + ' '.repeat(remaining - left);
        return index === 0 ? paint.accentBold(cellText) : cellText;
      }).join(paint.codeBorder(' │ '));
      rows.push(line);
    }
    if (index === 0) rows.push(paint.codeBorder(widths.map(size => '─'.repeat(size)).join('─┼─')));
  }
  return rows;
}

function renderCodeBlock(langRaw: string, text: string, width: number, closed: boolean): string[] {
  const label = clean(langRaw || '代码').split(/\s/)[0] || '代码';
  const bodyLines = text.split('\n').flatMap(rawLine => {
    const highlighted = highlightCodeLine(rawLine, label);
    return wrapText(highlighted, Math.max(1, width - 2));
  });
  const maxBodyWidth = bodyLines.reduce((max, line) => Math.max(max, stringWidth(line)), stringWidth(label) + 4);
  const frameWidth = Math.min(width, Math.max(Math.min(width, 20), maxBodyWidth + 2));
  const topDash = Math.max(0, frameWidth - stringWidth(label) - 4);
  const header = topDash > 0
    ? paint.codeBorder('┌─ ') + paint.code(label) + paint.codeBorder(' ' + '─'.repeat(topDash))
    : paint.codeBorder('┌ ') + paint.code(label);
  const rows = [
    ...wrapText(header, width),
    ...bodyLines.map(line => paint.codeBorder('│ ') + line),
  ];
  if (closed) {
    rows.push(paint.codeBorder('└' + '─'.repeat(Math.max(1, frameWidth - 1))));
  }
  return rows;
}

function blocks(tokens: Token[], width: number): string[] {
  const rows: string[] = [];
  for (const token of tokens) {
    switch (token.type) {
      case 'space':
        if (rows.length && rows.at(-1) !== '') rows.push('');
        break;
      case 'heading': {
        if (rows.length && rows.at(-1) !== '') rows.push('');
        const depth = 'depth' in token && typeof token.depth === 'number' ? token.depth : 2;
        const content = inline(token.tokens ?? []);
        if (depth === 1) {
          const wrapped = wrapText(paint.accentBold(content), width);
          rows.push(...wrapped);
          const ruleLen = Math.min(width, Math.max(6, ...wrapped.map(line => stringWidth(line))));
          rows.push(paint.divider('━'.repeat(ruleLen)));
        } else if (depth === 2) {
          rows.push(...wrapText(paint.accentBold(content), width));
        } else {
          rows.push(...wrapText(paint.brand(chalk.bold(content)), width));
        }
        break;
      }
      case 'code': {
        rows.push(...renderCodeBlock(token.lang || '', token.text, width, true));
        break;
      }
      case 'table':
        rows.push(...table(token as Tokens.Table, width));
        break;
      case 'list':
        for (const [i, item] of (token as Tokens.List).items.entries()) {
          const bullet = token.ordered ? (Number(token.start) + i) + '. ' : '• ';
          const prefix = paint.accent(bullet);
          rows.push(...withPrefix(prefix, blocks(item.tokens, Math.max(1, width - stringWidth(bullet)))));
        }
        break;
      case 'blockquote':
        rows.push(...blocks(token.tokens ?? [], Math.max(1, width - 2)).map(line => paint.rail('┃ ') + paint.secondary(line)));
        break;
      case 'hr':
        rows.push(paint.divider('─'.repeat(width)));
        break;
      case 'def':
        break;
      default:
        rows.push(...wrapText(inline([token]), width));
    }
  }
  return rows;
}

export function renderMarkdown(text: string, width: number): string[] {
  return blocks(Lexer.lex(clean(text), {gfm: true}), width);
}

// Only commit Markdown at a complete paragraph or fence boundary. Reflow and
// syntax interpretation of the last, unfinished block can wait for more text.
export function stableMarkdownBoundary(text: string): number {
  let end = 0;
  let stable = 0;
  let fence: string | undefined;
  for (const match of text.matchAll(/[^\n]*\n/g)) {
    const line = match[0];
    end += line.length;
    const marker = /^ {0,3}(\x60{3,}|~{3,})/.exec(line)?.[1];
    if (fence) {
      if (marker && marker[0] === fence[0] && marker.length >= fence.length && line.trim() === marker) {
        fence = undefined;
        stable = end;
      }
      continue;
    }
    if (marker) fence = marker;
    else if (!line.trim()) stable = end;
  }
  return stable;
}

export function renderStreamingMarkdown(text: string, width: number): string[] {
  const safe = clean(text);
  const stable = stableMarkdownBoundary(safe);
  const committed = renderMarkdown(safe.slice(0, stable), width);
  const tail = safe.slice(stable);
  if (!tail) return committed;

  const openFence = /^ {0,3}(`{3,}|~{3,})([^\n]*)\n([\s\S]*)$/.exec(tail);
  if (openFence) {
    return [...committed, ...renderCodeBlock(openFence[2], openFence[3], width, false)];
  }
  return [...committed, ...wrapText(tail, width)];
}
