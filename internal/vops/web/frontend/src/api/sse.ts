import { getCSRFToken } from './client';

export interface SSEMessage {
  event?: string;
  data: string;
}

export function openSSEStream(
  url: string,
  method: 'GET' | 'POST' = 'POST',
  onMessage: (msg: SSEMessage) => void,
  onDone?: () => void,
  onError?: (err: Error) => void,
  body?: unknown,
): () => void {
  const controller = new AbortController();

  const fetchOpts: RequestInit = {
    method,
    credentials: 'include',
    headers: {
      'Accept': 'text/event-stream',
      ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}),
      ...(method !== 'GET' ? { 'X-CSRF-Token': getCSRFToken() } : {}),
    },
    signal: controller.signal,
    ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
  };

  fetch(url, fetchOpts).then(async (res) => {
    if (!res.ok || !res.body) {
      onError?.(new Error(`SSE ${res.status}`));
      return;
    }
    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    let event: Partial<SSEMessage> = {};
    const dispatch = () => {
      if (event.data !== undefined) {
        onMessage(event as SSEMessage);
        event = {};
      }
    };
    const processLine = (line: string) => {
      if (line.startsWith('event:')) event.event = line.slice(6).trim();
      else if (line.startsWith('data:')) {
        // Per SSE spec a single leading space after 'data:' is stripped, and
        // multiple data lines are joined with '\n'. Preserve the rest verbatim.
        const chunk = line.slice(5).replace(/^ /, '');
        event.data = event.data === undefined ? chunk : event.data + '\n' + chunk;
      } else if (line === '') {
        dispatch();
      }
    };
    for (;;) {
      const { done, value } = await reader.read();
      if (value) buffer += decoder.decode(value, { stream: !done });
      const lines = buffer.split('\n');
      buffer = lines.pop() ?? '';
      for (const line of lines) processLine(line);
      if (done) {
        // Flush a final unterminated line/event before signalling completion.
        if (buffer !== '') { processLine(buffer); buffer = ''; }
        dispatch();
        onDone?.();
        break;
      }
    }
  }).catch((err: unknown) => {
    if (err instanceof DOMException && err.name === 'AbortError') return;
    onError?.(err instanceof Error ? err : new Error(String(err)));
  });

  return () => controller.abort();
}
