import type { components, paths } from '../../../contracts/api';

export type Schema = components['schemas'];
type Method = 'get' | 'put' | 'post' | 'patch' | 'delete';
type Route<M extends Method> = {
  [P in keyof paths]: paths[P][M] extends undefined ? never : P
}[keyof paths];
type Operation<M extends Method, P extends Route<M>> = NonNullable<paths[P][M]>;
type Json<T> = T extends { content: { 'application/json': infer Data } } ? Data : void;
type Result<T> = T extends { responses: infer R } ? Json<R[keyof R & (200 | 201 | 202 | 204)]> : never;
type Input<T> = T extends { parameters: infer Params }
  ? Omit<Params, 'header' | 'cookie'> & (T extends { requestBody: infer B } ? { body: Json<B> }
    : T extends { requestBody?: infer B } ? { body?: Json<B> } : { body?: never })
  : never;

export class ApiError extends Error {
  constructor(readonly status: number, readonly detail?: Schema['Error']) {
    super(`HTTP ${status}`);
  }
}

export function createClient(csrfToken?: string, transport: typeof fetch = fetch) {
  function prepare(method: Method, route: string, input: {
    path?: Record<string, string>;
    query?: Record<string, string | number | boolean | undefined>;
    body?: unknown;
  }) {
    const path = route.replace(/\{(\w+)\}/g, (_, name) => encodeURIComponent(input.path![name]));
    const query = new URLSearchParams();
    for (const [name, value] of Object.entries(input.query ?? {})) {
      if (value !== undefined) query.set(name, String(value));
    }
    const url = '/api/v1' + path + (query.size ? '?' + query : '');
    const body = JSON.stringify(input.body);
    const headers = new Headers({ Accept: 'application/json' });
    if (body !== undefined) headers.set('Content-Type', 'application/json');
    if (method !== 'get') {
      headers.set('Idempotency-Key', crypto.randomUUID());
      if (route !== '/auth/telegram') {
        if (!csrfToken) throw new Error('Нет активной сессии');
        headers.set('X-CSRF-Token', csrfToken);
      }
    }

    // Each attempt uses the frozen URL, body and key, with a fresh timeout.
    return async (signal?: AbortSignal) => {
      const timeout = AbortSignal.timeout(10000);
      const response = await transport(url, {
        method: method.toUpperCase(), headers, body, credentials: 'same-origin', cache: 'no-store', redirect: 'error',
        signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
      });
      if (!response.ok) {
        throw new ApiError(response.status, await response.json().catch(() => undefined));
      }
      if (response.status !== 204) return response.json();
    };
  }

  return {
    get<P extends Route<'get'>>(route: P, input: Input<Operation<'get', P>>, signal?: AbortSignal):
      Promise<Result<Operation<'get', P>>> {
      return prepare('get', route, input)(signal);
    },
    command<M extends Exclude<Method, 'get'>, P extends Route<M>>(
      method: M, route: P, input: Input<Operation<M, P>>,
    ): (signal?: AbortSignal) => Promise<Result<Operation<M, P>>> {
      return prepare(method, route, input);
    },
  };
}

export type Client = ReturnType<typeof createClient>;
