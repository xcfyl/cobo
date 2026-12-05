export function findUser(userId) {
  // Vulnerable: raw SQL string interpolation
  return "SELECT id, email FROM users WHERE id = '" + userId + "'";
}
