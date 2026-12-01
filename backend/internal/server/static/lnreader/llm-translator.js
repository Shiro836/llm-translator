"use strict";
var __awaiter = (this && this.__awaiter) || function (thisArg, _arguments, P, generator) {
    function adopt(value) { return value instanceof P ? value : new P(function (resolve) { resolve(value); }); }
    return new (P || (P = Promise))(function (resolve, reject) {
        function fulfilled(value) { try { step(generator.next(value)); } catch (e) { reject(e); } }
        function rejected(value) { try { step(generator["throw"](value)); } catch (e) { reject(e); } }
        function step(result) { result.done ? resolve(result.value) : adopt(result.value).then(fulfilled, rejected); }
        step((generator = generator.apply(thisArg, _arguments || [])).next());
    });
};
var __generator = (this && this.__generator) || function (thisArg, body) {
    var _ = { label: 0, sent: function() { if (t[0] & 1) throw t[1]; return t[1]; }, trys: [], ops: [] }, f, y, t, g = Object.create((typeof Iterator === "function" ? Iterator : Object).prototype);
    return g.next = verb(0), g["throw"] = verb(1), g["return"] = verb(2), typeof Symbol === "function" && (g[Symbol.iterator] = function() { return this; }), g;
    function verb(n) { return function (v) { return step([n, v]); }; }
    function step(op) {
        if (f) throw new TypeError("Generator is already executing.");
        while (g && (g = 0, op[0] && (_ = 0)), _) try {
            if (f = 1, y && (t = op[0] & 2 ? y["return"] : op[0] ? y["throw"] || ((t = y["return"]) && t.call(y), 0) : y.next) && !(t = t.call(y, op[1])).done) return t;
            if (y = 0, t) op = [op[0] & 2, t.value];
            switch (op[0]) {
                case 0: case 1: t = op; break;
                case 4: _.label++; return { value: op[1], done: false };
                case 5: _.label++; y = op[1]; op = [0]; continue;
                case 7: op = _.ops.pop(); _.trys.pop(); continue;
                default:
                    if (!(t = _.trys, t = t.length > 0 && t[t.length - 1]) && (op[0] === 6 || op[0] === 2)) { _ = 0; continue; }
                    if (op[0] === 3 && (!t || (op[1] > t[0] && op[1] < t[3]))) { _.label = op[1]; break; }
                    if (op[0] === 6 && _.label < t[1]) { _.label = t[1]; t = op; break; }
                    if (t && _.label < t[2]) { _.label = t[2]; _.ops.push(op); break; }
                    if (t[2]) _.ops.pop();
                    _.trys.pop(); continue;
            }
            op = body.call(thisArg, _);
        } catch (e) { op = [6, e]; y = 0; } finally { f = t = 0; }
        if (op[0] & 5) throw op[1]; return { value: op[0] ? op[1] : void 0, done: true };
    }
};
Object.defineProperty(exports, "__esModule", { value: true });
var fetch_1 = require("@libs/fetch");
var novelStatus_1 = require("@libs/novelStatus");
/**
 * LNReader plugin for a self-hosted LLM Translator server.
 *
 * The server serves this file itself (GET /.dist/js/llm-translator.js) and
 * replaces the SITE placeholder below with its own base URL, so the plugin has
 * no settings to fill in and no auth: everything it reads is public GET data.
 */
