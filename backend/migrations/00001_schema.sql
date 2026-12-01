-- +goose Up

CREATE EXTENSION IF NOT EXISTS vector;

----------------------------------------------------------------------
-- Users
----------------------------------------------------------------------
----------------------------------------------------------------------
-- Groups & Permissions
----------------------------------------------------------------------
CREATE TABLE groups (
    id         UUID PRIMARY KEY DEFAULT uuidv7(),
    name       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id                UUID PRIMARY KEY DEFAULT uuidv7(),
    username          TEXT NOT NULL,
    avatar_url        TEXT,
    personal_group_id UUID NOT NULL REFERENCES groups(id),
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX idx_users_username_lower ON users(lower(trim(username)));

----------------------------------------------------------------------
-- Auth Identities (multiple providers per user)
----------------------------------------------------------------------
CREATE TABLE user_identities (
    id               UUID PRIMARY KEY DEFAULT uuidv7(),
    user_id          UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    provider         TEXT NOT NULL,
    provider_user_id TEXT NOT NULL,
    email            TEXT,
    display_name     TEXT,
    password_hash    TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(provider, provider_user_id)
);
CREATE INDEX idx_user_identities_user ON user_identities(user_id);

CREATE TABLE group_members (
    group_id UUID NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
    user_id  UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    PRIMARY KEY (group_id, user_id)
);
CREATE INDEX idx_group_members_user ON group_members(user_id);

CREATE TABLE group_permissions (
    id            UUID PRIMARY KEY DEFAULT uuidv7(),
    group_id      UUID NOT NULL REFERENCES groups(id) ON DELETE CASCADE,
    action        TEXT NOT NULL,
    resource_type TEXT NOT NULL,
    resource_id   UUID,
    UNIQUE(group_id, action, resource_type, resource_id)
);
-- Separate unique index for global permissions (resource_id IS NULL)
-- because NULL != NULL in regular UNIQUE constraints
CREATE UNIQUE INDEX uq_group_permissions_global
    ON group_permissions(group_id, action, resource_type)
    WHERE resource_id IS NULL;
CREATE INDEX idx_group_permissions_resource ON group_permissions(resource_type, resource_id)
    WHERE resource_id IS NOT NULL;
CREATE INDEX idx_group_permissions_group ON group_permissions(group_id);

-- System groups (permissions seeded later)
INSERT INTO groups (id, name) VALUES
    ('00000000-0000-0000-0000-000000000001', 'admins'),
    ('00000000-0000-0000-0000-000000000002', 'moderators'),
    ('00000000-0000-0000-0000-000000000003', 'translators');

----------------------------------------------------------------------
-- LLM Endpoints
----------------------------------------------------------------------
CREATE TABLE llm_endpoints (
    id                  UUID PRIMARY KEY DEFAULT uuidv7(),
    name                TEXT NOT NULL UNIQUE,
    base_url            TEXT NOT NULL,
    api_key_encrypted   TEXT NOT NULL,
    api_type            TEXT NOT NULL DEFAULT 'openai',
    model_name          TEXT NOT NULL,
    max_context_tokens  INT,
    -- Per-call output limit sent as max_tokens (PLANS §3.7). Required: the
    -- agent loop has no default and refuses to run without it.
    max_output_tokens   INT NOT NULL CHECK (max_output_tokens > 0),
    max_concurrent      INT NOT NULL DEFAULT 2,
    options             JSONB NOT NULL DEFAULT '{}',
    created_by          UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

----------------------------------------------------------------------
-- Originals (was: books)
----------------------------------------------------------------------
CREATE TABLE originals (
    id              UUID PRIMARY KEY DEFAULT uuidv7(),
    title           TEXT NOT NULL,
    original_title  TEXT,
    author          TEXT,
    description     TEXT,
    cover_url       TEXT,
    source_lang     TEXT NOT NULL,
    source_url      TEXT,
    genres          TEXT[] NOT NULL DEFAULT '{}',
    status          TEXT NOT NULL DEFAULT 'ongoing'
                    CHECK (status IN ('ongoing', 'completed', 'hiatus')),
    total_chapters  INT,
    last_fetched_at TIMESTAMPTZ,
    created_by      UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

----------------------------------------------------------------------
-- Original Chapters (raw source text)
----------------------------------------------------------------------
CREATE TABLE original_chapters (
    id          UUID PRIMARY KEY DEFAULT uuidv7(),
    original_id UUID NOT NULL REFERENCES originals(id) ON DELETE CASCADE,
    ordinal     INT NOT NULL CHECK (ordinal >= 1),
    title       TEXT,
    raw_text    TEXT NOT NULL,
    source_url  TEXT,
    fetched_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(original_id, ordinal)
);
CREATE INDEX idx_original_chapters_original ON original_chapters(original_id);

----------------------------------------------------------------------
-- Glossaries (language-pair scoped, not book-bound)
----------------------------------------------------------------------
CREATE TABLE glossaries (
    id            UUID PRIMARY KEY DEFAULT uuidv7(),
    name          TEXT NOT NULL,
    description   TEXT,
    source_lang   TEXT NOT NULL,
    target_lang   TEXT NOT NULL,
    owner_id      UUID REFERENCES users(id) ON DELETE SET NULL,
    is_auto        BOOLEAN NOT NULL DEFAULT false,
    forked_from_id UUID REFERENCES glossaries(id) ON DELETE SET NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_glossaries_lang_pair ON glossaries(source_lang, target_lang);
CREATE INDEX idx_glossaries_owner ON glossaries(owner_id);

----------------------------------------------------------------------
-- Glossary Entries
----------------------------------------------------------------------
CREATE TABLE glossary_entries (
    id              UUID PRIMARY KEY DEFAULT uuidv7(),
    glossary_id     UUID NOT NULL REFERENCES glossaries(id) ON DELETE CASCADE,
    term_original   TEXT NOT NULL,
    term_translated TEXT NOT NULL,
    category        TEXT CHECK (category IN (
                        'character', 'place', 'technique', 'item',
                        'rank', 'organization', 'creature', 'other')),
    context         TEXT,
    -- §3.18: forms are two DECLENSIONS — exactly 6 case forms each
    -- (И Р Д В Т П, index order fixed forever: chunks point at it). Which of
    -- the two is set IS the entry's number (sg / sg_pl / pl); an entry with
    -- neither is meaningless and is rejected.
    forms_sg        TEXT[],
    forms_pl        TEXT[],
    embedding       VECTOR(384),
    auto_generated  BOOLEAN NOT NULL DEFAULT false,
    -- §3.15 "Publish as a unit": entries created during a run are DRAFTS that
    -- carry the id of the job that created them and are invisible to every
    -- other reader; a successful publish promotes them (draft_job_id = NULL)
    -- in the same transaction as the chapter upsert, a failure deletes them.
    -- No FK to jobs(id): job rows are prunable history.
    draft_job_id    UUID,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT glossary_entries_forms_sg_shape CHECK (
        forms_sg IS NULL OR (
            cardinality(forms_sg) = 6
            AND array_position(forms_sg, NULL::text) IS NULL
            AND array_position(forms_sg, '') IS NULL)),
    CONSTRAINT glossary_entries_forms_pl_shape CHECK (
        forms_pl IS NULL OR (
            cardinality(forms_pl) = 6
            AND array_position(forms_pl, NULL::text) IS NULL
            AND array_position(forms_pl, '') IS NULL)),
    CONSTRAINT glossary_entries_forms_present CHECK (
        forms_sg IS NOT NULL OR forms_pl IS NOT NULL)
);
CREATE INDEX idx_glossary_entries_glossary ON glossary_entries(glossary_id);
-- Uniqueness is partial (§3.15): committed rows keep one row per (glossary,
-- term); drafts are unique per (glossary, term, job) so two jobs can draft the
-- same term and neither blocks the other from committing it (the promote-time
-- conflict rule keeps the committed row and remaps chunk refs).
CREATE UNIQUE INDEX uq_glossary_entries_committed_term
    ON glossary_entries(glossary_id, term_original)
    WHERE draft_job_id IS NULL;
CREATE UNIQUE INDEX uq_glossary_entries_draft_term
    ON glossary_entries(glossary_id, term_original, draft_job_id)
    WHERE draft_job_id IS NOT NULL;
CREATE INDEX idx_glossary_entries_draft_job
    ON glossary_entries(draft_job_id)
    WHERE draft_job_id IS NOT NULL;
-- Updates a run makes to ALREADY committed entries are staged here (§3.15):
-- the run's own reads overlay the patch, the commit applies it through the
-- guarded UPDATE (auto_generated = true AND updated_at unchanged, §3.11), a
-- failure drops it. One patch per (job, entry).
CREATE TABLE glossary_entry_updates_pending (
    job_id     UUID NOT NULL,
    entry_id   UUID NOT NULL REFERENCES glossary_entries(id) ON DELETE CASCADE,
    patch      JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (job_id, entry_id),
    -- §3.18: a staged patch carries the same enforced declensions as the row
    -- it will be applied to, so a malformed one cannot wait until commit time
    -- to be discovered. The patch is JSONB, so the shape is checked with the
    -- jsonb operators: a block is absent, or an array of 6 elements with no
    -- empty string and no null (`@>` on an array tests element containment).
    CONSTRAINT glossary_entry_updates_pending_forms CHECK (
        (patch -> 'forms_sg' IS NULL OR (
            jsonb_typeof(patch -> 'forms_sg') = 'array'
            AND jsonb_array_length(patch -> 'forms_sg') = 6
            AND NOT (patch -> 'forms_sg' @> '""'::jsonb)
            AND NOT (patch -> 'forms_sg' @> 'null'::jsonb)))
        AND (patch -> 'forms_pl' IS NULL OR (
            jsonb_typeof(patch -> 'forms_pl') = 'array'
            AND jsonb_array_length(patch -> 'forms_pl') = 6
            AND NOT (patch -> 'forms_pl' @> '""'::jsonb)
            AND NOT (patch -> 'forms_pl' @> 'null'::jsonb)))
        AND (patch ? 'forms_sg' OR patch ? 'forms_pl'))
);
CREATE INDEX idx_glossary_entries_embedding ON glossary_entries
    USING hnsw (embedding vector_cosine_ops);

----------------------------------------------------------------------
-- Translated Books (was: translation_branches)
----------------------------------------------------------------------
CREATE TABLE translated_books (
    id                      UUID PRIMARY KEY DEFAULT uuidv7(),
    original_id             UUID NOT NULL REFERENCES originals(id) ON DELETE CASCADE,
    title                   TEXT NOT NULL,
    author                  TEXT,
    description             TEXT,
    target_lang             TEXT NOT NULL DEFAULT 'ru',
    cover_url               TEXT,
    flow                    TEXT NOT NULL DEFAULT 'hybrid',
    agent_endpoint_id       UUID REFERENCES llm_endpoints(id) ON DELETE SET NULL,
    translation_endpoint_id UUID REFERENCES llm_endpoints(id) ON DELETE SET NULL,
    prompt_override         TEXT,
    parent_book_id          UUID REFERENCES translated_books(id) ON DELETE SET NULL,
    fork_from_chapter_id    UUID REFERENCES original_chapters(id),
    forked_at               TIMESTAMPTZ,
    created_by              UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_translated_books_original ON translated_books(original_id);

----------------------------------------------------------------------
-- Glossary ↔ Translated Book attachments
----------------------------------------------------------------------
CREATE TABLE glossary_attachments (
    glossary_id        UUID NOT NULL REFERENCES glossaries(id) ON DELETE CASCADE,
    translated_book_id UUID NOT NULL REFERENCES translated_books(id) ON DELETE CASCADE,
    role               TEXT NOT NULL DEFAULT 'base',
    PRIMARY KEY (glossary_id, translated_book_id)
);
-- A translated book has exactly one auto glossary (its agents' write target).
CREATE UNIQUE INDEX uq_glossary_attachments_auto
    ON glossary_attachments(translated_book_id)
    WHERE role = 'auto';

----------------------------------------------------------------------
-- Translated Chapters
----------------------------------------------------------------------
CREATE TABLE translated_chapters (
    id                 UUID PRIMARY KEY DEFAULT uuidv7(),
    translated_book_id UUID NOT NULL REFERENCES translated_books(id) ON DELETE CASCADE,
    chapter_id         UUID NOT NULL REFERENCES original_chapters(id) ON DELETE CASCADE,
    ordinal            INT NOT NULL CHECK (ordinal >= 1),
    translated_title   TEXT,
    translated_chunks  JSONB NOT NULL,
    -- provenance: 'agent' = translate/refactor job, 'import' = human translation
    -- imported (single plain-text chunk). Application code always sets it.
    source             TEXT NOT NULL CHECK (source IN ('agent', 'import')),
    translated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- §3.14 post-translation quality check verdict. JSONB so every flag carries
    -- its evidence: [{"flag":"summarised","detail":"…"}]. Empty array + NULL
    -- timestamp = never checked; empty array + timestamp = checked and clean.
    quality_flags      JSONB NOT NULL DEFAULT '[]'::jsonb,
    quality_checked_at TIMESTAMPTZ,
    UNIQUE(translated_book_id, chapter_id),
    UNIQUE(translated_book_id, ordinal)
);
CREATE INDEX idx_translated_chapters_book ON translated_chapters(translated_book_id);
-- "flagged only" filter / per-flag lookups (`quality_flags @> '[{"flag":"unfinished"}]'`).
CREATE INDEX idx_translated_chapters_quality_flags
    ON translated_chapters USING gin (quality_flags jsonb_path_ops);
-- Glossary-entry references inside chunks (`translated_chunks @> '[{"glossary_entry_id":"…"}]'`).
CREATE INDEX idx_translated_chapters_chunks
    ON translated_chapters USING gin (translated_chunks jsonb_path_ops);

----------------------------------------------------------------------
-- Translation Logs (process metadata, separate from content)
----------------------------------------------------------------------
CREATE TABLE translation_logs (
    id                    UUID PRIMARY KEY DEFAULT uuidv7(),
    translated_chapter_id UUID NOT NULL REFERENCES translated_chapters(id) ON DELETE CASCADE,
    tool_calls_log        JSONB,
    token_usage           JSONB,
    cost_usd              NUMERIC(10, 6),
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_translation_logs_chapter ON translation_logs(translated_chapter_id);

----------------------------------------------------------------------
-- Chapter Summaries
----------------------------------------------------------------------
CREATE TABLE chapter_summaries (
    id                 UUID PRIMARY KEY DEFAULT uuidv7(),
    translated_book_id UUID NOT NULL REFERENCES translated_books(id) ON DELETE CASCADE,
    chapter_id         UUID NOT NULL REFERENCES original_chapters(id) ON DELETE CASCADE,
    summary_text       TEXT NOT NULL,
    characters_involved TEXT[],
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE(translated_book_id, chapter_id)
);

----------------------------------------------------------------------
-- Reading Progress
----------------------------------------------------------------------
CREATE TABLE reading_progress (
    user_id              UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    translated_book_id   UUID NOT NULL REFERENCES translated_books(id) ON DELETE CASCADE,
    last_chapter_ordinal INT NOT NULL,
    scroll_position      NUMERIC,
    updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, translated_book_id)
);

----------------------------------------------------------------------
-- Job Batches (group related jobs for tracking/cancellation)
----------------------------------------------------------------------
CREATE TABLE job_batches (
    id         UUID PRIMARY KEY DEFAULT uuidv7(),
    name       TEXT,
    created_by UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

----------------------------------------------------------------------
-- Jobs (SKIP LOCKED queue, DAG dependencies)
----------------------------------------------------------------------
CREATE TABLE jobs (
    id              UUID PRIMARY KEY DEFAULT uuidv7(),
    batch_id        UUID REFERENCES job_batches(id) ON DELETE CASCADE,
    job_type        TEXT NOT NULL,
    label           TEXT NOT NULL DEFAULT '',
    payload         JSONB NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending',
    error_class     TEXT,
    priority        INT NOT NULL DEFAULT 0,
    progress        JSONB,
    worker_id       TEXT,
    attempts        INT NOT NULL DEFAULT 0,
    max_retries     INT NOT NULL DEFAULT 3,
    timeout_seconds INT NOT NULL DEFAULT 600,
    scheduled_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    claimed_at      TIMESTAMPTZ,
    completed_at    TIMESTAMPTZ,
    error           TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_jobs_claimable ON jobs(priority DESC, scheduled_at, created_at)
    WHERE status = 'pending';
CREATE INDEX idx_jobs_blocked ON jobs(id) WHERE status = 'blocked';
CREATE INDEX idx_jobs_running ON jobs(claimed_at) WHERE status = 'running';
CREATE INDEX idx_jobs_batch ON jobs(batch_id) WHERE batch_id IS NOT NULL;

----------------------------------------------------------------------
-- Job Dependencies (DAG edges)
----------------------------------------------------------------------
CREATE TABLE job_dependencies (
    job_id     UUID NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    depends_on UUID NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    PRIMARY KEY (job_id, depends_on)
);
CREATE INDEX idx_job_deps_depends_on ON job_dependencies(depends_on);

----------------------------------------------------------------------
-- Page cache (B-54): pages fetched from source sites (internal/fetcher) and
-- translation sites (internal/transfetcher), so a preview or an import of a
-- long book does not re-download the same pages.
--
-- kind is part of the key because a book page serves BOTH the meta and the
-- chapter list, with different lifetimes; cred_fingerprint is a sha256 prefix
-- of the cookie the page was fetched with — never the cookie itself — because
-- an auth-walled site serves different (silently truncated) content to
-- sessions it does not accept.
----------------------------------------------------------------------
CREATE TABLE page_cache (
    site             TEXT NOT NULL,
    kind             TEXT NOT NULL,
    url              TEXT NOT NULL,
    cred_fingerprint TEXT NOT NULL,
    status           INT NOT NULL,
    body             TEXT NOT NULL,
    fetched_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (site, kind, url, cred_fingerprint)
);
CREATE INDEX idx_page_cache_fetched_at ON page_cache(fetched_at);

-- +goose Down
DROP TABLE IF EXISTS page_cache CASCADE;
DROP TABLE IF EXISTS glossary_entry_updates_pending CASCADE;

DROP TABLE IF EXISTS job_dependencies CASCADE;
DROP TABLE IF EXISTS jobs CASCADE;
DROP TABLE IF EXISTS job_batches CASCADE;
DROP TABLE IF EXISTS reading_progress CASCADE;
DROP TABLE IF EXISTS chapter_summaries CASCADE;
DROP TABLE IF EXISTS translation_logs CASCADE;
DROP TABLE IF EXISTS translated_chapters CASCADE;
DROP TABLE IF EXISTS glossary_attachments CASCADE;
DROP TABLE IF EXISTS translated_books CASCADE;
DROP TABLE IF EXISTS glossary_entries CASCADE;
DROP TABLE IF EXISTS glossaries CASCADE;
DROP TABLE IF EXISTS original_chapters CASCADE;
DROP TABLE IF EXISTS originals CASCADE;
DROP TABLE IF EXISTS llm_endpoints CASCADE;
DROP TABLE IF EXISTS group_permissions CASCADE;
DROP TABLE IF EXISTS group_members CASCADE;
DROP TABLE IF EXISTS user_identities CASCADE;
DROP TABLE IF EXISTS groups CASCADE;
DROP TABLE IF EXISTS users CASCADE;
