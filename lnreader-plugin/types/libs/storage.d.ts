/**
 * Ambient declaration for `@libs/storage` — the per-plugin key/value store
 * backing `pluginSettings`. Trimmed from LNReader/lnreader-plugins
 * `src/lib/storage.ts` (MIT, Copyright (c) 2021 Rajarshee Chatterjee).
 *
 * The LLM Translator plugin has no settings (the server injects its own base
 * URL when it serves the plugin file), so nothing imports this today; it is
 * kept so a future setting compiles without hunting the upstream repo again.
 */
declare module '@libs/storage' {
  export type StorageLike = {
    get(key: string): unknown;
    set(key: string, value: unknown, expires?: number): void;
    delete(key: string): void;
    clearAll(): void;
  };

  export const storage: StorageLike;
  export const localStorage: StorageLike;
  export const sessionStorage: StorageLike;
}
