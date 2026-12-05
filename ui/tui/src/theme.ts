import chalk from 'chalk';
import stringWidth from 'string-width';

export const palette = {
  accent: '#6ea8fe',
  accentBright: '#93c5fd',
  brand: '#7dd3fc',
  brandMid: '#60a5fa',
  brandDeep: '#818cf8',
  thinking: '#a78bfa',
  thinkingText: '#9ca3af',
  thinkingRail: '#6d5cae',
  success: '#4ade80',
  danger: '#f87171',
  warning: '#fbbf24',
  code: '#67e8f9',
  codeBorder: '#4b5563',
  keyword: '#c084fc',
  string: '#86efac',
  number: '#fcd34d',
  comment: '#6b7280',
  muted: '#6b7280',
  secondary: '#9ca3af',
  rail: '#4b5563',
  divider: '#374151',
  userBg: '#1f2633',
  userFg: '#f3f4f6',
  diffAddFg: '#86efac',
  diffAddBg: '#13281d',
  diffDelFg: '#fca5a5',
  diffDelBg: '#2b161b',
  diffHunk: '#7dd3fc',
} as const;

export const paint = {
  accent: (text: string) => chalk.hex(palette.accent)(text),
  accentBold: (text: string) => chalk.hex(palette.accentBright).bold(text),
  brand: (text: string) => chalk.hex(palette.brand)(text),
  thinking: (text: string) => chalk.hex(palette.thinking)(text),
  thinkingText: (text: string) => chalk.hex(palette.thinkingText)(text),
  thinkingRail: (text: string) => chalk.hex(palette.thinkingRail)(text),
  success: (text: string) => chalk.hex(palette.success)(text),
  danger: (text: string) => chalk.hex(palette.danger)(text),
  warning: (text: string) => chalk.hex(palette.warning)(text),
  code: (text: string) => chalk.hex(palette.code)(text),
  codeBorder: (text: string) => chalk.hex(palette.codeBorder)(text),
  keyword: (text: string) => chalk.hex(palette.keyword)(text),
  string: (text: string) => chalk.hex(palette.string)(text),
  number: (text: string) => chalk.hex(palette.number)(text),
  comment: (text: string) => chalk.hex(palette.comment)(text),
  muted: (text: string) => chalk.hex(palette.muted)(text),
  secondary: (text: string) => chalk.hex(palette.secondary)(text),
  rail: (text: string) => chalk.hex(palette.rail)(text),
  divider: (text: string) => chalk.hex(palette.divider)(text),
  diffAdd: (text: string) => chalk.bgHex(palette.diffAddBg).hex(palette.diffAddFg)(text),
  diffDel: (text: string) => chalk.bgHex(palette.diffDelBg).hex(palette.diffDelFg)(text),
  diffHunk: (text: string) => chalk.hex(palette.diffHunk)(text),
  userLine: (text: string) => chalk.bgHex(palette.userBg).hex(palette.userFg)(text),
  userBar: (text: string) => chalk.hex(palette.accent)(text),
};

const spinnerFrames = ['⠋', '⠙', '⠹', '⠸', '⠼', '⠴', '⠦', '⠧', '⠇', '⠏'] as const;

export function spinnerFrame(tick: number): string {
  return spinnerFrames[Math.abs(tick) % spinnerFrames.length];
}

export function truncateWidth(text: string, maxWidth: number): string {
  if (maxWidth <= 0) return '';
  if (stringWidth(text) <= maxWidth) return text;
  if (maxWidth === 1) return '…';
  let out = '';
  let used = 0;
  for (const ch of text) {
    const w = stringWidth(ch);
    if (used + w + 1 > maxWidth) return out + '…';
    out += ch;
    used += w;
  }
  return out;
}
