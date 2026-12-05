import {homedir} from 'node:os';
import {clean} from './api.js';

export function contextLabel(context: number): string {
  if (!Number.isFinite(context) || context <= 0) return '';
  if (context % 1_048_576 === 0) return context / 1_048_576 + 'M';
  if (context % 1024 === 0) return context / 1024 + 'K';
  return String(context);
}

export function shortenPath(path: string, home: string = homedir()): string {
  const value = clean(path);
  const dir = home.replace(/\/+$/, '');
  if (!dir) return value;
  if (value === dir) return '~';
  if (value.startsWith(dir + '/')) return '~' + value.slice(dir.length);
  return value;
}
