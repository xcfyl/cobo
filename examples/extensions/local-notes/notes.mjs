import fs from 'node:fs';
import path from 'node:path';

const input = JSON.parse(fs.readFileSync(0, 'utf8'));
const ws = input.workspace || process.env.COBO_WORKSPACE || process.cwd();
const notesPath = '.cobo-data/notes.md';
const coboNotes = path.join(ws, notesPath);
const legacyNotes = path.join(ws, '.cobo', 'notes.md');

function collectMarkdownFiles(dir, out = []) {
  if (!fs.existsSync(dir)) return out;
  for (const entry of fs.readdirSync(dir, {withFileTypes: true})) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) collectMarkdownFiles(full, out);
    else if (entry.name.endsWith('.md')) out.push(full);
  }
  return out;
}

if (input.tool === 'append_note') {
  const title = String(input.args?.title ?? '').trim();
  const body = String(input.args?.body ?? '').trim();
  if (!title || !body) {
    console.log(JSON.stringify({error: 'title and body are required'}));
    process.exit(0);
  }
  fs.mkdirSync(path.dirname(coboNotes), {recursive: true});
  const stamp = new Date().toISOString().slice(0, 16).replace('T', ' ');
  fs.appendFileSync(coboNotes, `\n## ${stamp} · ${title}\n\n${body}\n`);
  console.log(JSON.stringify({text: `Appended note "${title}" to ${notesPath}`}));
} else {
  const query = String(input.args?.query ?? '').trim().toLowerCase();
  const files = [];
  if (fs.existsSync(coboNotes)) files.push(coboNotes);
  if (fs.existsSync(legacyNotes)) files.push(legacyNotes);
  collectMarkdownFiles(path.join(ws, 'notes'), files);
  const hits = [];
  for (const file of files) {
    const rel = path.relative(ws, file);
    const lines = fs.readFileSync(file, 'utf8').split('\n');
    lines.forEach((line, i) => {
      if (!query || line.toLowerCase().includes(query)) {
        hits.push(`${rel}:${i + 1}: ${line}`);
      }
    });
  }
  console.log(JSON.stringify({text: hits.length ? hits.slice(0, 50).join('\n') : 'No matching notes found.'}));
}
