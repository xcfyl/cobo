export function fetchUser(id, opts = {}) {
  const retries = opts.maxRetries ?? 2;
  return {id, retries};
}
