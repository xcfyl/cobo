export async function batchRun(tasks) {
  const out = [];
  await Promise.all(tasks.map(async fn => {
    try {
      out.push({ok: true, value: await fn()});
    } catch {
      out.push({ok: false});
    }
  }));
  return out;
}
