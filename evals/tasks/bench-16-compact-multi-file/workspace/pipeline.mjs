export function computeTotal(items) {
  const sum = items.reduce((a, b) => a + b, 0);
  return Math.floor(sum * 100) / 100;
}
