export function parseCsvLine(line) {
  return line.split(',').map(s => s.replace(/^"|"$/g, ''));
}
