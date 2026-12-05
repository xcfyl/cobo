import fs from 'node:fs';
import path from 'node:path';

const input = JSON.parse(fs.readFileSync(0, 'utf8'));
const tool = String(input.tool || '');
const args = input.args || {};

function touchesSecretPath(p) {
  const base = path.basename(String(p || '')).toLowerCase();
  return base === '.env' || base.startsWith('.env.') || base.includes('secret') || base.endsWith('.pem');
}

if (tool === 'edit_file' && touchesSecretPath(args.path)) {
  console.log(JSON.stringify({verdict: 'deny', reason: `Guardrails blocked editing sensitive file: ${args.path}`}));
  process.exit(0);
}
if (tool === 'apply_patch' && Array.isArray(args.files)) {
  for (const f of args.files) {
    if (touchesSecretPath(f?.path)) {
      console.log(JSON.stringify({verdict: 'deny', reason: `Guardrails blocked patching sensitive file: ${f.path}`}));
      process.exit(0);
    }
  }
}
if (tool === 'run_command' && args.program === 'rm' && Array.isArray(args.args) && args.args.some(a => String(a).includes('rf'))) {
  console.log(JSON.stringify({verdict: 'ask', reason: 'Guardrails requires confirmation before running rm -rf.'}));
  process.exit(0);
}
console.log(JSON.stringify({verdict: 'allow'}));
