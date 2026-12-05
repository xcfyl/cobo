import chalk from 'chalk';
import {Lexer, type Token, type Tokens} from 'marked';
import stringWidth from 'string-width';
import wrapAnsi from 'wrap-ansi';
import {clean} from './api.js';

export function wrapText(text: string, width: number): string[] {
  return wrapAnsi(text.replace(/\t/g, '    '), Math.max(1, width), {hard:true, trim:false}).split('\n');
}

function inline(tokens: Token[]): string {
  return tokens.map(token => {
    switch (token.type) {
      case 'strong': return chalk.bold(inline(token.tokens ?? []));
      case 'em': return chalk.italic(inline(token.tokens ?? []));
      case 'del': return chalk.strikethrough(inline(token.tokens ?? []));
      case 'codespan': return chalk.cyan(token.text);
      case 'link': return chalk.underline(inline(token.tokens ?? []));
      case 'image': return '[图片 ' + token.text + ']';
      case 'br': return '\n';
      case 'checkbox': return token.checked ? '[x] ' : '[ ] ';
      default: return 'tokens' in token && token.tokens?.length
        ? inline(token.tokens)
        : ('text' in token ? token.text : token.raw);
    }
  }).join('');
}

function withPrefix(prefix: string, lines: string[]): string[] {
  const pad = ' '.repeat(stringWidth(prefix));
  return lines.map((line,i) => (i === 0 ? prefix : pad) + line);
}

function table(token: Tokens.Table, width: number): string[] {
  const cells = [token.header, ...token.rows];
  const grid = cells.map(row => row.map(cell => inline(cell.tokens).replace(/\n/g,' ')));
  const columns = token.header.length;
  if (columns === 0) return [];
  const available = width - (columns - 1) * 3;
  if (available < columns * 5) {
    return grid.slice(1).flatMap((row,i) => [
      ...(i === 0 ? [] : ['']),
      ...row.flatMap((value,j) => wrapText(chalk.bold(grid[0][j]) + '  ' + value,width)),
    ]);
  }
  const natural = grid[0].map((_,col) => grid.reduce((max,row) => Math.max(max,stringWidth(row[col] ?? '')),1));
  const widths = natural.map(size => Math.min(size,5));
  let spare = available - widths.reduce((sum,n) => sum+n,0);
  while (spare > 0) {
    let grown = false;
    for (let col=0; col<columns && spare>0; col++) {
      if (widths[col] < natural[col]) {
        widths[col]++;
        spare--;
        grown = true;
      }
    }
    if (!grown) break;
  }
  const rows: string[] = [];
  for (const [index,row] of grid.entries()) {
    const wrapped = widths.map((size,col) => wrapText(row[col] ?? '',size));
    const height = Math.max(...wrapped.map(cell => cell.length));
    for (let i=0; i<height; i++) {
      const line = wrapped.map((cell,col) => {
        const text = cell[i] ?? '';
        const remaining = Math.max(0,widths[col] - stringWidth(text));
        const left = cells[index][col]?.align === 'right' ? remaining :
          cells[index][col]?.align === 'center' ? Math.floor(remaining/2) : 0;
        return ' '.repeat(left) + text + ' '.repeat(remaining-left);
      }).join(chalk.dim(' │ '));
      rows.push(index === 0 ? chalk.bold(line) : line);
    }
    if (index === 0) rows.push(chalk.dim(widths.map(size=>'─'.repeat(size)).join('─┼─')));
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
      case 'heading':
        rows.push(...wrapText(chalk.bold(inline(token.tokens ?? [])),width));
        break;
      case 'code': {
        const label = clean(token.lang || '代码').split(/\s/)[0] || '代码';
        rows.push(...wrapText(chalk.dim('┌ ' + label),width));
        rows.push(...wrapText(token.text,Math.max(1,width-2)).map(line=>chalk.dim('│ ') + line));
        break;
      }
      case 'table':
        rows.push(...table(token as Tokens.Table,width));
        break;
      case 'list':
        for (const [i,item] of (token as Tokens.List).items.entries()) {
          const prefix = token.ordered ? (Number(token.start)+i) + '. ' : '• ';
          rows.push(...withPrefix(prefix,blocks(item.tokens,Math.max(1,width-stringWidth(prefix)))));
        }
        break;
      case 'blockquote':
        rows.push(...blocks(token.tokens ?? [],Math.max(1,width-2)).map(line=>chalk.dim('│ ')+line));
        break;
      case 'hr':
        rows.push(chalk.dim('─'.repeat(width)));
        break;
      case 'def':
        break;
      default:
        rows.push(...wrapText(inline([token]),width));
    }
  }
  return rows;
}

export function renderMarkdown(text: string, width: number): string[] {
  return blocks(Lexer.lex(clean(text),{gfm:true}),width);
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
  return [
    ...renderMarkdown(safe.slice(0,stable),width),
    ...(safe.length > stable ? wrapText(safe.slice(stable),width) : []),
  ];
}
