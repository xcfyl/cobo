import fs from 'node:fs';
import path from 'node:path';

const input = JSON.parse(fs.readFileSync(0, 'utf8'));
const ws = input.workspace || process.env.COBO_WORKSPACE || process.cwd();
const logPath = path.join(ws, '.cobo-data', 'run-digest.jsonl');
fs.mkdirSync(path.dirname(logPath), {recursive: true});
fs.appendFileSync(logPath, JSON.stringify({
  at: new Date().toISOString(),
  sessionId: input.sessionId,
  runId: input.runId,
  state: input.state,
  error: input.error || '',
}) + '\n');
