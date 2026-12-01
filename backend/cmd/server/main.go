package main

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/forsen/llm_translator/cfg"
	"github.com/forsen/llm_translator/internal/auth"
	"github.com/forsen/llm_translator/internal/embedder"
	"github.com/forsen/llm_translator/internal/events"
	"github.com/forsen/llm_translator/internal/fetcher"
	"github.com/forsen/llm_translator/internal/jobs"
	"github.com/forsen/llm_translator/internal/metrics"
	"github.com/forsen/llm_translator/internal/pagecache"
	"github.com/forsen/llm_translator/internal/queue"
	"github.com/forsen/llm_translator/internal/rbac"
	"github.com/forsen/llm_translator/internal/server"
	"github.com/forsen/llm_translator/internal/service"
	"github.com/forsen/llm_translator/internal/storage"
	"github.com/forsen/llm_translator/internal/transfetcher"
	"github.com/forsen/llm_translator/internal/translator"
	"github.com/forsen/llm_translator/pkg/browser"
	"github.com/forsen/llm_translator/pkg/s3client"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	var cfgPath string
	flag.StringVar(&cfgPath, "config", "cfg/cfg.yaml", "config file path")
	flag.Parse()

	c, err := cfg.Load(cfgPath)
	if err != nil {
		slog.Error("failed to load config", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := storage.New(ctx, &c.Database)
	if err != nil {
		slog.Error("failed to connect to database", "error", err)
		os.Exit(1)
	}
	defer db.Close()
	slog.Info("connected to database")

	// S3
	s3, err := s3client.New(ctx, &s3client.Config{
		Endpoint:        c.S3.Endpoint,
		AccessKeyID:     c.S3.AccessKeyID,
		SecretAccessKey: c.S3.SecretAccessKey,
		UseSSL:          c.S3.UseSSL,
	})
	if err != nil {
		slog.Error("failed to connect to s3", "error", err)
		os.Exit(1)
	}
	slog.Info("connected to s3")

	// Event bus
	bus := events.NewBus()
	defer bus.Close()

	// Repos
	originalRepo := storage.NewOriginalRepo(db)
	originalChapterRepo := storage.NewOriginalChapterRepo(db)
	translatedBookRepo := storage.NewTranslatedBookRepo(db)
	translatedChapterRepo := storage.NewTranslatedChapterRepo(db)
	endpointRepo := storage.NewEndpointRepo(db)
	jobRepo := storage.NewJobRepo(db)
	batchRepo := storage.NewBatchRepo(db)
	userRepo := storage.NewUserRepo(db)
	permRepo := storage.NewPermissionRepo(db)
	glossaryRepo := storage.NewGlossaryRepo(db)
	translationLogRepo := storage.NewTranslationLogRepo(db)

	// Embedder (optional — graceful nil if ONNX unavailable)
	var embedFn embedder.EmbedFunc
	if emb, err := embedder.New(); err != nil {
		slog.Warn("embedder unavailable, semantic search disabled", "error", err)
	} else {
		defer emb.Close()
		embedFn = emb.Embed
		slog.Info("embedder loaded")
	}

	// RBAC
	ac := rbac.NewChecker(permRepo, 5*time.Minute)

	// Page cache (B-54): one Postgres-backed cache shared by the source sites
	// and the translation sites, so a preview and an import of the same book do
	// not re-download the same pages. TTLs are per page kind (pagecache).
	pages := pagecache.New(storage.NewPageCacheRepo(db), logger)

	// Fetcher registry
	registry := fetcher.NewRegistry()
	registry.Register(fetcher.WithCache(fetcher.NewQuanben(), pages))
	registry.Register(fetcher.WithCache(fetcher.NewShuhaige(), pages))
	// ixdzs8 answers chapter pages with a JS challenge over plain HTTP; the
	// fetcher renders them in a headless Chromium (pkg/browser, lazily
	// launched on first use, /usr/bin/chromium on the box). Registered
	// 2026-08-18 as the source for books shuhaige serves with lag/502s.
	headless := browser.New()
	defer headless.Close()
	registry.Register(fetcher.WithCache(fetcher.NewIxdzs8(headless), pages))

	// Translation-site registry (§3.9: already translated books, per-user cookies)
	transSites := transfetcher.NewRegistry()
	transSites.Register(transfetcher.WithCache(transfetcher.NewIfreedom(), pages))

	// Services
	originalsSvc := service.NewOriginalService(originalRepo)
	originalChaptersSvc := service.NewOriginalChapterService(originalChapterRepo)
	sitesSvc := service.NewSiteService(registry)
	translatedBooksSvc := service.NewTranslatedBookService(db, translatedBookRepo, originalRepo, glossaryRepo, ac)
	translatedChaptersSvc := service.NewTranslatedChapterService(db, translatedChapterRepo)
	endpointsSvc := service.NewEndpointService(endpointRepo)
	jobsSvc := service.NewJobService(db, jobRepo, batchRepo)
	usersSvc := service.NewUserService(db, service.NewCachedUserRepo(userRepo, ac), s3)

	// Handlers (API)
	originalHandler := server.NewOriginalHandler(originalsSvc, logger)
	originalChapterHandler := server.NewOriginalChapterHandler(originalChaptersSvc, logger)
	siteHandler := server.NewSiteHandler(sitesSvc, logger)
	translatedBookHandler := server.NewTranslatedBookHandler(translatedBooksSvc, logger)
	translatedChapterHandler := server.NewTranslatedChapterHandler(translatedChaptersSvc, logger)
	endpointHandler := server.NewEndpointHandler(endpointsSvc, logger)
	jobHandler := server.NewJobHandler(jobsSvc, logger)
	lnreaderHandler := server.NewLNReaderHandler(translatedBooksSvc, translatedChaptersSvc, glossaryRepo, logger)

	// Auth
	authHandler := auth.NewHandler(&c.Auth, usersSvc, logger)

	// Renderer + Pages
	render, err := server.NewRenderer()
	if err != nil {
		slog.Error("failed to init renderer", "error", err)
		os.Exit(1)
	}
	render.SetUserInjector(server.NewUserInjector(usersSvc, ac, authHandler.EnabledProviders()))
	pageHandler := server.NewPageHandler(
		render,
		originalsSvc,
		translatedBooksSvc,
		translatedChaptersSvc,
		originalChaptersSvc,
		sitesSvc,
		endpointsSvc,
		glossaryRepo,
		jobRepo,
		embedFn,
		jobsSvc,
		usersSvc,
		ac,
		permRepo,
		s3,
		bus,
		logger,
	)

	// §3.9: the translation-site cookies come from cfg.yaml (sites.cookies),
	// keyed by site ID — there is no per-user cookie storage.
	pageHandler.UseSiteImport(server.SiteImportDeps{
		Sites:   transSites,
		Cookies: c.Sites.Cookies,
	})

	metrics.Register(prometheus.DefaultRegisterer)

	r := chi.NewRouter()
	r.Use(middleware.Compress(5))
	r.Use(metrics.Middleware)
	r.Use(authHandler.Middleware)
	r.Use(server.ETagMiddleware)

	// Static files
	r.Handle("/static/*", http.StripPrefix("/static/", server.StaticHandler()))

	// S3 uploads proxy
	r.Get("/uploads/*", func(w http.ResponseWriter, r *http.Request) {
		// Path: /uploads/{bucket}/{key...}
		path := strings.TrimPrefix(r.URL.Path, "/uploads/")
		slash := strings.IndexByte(path, '/')
		if slash < 0 {
			http.NotFound(w, r)
			return
		}
		bucket := path[:slash]
		key := path[slash+1:]

		obj, err := s3.GetObject(r.Context(), bucket, key)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer obj.Body.Close()

		etag := `"` + obj.ETag + `"`

		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}

		w.Header().Set("Content-Type", obj.ContentType)
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "public, no-cache")
		io.Copy(w, obj.Body)
	})

	// Health + metrics
	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	r.Handle("/metrics", promhttp.Handler())

	// SSE
	sseHandler := server.NewSSEHandler(bus, logger)
	r.Get("/sse", sseHandler.ServeHTTP)

	// Auth routes — callback BEFORE wildcard so it matches first
	r.Get("/auth/callback", authHandler.Callback)
	r.Get("/auth/{provider}", func(w http.ResponseWriter, r *http.Request) {
		authHandler.Login(w, r, chi.URLParam(r, "provider"))
	})
	r.Post("/auth/logout", authHandler.Logout)

	// Pages
	pageHandler.Routes(r)

	// API
	r.Route("/api/originals", func(r chi.Router) {
		r.Get("/", originalHandler.List)
		r.Get("/{id}", originalHandler.Get)

		// Chapters: reads public, writes need write:original
		r.Route("/{originalID}/chapters", func(r chi.Router) {
			r.Get("/", originalChapterHandler.List)
			r.Get("/{chapterID}", originalChapterHandler.Get)
			r.Get("/ordinal/{ordinal}", originalChapterHandler.GetByOrdinal)
			r.Group(func(r chi.Router) {
				r.Use(ac.Require(rbac.ActionWrite, rbac.ResOriginal))
				r.Post("/", originalChapterHandler.Create)
			})
		})

		r.Group(func(r chi.Router) {
			r.Use(ac.Require(rbac.ActionWrite, rbac.ResOriginal))
			r.Post("/", originalHandler.Create)
		})
		r.Group(func(r chi.Router) {
			r.Use(ac.Require(rbac.ActionDelete, rbac.ResOriginal))
			r.Delete("/{id}", originalHandler.Delete)
		})
	})

	r.Route("/api/books", func(r chi.Router) {
		r.Get("/", translatedBookHandler.List)
		r.Get("/{id}", translatedBookHandler.Get)

		// Chapters: reads public, writes need write:translated_book
		r.Route("/{bookID}/chapters", func(r chi.Router) {
			r.Get("/", translatedChapterHandler.List)
			r.Get("/{chapterID}", translatedChapterHandler.Get)
			r.Get("/ordinal/{ordinal}", translatedChapterHandler.GetByOrdinal)
			r.Group(func(r chi.Router) {
				r.Use(ac.Require(rbac.ActionWrite, rbac.ResTranslatedBook))
				r.Post("/", translatedChapterHandler.Create)
			})
			r.Group(func(r chi.Router) {
				r.Use(ac.Require(rbac.ActionDelete, rbac.ResTranslatedBook))
				r.Delete("/{chapterID}", translatedChapterHandler.Delete)
			})
		})

		r.Group(func(r chi.Router) {
			r.Use(ac.Require(rbac.ActionWrite, rbac.ResTranslatedBook))
			r.Post("/", translatedBookHandler.Create)
			r.Patch("/{id}", translatedBookHandler.Update)
		})
		r.Group(func(r chi.Router) {
			r.Use(ac.Require(rbac.ActionDelete, rbac.ResTranslatedBook))
			r.Delete("/{id}", translatedBookHandler.Delete)
		})
	})

	r.Route("/api/sites", siteHandler.Routes)

	// LNReader (§3.20): read-only JSON API + the self-hosted plugin
	// repository the app installs from. Anonymous, like the web reader.
	r.Route("/api/v1/lnreader", lnreaderHandler.Routes)
	r.Route("/.dist", lnreaderHandler.DistRoutes)

	r.Route("/api/endpoints", func(r chi.Router) {
		r.Use(ac.Require(rbac.ActionManage, rbac.ResEndpoint))
		endpointHandler.Routes(r)
	})

	r.Route("/api/batches", func(r chi.Router) {
		r.Get("/", jobHandler.ListBatches)
		r.Get("/{batchID}", jobHandler.GetBatch)
		r.Get("/{batchID}/jobs", jobHandler.ListJobs)
		r.Get("/jobs/{jobID}", jobHandler.GetJob)

		r.Group(func(r chi.Router) {
			r.Use(ac.Require(rbac.ActionManage, rbac.ResJob))
			r.Post("/{batchID}/cancel", jobHandler.CancelBatch)
			r.Post("/{batchID}/retry", jobHandler.RetryBatch)
			r.Post("/jobs/{jobID}/cancel", jobHandler.CancelJob)
		})
	})

	// Worker pool
	pool := queue.NewPool(jobRepo, bus, queue.Config{
		Workers:            c.Workers.Count,
		PollInterval:       time.Duration(c.Workers.PollIntervalMs) * time.Millisecond,
		CancelPollInterval: time.Duration(c.Workers.CancelPollMs) * time.Millisecond,
		ReapInterval:       time.Duration(c.Workers.ReapIntervalSec) * time.Second,
	})
	pool.Handle("fetch_chapter", jobs.FetchChapterHandler(registry, originalChaptersSvc, bus))
	pool.Handle("download_cover", jobs.DownloadCoverHandler(s3, originalsSvc, bus))
	// §3.17: one bulk download fills the page cache for a whole group of
	// chapters, and the import_chapter jobs chained behind it read from there.
	pool.Handle("fetch_batch", jobs.FetchBatchHandler(jobs.FetchBatchDeps{
		Sites:   transSites,
		Cookies: c.Sites.Cookies,
	}))
	pool.Handle("import_chapter", jobs.ImportChapterHandler(jobs.ImportChapterDeps{
		Sites:     transSites,
		Cookies:   c.Sites.Cookies,
		Chapters:  translatedChaptersSvc,
		Quality:   translatedChapterRepo,
		Originals: originalChapterRepo,
		Books:     translatedBookRepo,
		Endpoints: endpointRepo,
		NewLLM:    translator.DefaultLLMFactory,
		// B-56: the import re-points its check_quality sibling at the chapter
		// it actually stored (the aligner may move it).
		Dependents: jobRepo,
		Bus:        bus,
	}))
	// §3.14: the post-translation quality check, chained behind every job that
	// publishes a chapter.
	pool.Handle("check_quality", jobs.CheckQualityHandler(jobs.CheckQualityDeps{
		Translations: translatedChapterRepo,
		Originals:    originalChapterRepo,
		Books:        translatedBookRepo,
		Sources:      originalRepo,
		Endpoints:    endpointRepo,
		NewLLM:       translator.DefaultLLMFactory,
		Bus:          bus,
	}))
	translatorDeps := translator.Deps{
		Endpoints:          endpointRepo,
		Books:              translatedBookRepo,
		Originals:          originalRepo,
		Chapters:           originalChapterRepo,
		TranslatedChapters: translatedChapterRepo,
		Glossaries:         glossaryRepo,
		Logs:               translationLogRepo,
		Embed:              embedFn,
		Bus:                bus,
		NewLLM:             translator.DefaultLLMFactory,
		NewMT:              translator.DefaultMTFactory,
		// §3.15: the chapter and the glossary drafts it references commit together.
		Tx: func(ctx context.Context, fn func(context.Context) error) error {
			return storage.Tx(ctx, db, fn)
		},
	}
	pool.Handle("translate_chapter", translator.TranslateChapterHandler(translatorDeps))
	pool.Handle("populate_glossary", translator.PopulateGlossaryHandler(translatorDeps))
	pool.Handle("refactor_chapter", translator.RefactorChapterHandler(translatorDeps))
	go pool.Run(ctx)

	srv := &http.Server{
		Addr:        c.Addr(),
		Handler:     r,
		BaseContext: func(_ net.Listener) context.Context { return ctx },
	}

	go func() {
		slog.Info("starting server", "addr", c.Addr())
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	slog.Info("shutting down")
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("shutdown error", "error", err)
	}
}