/** Replaced by the server when it serves this file. */
var SITE_PLACEHOLDER = '__LLM_TRANSLATOR_SITE__';
var API = '/api/v1/lnreader';
var LLMTranslatorPlugin = /** @class */ (function () {
    function LLMTranslatorPlugin() {
        this.id = 'llm-translator';
        this.name = 'LLM Translator';
        this.icon = 'icon.png';
        this.version = '2.0.0';
        this.site = SITE_PLACEHOLDER;
    }
    /** GET {site}{path} as JSON; a non-2xx answer throws with the server's message. */
    LLMTranslatorPlugin.prototype.getJSON = function (path) {
        return __awaiter(this, void 0, void 0, function () {
            var response, body;
            return __generator(this, function (_a) {
                switch (_a.label) {
                    case 0: return [4 /*yield*/, (0, fetch_1.fetchApi)(this.site + path)];
                    case 1:
                        response = _a.sent();
                        return [4 /*yield*/, response.text()];
                    case 2:
                        body = _a.sent();
                        if (!response.ok) {
                            throw new Error(this.errorMessage(response.status, body));
                        }
                        return [2 /*return*/, JSON.parse(body)];
                }
            });
        });
    };
    LLMTranslatorPlugin.prototype.errorMessage = function (status, body) {
        var message = 'HTTP ' + status;
        try {
            var parsed = JSON.parse(body);
            if (parsed && parsed.error) {
                message = parsed.error;
            }
        }
        catch (e) {
            // Not a JSON error envelope — keep the status line and add the body,
            // so the failure is visible in LNReader instead of being swallowed.
            if (body) {
                message = message + ': ' + body.slice(0, 200);
            }
        }
        return 'LLM Translator: ' + message;
    };
    LLMTranslatorPlugin.prototype.listBooks = function (pageNo, searchTerm) {
        return __awaiter(this, void 0, void 0, function () {
            var path, data, novels, books, i, book;
            return __generator(this, function (_a) {
                switch (_a.label) {
                    case 0:
                        path = API + '/books?page=' + pageNo;
                        if (searchTerm) {
                            path = path + '&q=' + encodeURIComponent(searchTerm);
                        }
                        return [4 /*yield*/, this.getJSON(path)];
                    case 1:
                        data = _a.sent();
                        novels = [];
                        books = data.books || [];
                        for (i = 0; i < books.length; i++) {
                            book = books[i];
                            novels.push({
                                name: book.title,
                                path: API + '/books/' + book.id,
                                cover: book.cover_url,
                            });
                        }
                        return [2 /*return*/, novels];
                }
            });
        });
    };
    /**
     * The list is already ordered newest-first server side and the API takes no
     * sort parameter, so `showLatestNovels` changes nothing here.
     */
    LLMTranslatorPlugin.prototype.popularNovels = function (pageNo) {
        return __awaiter(this, void 0, void 0, function () {
            return __generator(this, function (_a) {
                return [2 /*return*/, this.listBooks(pageNo, '')];
            });
        });
    };
    LLMTranslatorPlugin.prototype.searchNovels = function (searchTerm, pageNo) {
        return __awaiter(this, void 0, void 0, function () {
            return __generator(this, function (_a) {
                return [2 /*return*/, this.listBooks(pageNo, searchTerm)];
            });
        });
    };
    LLMTranslatorPlugin.prototype.parseNovel = function (novelPath) {
        return __awaiter(this, void 0, void 0, function () {
            var book, chapters, list, i, chapter;
            return __generator(this, function (_a) {
                switch (_a.label) {
                    case 0: return [4 /*yield*/, this.getJSON(novelPath)];
                    case 1:
                        book = _a.sent();
                        chapters = [];
                        list = book.chapters || [];
                        for (i = 0; i < list.length; i++) {
                            chapter = list[i];
                            chapters.push({
                                name: chapter.title,
                                path: novelPath + '/chapters/' + chapter.ordinal,
                                releaseTime: chapter.translated_at,
                                chapterNumber: chapter.ordinal,
                            });
                        }
                        return [2 /*return*/, {
                                path: novelPath,
                                name: book.title,
                                cover: book.cover_url,
                                author: book.author,
                                summary: book.summary,
                                // The server tracks no per-book publication status.
                                status: novelStatus_1.NovelStatus.Unknown,
                                chapters: chapters,
                            }];
                }
            });
        });
    };
    LLMTranslatorPlugin.prototype.parseChapter = function (chapterPath) {
        return __awaiter(this, void 0, void 0, function () {
            var chapter, paragraphs, html, i;
            return __generator(this, function (_a) {
                switch (_a.label) {
                    case 0: return [4 /*yield*/, this.getJSON(chapterPath)];
                    case 1:
                        chapter = _a.sent();
                        paragraphs = chapter.paragraphs || [];
                        html = '';
                        for (i = 0; i < paragraphs.length; i++) {
                            html = html + '<p>' + this.escapeHtml(paragraphs[i]) + '</p>';
                        }
                        return [2 /*return*/, html];
                }
            });
        });
    };
    /** The API returns plain text; LNReader renders HTML. */
    LLMTranslatorPlugin.prototype.escapeHtml = function (text) {
        return text
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;');
    };
    /**
     * Web UI link. Both novel and chapter paths carry the book id, and the web
     * reader is keyed by chapter UUID (not ordinal), so a chapter resolves to
     * its book page.
     */
    LLMTranslatorPlugin.prototype.resolveUrl = function (path) {
        var match = path.match(/\/books\/([^/]+)/);
        if (!match) {
            return this.site;
        }
        return this.site + '/books/' + match[1];
    };
    return LLMTranslatorPlugin;
}());
exports.default = new LLMTranslatorPlugin();
