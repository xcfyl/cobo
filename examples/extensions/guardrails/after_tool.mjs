import fs from 'node:fs';
import path from 'node:path';

const input = JSON.parse(fs.readFileSync(0, 'utf8'));
const ws = input.workspace || process.env.COBO_WORKSPACE || process.cwd();
const auditPath = path.join(ws, '.cobo-data', 'tool-audit.jsonl');
fs.mkdirSync(path.dirname(auditPath), {recursive: true});
fs.appendFileSync(auditPath, JSON.stringify({
  at: new Date().toISOString(),
  sessionId: input.sessionId,
  runId: input.runId,
  callId: input.callId,
  tool: input.tool,
  status: input.status,
}) + '\n');
