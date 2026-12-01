/**
 * The LNReader plugin interface, trimmed from LNReader/lnreader-plugins
 * `src/types/plugin.ts` (MIT, Copyright (c) 2021 Rajarshee Chatterjee) —
 * only the parts this plugin implements are kept. Filters, pages and
 * htmlparser2 helpers are omitted on purpose.
 */
declare namespace Plugin {
  export type ChapterItem = {
    name: string;
    path: string;
    /** "YYYY-MM-DD" or an ISO string. */
    releaseTime?: string | null;
    chapterNumber?: number;
  };

  export type NovelItem = {
    name: string;
    path: string;
    cover?: string;
  };

  export type SourceNovel = {
    /** Comma separated genre list -> "action,fantasy,romance" */
    genres?: string;
    summary?: string;
    author?: string;
    artist?: string;
    status?: string;
    chapters?: ChapterItem[];
  } & NovelItem;

  export type PopularNovelsOptions = {
    showLatestNovels?: boolean;
    filters: undefined;
  };

  export type PluginBase = {
    id: string;
    name: string;
    /** Relative path of the icon inside the repository's static dir. */
    icon: string;
    site: string;
    version: string;
    popularNovels(
      pageNo: number,
      options: PopularNovelsOptions,
    ): Promise<NovelItem[]>;
    parseNovel(novelPath: string): Promise<SourceNovel>;
    parseChapter(chapterPath: string): Promise<string>;
    searchNovels(searchTerm: string, pageNo: number): Promise<NovelItem[]>;
    resolveUrl?(path: string, isNovel?: boolean): string;
  };
}
