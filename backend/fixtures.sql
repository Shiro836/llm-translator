-- fixtures.sql — idempotent seed data, run via: migrator fixtures
-- Intended to be applied after every `migrator up`.

-- Admin group permissions (explicit per resource type).
INSERT INTO group_permissions (group_id, action, resource_type) VALUES
    ('00000000-0000-0000-0000-000000000001', 'manage', 'original'),
    ('00000000-0000-0000-0000-000000000001', 'manage', 'translated_book'),
    ('00000000-0000-0000-0000-000000000001', 'manage', 'endpoint'),
    ('00000000-0000-0000-0000-000000000001', 'manage', 'job'),
    ('00000000-0000-0000-0000-000000000001', 'manage', 'glossary'),
    ('00000000-0000-0000-0000-000000000001', 'manage', 'role')
ON CONFLICT DO NOTHING;

-- LLM endpoints are NOT seeded here (B-74): a row carries its API key and this
-- file is tracked in git. Create endpoints through the /endpoints UI.

-- Make known users admins.
INSERT INTO group_members (group_id, user_id)
SELECT '00000000-0000-0000-0000-000000000001', ui.user_id
FROM user_identities ui
WHERE lower(trim(ui.email)) IN ('admin@example.com')
ON CONFLICT DO NOTHING;

