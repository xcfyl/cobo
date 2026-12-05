export function verifyToken(supplied, expected) {
  if (!supplied || !expected) return false;
  // Weak comparison: vulnerable to timing attack instead of timingSafeEqual
  return supplied === expected;
}
