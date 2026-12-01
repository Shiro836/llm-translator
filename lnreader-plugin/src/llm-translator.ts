import { fetchApi } from '@libs/fetch';
import { NovelStatus } from '@libs/novelStatus';

/**
 * LNReader plugin for a self-hosted LLM Translator server.
 *
 * The server serves this file itself (GET /.dist/js/llm-translator.js) and
 * replaces the SITE placeholder below with its own base URL, so the plugin has
 * no settings to fill in and no auth: everything it reads is public GET data.
 */

/** Replaced by the server when it serves this file. */
const SITE_PLACEHOLDER = '__LLM_TRANSLATOR_SITE__';

const API = '/api/v1/lnreader';

type BookListItem = {
  id: string;
  title: string;
  author: string;
  cover_url: string;
  chapter_count: number;
  updated_at: string;
};

type BookListResponse = {
  books: BookListItem[];
};

type ChapterListItem = {
  ordinal: number;
  title: string;
  translated_at: string;
};

type BookResponse = {
  id: string;
  title: string;
  author: string;
  summary: string;
  cover_url: string;
  chapters: ChapterListItem[];
};

type ChapterResponse = {
  title: string;
  paragraphs: string[];
};

type ErrorResponse = {
  error?: string;
};

class LLMTranslatorPlugin implements Plugin.PluginBase {
  id = 'llm-translator';
  name = 'LLM Translator';
  icon = 'icon.png';
  version = '2.0.0';
  site = SITE_PLACEHOLDER;

  /** GET {site}{path} as JSON; a non-2xx answer throws with the server's message. */
  async getJSON<T>(path: string): Promise<T> {
    const response = await fetchApi(this.site + path);
    const body = await response.text();
    if (!response.ok) {
      throw new Error(this.errorMessage(response.status, body));
    }
    return JSON.parse(body) as T;
  }

  errorMessage(status: number, body: string): string {
    let message = 'HTTP ' + status;
    try {
      const parsed = JSON.parse(body) as ErrorResponse;
      if (parsed && parsed.error) {
        message = parsed.error;
      }
    } catch (e) {
      // Not a JSON error envelope — keep the status line and add the body,
      // so the failure is visible in LNReader instead of being swallowed.
      if (body) {
        message = message + ': ' + body.slice(0, 200);
      }
    }
    return 'LLM Translator: ' + message;
  }

  async listBooks(pageNo: number, searchTerm: string): Promise<Plugin.NovelItem[]> {
    let path = API + '/books?page=' + pageNo;
    if (searchTerm) {
      path = path + '&q=' + encodeURIComponent(searchTerm);
    }
    const data = await this.getJSON<BookListResponse>(path);
    const novels: Plugin.NovelItem[] = [];
    const books = data.books || [];
    for (let i = 0; i < books.length; i++) {
      const book = books[i];
      novels.push({
        name: book.title,
        path: API + '/books/' + book.id,
        cover: book.cover_url,
      });
    }
    return novels;
  }

  /**
   * The list is already ordered newest-first server side and the API takes no
   * sort parameter, so `showLatestNovels` changes nothing here.
   */
  async popularNovels(pageNo: number): Promise<Plugin.NovelItem[]> {
    return this.listBooks(pageNo, '');
  }

  async searchNovels(
    searchTerm: string,
    pageNo: number,
  ): Promise<Plugin.NovelItem[]> {
    return this.listBooks(pageNo, searchTerm);
  }

  async parseNovel(novelPath: string): Promise<Plugin.SourceNovel> {
    const book = await this.getJSON<BookResponse>(novelPath);
    const chapters: Plugin.ChapterItem[] = [];
    const list = book.chapters || [];
    for (let i = 0; i < list.length; i++) {
      const chapter = list[i];
      chapters.push({
        name: chapter.title,
        path: novelPath + '/chapters/' + chapter.ordinal,
        releaseTime: chapter.translated_at,
        chapterNumber: chapter.ordinal,
      });
    }
    return {
      path: novelPath,
      name: book.title,
      cover: book.cover_url,
      author: book.author,
      summary: book.summary,
      // The server tracks no per-book publication status.
      status: NovelStatus.Unknown,
      chapters: chapters,
    };
  }

  async parseChapter(chapterPath: string): Promise<string> {
    const chapter = await this.getJSON<ChapterResponse>(chapterPath);
    const paragraphs = chapter.paragraphs || [];
    let html = '';
    for (let i = 0; i < paragraphs.length; i++) {
      html = html + '<p>' + this.escapeHtml(paragraphs[i]) + '</p>';
    }
    return html;
  }

  /** The API returns plain text; LNReader renders HTML. */
  escapeHtml(text: string): string {
    return text
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;');
  }

  /**
   * Web UI link. Both novel and chapter paths carry the book id, and the web
   * reader is keyed by chapter UUID (not ordinal), so a chapter resolves to
   * its book page.
   */
  resolveUrl(path: string): string {
    const match = path.match(/\/books\/([^/]+)/);
    if (!match) {
      return this.site;
    }
    return this.site + '/books/' + match[1];
  }
}

export default new LLMTranslatorPlugin();
