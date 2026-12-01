# LNReader plugin — LLM Translator

An [LNReader](https://github.com/LNReader/lnreader) plugin that reads books
translated by this server on a phone. It is a *self-hosted* plugin: the server
hosts the plugin repository itself, so there is no GitHub dependency and
nothing to configure in the app.

## How it fits together

| Piece | Where |
| --- | --- |
| Plugin source (TypeScript) | `src/llm-translator.ts` |
| Built artifact (committed, embedded in the server binary) | `../backend/internal/server/static/lnreader/llm-translator.js` |
| Icon (96×96 PNG, committed) | `../backend/internal/server/static/lnreader/icon.png` |
| Repository index | served at `GET /.dist/plugins.min.json` |
| Plugin file | served at `GET /.dist/js/llm-translator.js` |
| Icon | served at `GET /.dist/icon.png` |
| JSON API the plugin reads | `GET /api/v1/lnreader/…` (`backend/internal/server/api_lnreader.go`) |

The plugin source carries `site = '__LLM_TRANSLATOR_SITE__'`. The Go handler
replaces that placeholder with the base URL of the request it is answering
(`X-Forwarded-Proto`/`X-Forwarded-Host` when behind a proxy), so the copy the
phone downloads always points back at the host the user typed. That is why the
plugin has **no settings**: no server URL, no auth token — every endpoint it
reads is anonymous GET data, exactly like the web reader.

## Install it on the phone

1. Open the app's home page and press **LNReader Plugin** — it copies
   `https://<your-server>/.dist/plugins.min.json`.
2. In LNReader: **Settings → Plugins → Add repository**, paste, confirm.
3. The plugin shows up under **Русский** as *LLM Translator*.

## Build

```sh
./build.sh          # npm ci && npx tsc && copy the artifact into the server
```

`build.sh` writes `dist/llm-translator.js` and copies it to
`../backend/internal/server/static/lnreader/llm-translator.js`. **Commit that
copy** — the server embeds `static/*` at compile time, so a rebuilt plugin only
ships once the artifact is committed and the Go binary is rebuilt.

Regenerating the icon (rarely needed, deterministic):

```sh
cd icon && go run .
```

## Constraints that shape the source

LNReader evaluates a plugin file as

```js
Function('require', 'module', 'const exports = module.exports = {}; <code>; return exports.default')
```

with a `require` that only resolves the modules the app injects (`cheerio`,
`htmlparser2`, `dayjs`, `urlencode`, `@libs/fetch`, `@libs/storage`,
`@libs/novelStatus`, `@libs/defaultCover`, `@libs/filterInputs`, `@libs/aes`,
`@libs/utils`, `@libs/isAbsoluteUrl`). So the artifact must be **plain
CommonJS ES5** with bare `require("@libs/…")` calls and a `exports.default`
instance — no bundler, no import rewriting. `tsconfig.json` is set up for
exactly that (`target: ES5`, `module: CommonJS`, `@libs/*` mapped to the
ambient declarations in `types/libs/` so the imports type-check but the emitted
`require` string is untouched).

`types/plugin.d.ts` and `types/libs/*.d.ts` are trimmed copies of the
declarations from [LNReader/lnreader-plugins](https://github.com/LNReader/lnreader-plugins)
(MIT) — only what this plugin uses.

## What the plugin does

- `popularNovels(page)` / `searchNovels(term, page)` → `GET /api/v1/lnreader/books?page=N[&q=…]`
  (20 per page, newest first; the API takes no sort parameter, so
  `showLatestNovels` changes nothing).
- `parseNovel(path)` → `GET {path}` where the novel path *is* the API path
  `/api/v1/lnreader/books/{id}`; chapters get
  `path = /api/v1/lnreader/books/{id}/chapters/{ordinal}` and
  `chapterNumber = ordinal`.
- `parseChapter(path)` → `GET {path}` → `{title, paragraphs[]}`, wrapped as
  HTML-escaped `<p>` blocks. The API returns the same plain text the web reader
  shows (glossary markup dropped, no chunk ever dropped). A chapter that is not
  translated is a 404 and the plugin **throws** with the server's message —
  there is no original-text fallback.
- `resolveUrl(path)` → the web UI book page `{site}/books/{id}` for both novels
  and chapters: the web reader is keyed by chapter UUID, not by ordinal, so
  there is no per-ordinal URL to link to.
