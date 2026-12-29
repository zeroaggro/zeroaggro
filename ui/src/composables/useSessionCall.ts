import { ApiError } from '../api/errors';
import { useApiContext } from './useApi';

/**
 * Runs an account request (ctx.auth) the way the read client runs reads: a 401 means the session
 * ended meanwhile, so it is reported to the session, which drops to sign-in. The generation is
 * taken before the request, so an old request cannot end a newer session. The error is rethrown.
 */
export function useSessionCall() {
  const ctx = useApiContext();
  return async function sessionCall<T>(request: () => Promise<T>): Promise<T> {
    const generation = ctx.session?.generation();
    try {
      return await request();
    } catch (err) {
      if (ctx.session && generation !== undefined && err instanceof ApiError && err.status === 401) {
        ctx.session.unauthorized(generation);
      }
      throw err;
    }
  };
}
