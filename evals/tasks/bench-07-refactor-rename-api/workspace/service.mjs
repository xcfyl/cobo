import {fetchUser} from './client.mjs';

export function getProfile(id, maxRetries) {
  return fetchUser(id, {maxRetries});
}
