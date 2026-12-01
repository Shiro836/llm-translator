-- §3.21 chapter translation provenance.
--
-- Which model produced the text a reader is looking at was never recorded:
-- `source` only says agent-vs-import. These three columns record the WRITE
-- that produced the text currently stored:
--   translated_by_endpoint_id — the llm_endpoints row that wrote it. FK with
--     ON DELETE SET NULL: deleting an endpoint must never take a chapter the
--     user reads with it.
--   translated_by_model       — SNAPSHOT of that endpoint's model_name at
--     write time. Endpoint rows get edited (model swapped, renamed), so the
--     text is the durable provenance and the FK is only a convenience link.
--   translated_by_flow        — the flow of the write: 'agent' | 'hybrid' |
--     'refactor' | 'import'. Deliberately a superset of translated_books.flow:
--     a refactor and an import are writes a book-level flow cannot describe.
--
-- STRICTLY ADDITIVE: three nullable columns, nothing dropped, nothing
-- rewritten. Existing rows keep NULL until 00003 derives what it can.
-- +goose Up
ALTER TABLE translated_chapters
    ADD COLUMN translated_by_endpoint_id UUID REFERENCES llm_endpoints(id) ON DELETE SET NULL,
    ADD COLUMN translated_by_model       TEXT,
    ADD COLUMN translated_by_flow        TEXT;

-- +goose Down
ALTER TABLE translated_chapters
    DROP COLUMN translated_by_flow,
    DROP COLUMN translated_by_model,
    DROP COLUMN translated_by_endpoint_id;
