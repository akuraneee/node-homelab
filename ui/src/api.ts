export const endpoint = (path: string) => '/api/v1/' + path;

export class APIError extends Error {
  constructor(public status: number, message: string) { super(message); }
}

export async function api<T>(path: string, options: { method?: string; body?: unknown; csrf?: string; signal?: AbortSignal } = {}): Promise<T> {
  const headers = new Headers({ Accept: 'application/json' });
  if (options.body !== undefined) headers.set('Content-Type', 'application/json');
  if (options.csrf) headers.set('X-CSRF-Token', options.csrf);
  const response = await fetch(endpoint(path), {
    credentials: 'same-origin', cache: 'no-store', method: options.method, signal: options.signal,
    headers, body: options.body !== undefined ? JSON.stringify(options.body) : undefined
  });
  let payload: T & { error?: string };
  try { payload = await response.json(); }
  catch { throw new APIError(response.status, 'The server returned an unexpected response.'); }
  if (!response.ok) {
    if (response.status === 401 && !path.startsWith('auth/')) window.dispatchEvent(new Event('node-session-expired'));
    throw new APIError(response.status, payload.error ?? 'The request failed.');
  }
  return payload;
}

export function message(error: unknown) { return error instanceof Error ? error.message : 'The request failed.'; }
