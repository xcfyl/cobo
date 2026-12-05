import {verifyToken} from './auth.mjs';
import {findUser} from './db.mjs';

export function handleRequest(req) {
  if (!verifyToken(req.token, process.env.API_TOKEN)) return {status: 401};
  return {status: 200, query: findUser(req.userId)};
}
