import {readFileSync} from 'node:fs';

function packageVersion(): string {
  try {
    const data = JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8')) as {version?: unknown};
    return typeof data.version === 'string' && data.version ? data.version : '0.1.0';
  } catch {
    return '0.1.0';
  }
}

export const VERSION = packageVersion();
