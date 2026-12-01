-- §3.21 backfill: derive the provenance of chapters written before 00002.
--
-- Why this is derivable and not a guess: an endpoint is chosen ONCE, in the
-- create-translation dialog (`translated_books.agent_endpoint_id`), and the app
-- has never had a way to change it afterwards. So for any chapter an agent job
-- wrote, the book's endpoint IS the endpoint that wrote it. What the book does
-- NOT tell us is which kind of write produced the text — the same book mixes
-- imported human chapters with agent-translated ones, and some imported
-- chapters were later re-translated. That comes from the job history: the LAST
-- completed chapter-writing job for the (book, original chapter) pair.
--
--   import_chapter    → flow 'import',   endpoint/model NULL (no model wrote it)
--   refactor_chapter  → flow 'refactor', book endpoint + its current model_name
--   translate_chapter → the book's flow ('agent'/'hybrid'), same endpoint/model
--
-- The model is the endpoint's CURRENT model_name — the best available evidence
-- for a historical row; every write from now on stores its own snapshot.
--
-- Chapters with no completed writing job in `jobs` (the file-upload import path
-- runs no job at all, and job rows are prunable history) keep NULL. That is
-- honest: nothing in the database says what wrote them.
--
-- INVARIANT — the user's translations are precious: this statement writes ONLY
-- the three columns 00002 added, only on rows where all three are still NULL,
-- and only from rows it reads. No chapter text, title, ordinal, source or
-- quality verdict is touched, and no row is inserted or deleted.
--
-- +goose Up
-- +goose StatementBegin
UPDATE translated_chapters tc
SET translated_by_flow        = d.flow,
    translated_by_endpoint_id = d.endpoint_id,
    translated_by_model       = d.model
FROM (
    SELECT tc2.id,
           CASE j.job_type
               WHEN 'import_chapter'   THEN 'import'
               WHEN 'refactor_chapter' THEN 'refactor'
               ELSE b.flow
           END AS flow,
           CASE WHEN j.job_type = 'import_chapter' THEN NULL ELSE b.agent_endpoint_id END AS endpoint_id,
           CASE WHEN j.job_type = 'import_chapter' THEN NULL ELSE e.model_name END        AS model
    FROM translated_chapters tc2
    JOIN translated_books b ON b.id = tc2.translated_book_id
    LEFT JOIN llm_endpoints e ON e.id = b.agent_endpoint_id
    -- The last completed write of THIS chapter. LATERAL + LIMIT 1 is the
    -- "argmax" squirrel could not express anyway; this is a migration.
    JOIN LATERAL (
        SELECT jj.job_type
        FROM jobs jj
        WHERE jj.status = 'completed'
          AND jj.job_type IN ('translate_chapter', 'refactor_chapter', 'import_chapter')
          AND jsonb_typeof(jj.payload -> 'translated_book_id') = 'string'
          AND jsonb_typeof(jj.payload -> 'chapter_id') = 'string'
          AND (jj.payload ->> 'translated_book_id')::uuid = tc2.translated_book_id
          AND (jj.payload ->> 'chapter_id')::uuid = tc2.chapter_id
        ORDER BY jj.completed_at DESC NULLS LAST, jj.created_at DESC
        LIMIT 1
    ) j ON TRUE
    WHERE tc2.translated_by_flow IS NULL
      AND tc2.translated_by_endpoint_id IS NULL
      AND tc2.translated_by_model IS NULL
) d
WHERE tc.id = d.id;
-- +goose StatementEnd

-- +goose Down
-- Nothing to undo: this migration only derived values for the columns 00002
-- added, and which rows it filled is not recorded anywhere. Rolling the
-- feature back means rolling back 00002, which drops the columns outright.
SELECT 1;
