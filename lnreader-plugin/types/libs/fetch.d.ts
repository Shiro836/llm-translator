/**
 * Ambient declaration for the `@libs/fetch` module LNReader injects into a
 * plugin at load time (see LNReader `src/plugins/pluginManager.ts`).
 * Trimmed from LNReader/lnreader-plugins `src/lib/fetch.ts` (MIT,
 * Copyright (c) 2021 Rajarshee Chatterjee).
 */
declare module '@libs/fetch' {
  export type FetchInit = {
    headers?: Record<string, string | undefined>;
    method?: string;
    body?: string;
    [x: string]: string | Record<string, string | undefined> | undefined;
  };

  /** fetch() with LNReader's default headers and an Android user agent. */
  export function fetchApi(url: string, init?: FetchInit): Promise<Response>;
  /** fetchApi(...).text() */
  export function fetchText(url: string, init?: FetchInit): Promise<string>;
}
