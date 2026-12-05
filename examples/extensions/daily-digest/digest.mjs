import {execFileSync} from 'node:child_process';
import fs from 'node:fs';

const input = JSON.parse(fs.readFileSync(0, 'utf8'));
const ws = input.workspace || process.env.COBO_WORKSPACE || process.cwd();
const since = String(input.args?.since || '24 hours ago').trim();

function git(args) {
  try {
    return execFileSync('git', args, {cwd: ws, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe']}).trim();
  } catch {
    return '';
  }
}

const log = git(['log', `--since=${since}`, '--oneline', '-n', '30']);
const status = git(['status', '--short']);
const out = [
  `# Git Digest (since: ${since})`,
  '',
  '## Recent Commits',
  log || '(no commits in range)',
  '',
  '## Working Tree',
  status || '(clean)',
].join('\n');
console.log(JSON.stringify({text: out}));
