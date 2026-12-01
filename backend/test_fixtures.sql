-- Test fixtures: sample data for development/testing.
-- Run via: go run ./cmd/migrator test-fixtures

-- Originals
INSERT INTO originals (id, title, original_title, author, description, cover_url, source_lang, source_url, genres, status, total_chapters) VALUES
    ('00000000-0000-0000-0000-000000000101', 'Against the Gods', '逆天邪神', 'Mars Gravity', 'Mythical Abode Mountain, Cloud''s End Cliff, the most dangerous of Azure Cloud Continent''s four deadly areas.', 'https://picsum.photos/seed/atg/300/400', 'zh', 'https://www.quanben.io/n/nitian/list.html', ARRAY['Xuanhuan', 'Action', 'Adventure'], 'ongoing', 1500),
    ('00000000-0000-0000-0000-000000000102', 'Reverend Insanity', '蛊真人', 'Gu Zhen Ren', 'A story of a demon cultivator who is reborn 500 years into the past.', 'https://picsum.photos/seed/ri/300/400', 'zh', NULL, ARRAY['Xianxia', 'Action', 'Psychological'], 'completed', 2334),
    ('00000000-0000-0000-0000-000000000103', 'Lord of the Mysteries', '诡秘之主', 'Cuttlefish That Loves Diving', 'In the waves of the Era of Steam and Machinery, who could achieve extraordinary ascension?', 'https://picsum.photos/seed/lotm/300/400', 'zh', NULL, ARRAY['Mystery', 'Fantasy', 'Adventure'], 'completed', 1432);

-- Original chapters (just a few per book)
INSERT INTO original_chapters (id, original_id, ordinal, title, raw_text) VALUES
    ('00000000-0000-0000-0001-000000000001', '00000000-0000-0000-0000-000000000101', 1, '第一章 火焰种子', '这是第一章的内容...'),
    ('00000000-0000-0000-0001-000000000002', '00000000-0000-0000-0000-000000000101', 2, '第二章 觉醒', '这是第二章的内容...'),
    ('00000000-0000-0000-0001-000000000003', '00000000-0000-0000-0000-000000000101', 3, '第三章 玄脉', '这是第三章的内容...'),
    ('00000000-0000-0000-0001-000000000011', '00000000-0000-0000-0000-000000000102', 1, '第一章 重生', '方源睁开了眼...'),
    ('00000000-0000-0000-0001-000000000012', '00000000-0000-0000-0000-000000000102', 2, '第二章 青茅山', '青茅山上...'),
    ('00000000-0000-0000-0001-000000000021', '00000000-0000-0000-0000-000000000103', 1, '第一章 穿越', '周明瑞睁开眼...'),
    ('00000000-0000-0000-0001-000000000022', '00000000-0000-0000-0000-000000000103', 2, '第二章 占卜', '塔罗会的成员...');

-- Translated books
INSERT INTO translated_books (id, original_id, title, target_lang, cover_url) VALUES
    ('00000000-0000-0000-0002-000000000001', '00000000-0000-0000-0000-000000000101', 'Наперекор Небесам', 'ru', 'https://picsum.photos/seed/atg/300/400'),
    ('00000000-0000-0000-0002-000000000002', '00000000-0000-0000-0000-000000000102', 'Почтенный Безумец', 'ru', 'https://picsum.photos/seed/ri/300/400'),
    ('00000000-0000-0000-0002-000000000003', '00000000-0000-0000-0000-000000000103', 'Властелин Тайн', 'ru', 'https://picsum.photos/seed/lotm/300/400');

-- Translated chapters
INSERT INTO translated_chapters (id, translated_book_id, chapter_id, ordinal, translated_title, translated_chunks, source) VALUES
    ('00000000-0000-0000-0003-000000000001', '00000000-0000-0000-0002-000000000001', '00000000-0000-0000-0001-000000000001', 1, 'Глава 1: Семя Пламени', '[{"text":"Это содержимое первой главы..."}]', 'agent'),
    ('00000000-0000-0000-0003-000000000002', '00000000-0000-0000-0002-000000000001', '00000000-0000-0000-0001-000000000002', 2, 'Глава 2: Пробуждение', '[{"text":"Это содержимое второй главы..."}]', 'agent'),
    ('00000000-0000-0000-0003-000000000011', '00000000-0000-0000-0002-000000000002', '00000000-0000-0000-0001-000000000011', 1, 'Глава 1: Перерождение', '[{"text":"Фан Юань открыл глаза..."}]', 'import');

-- Job batches with sample jobs
INSERT INTO job_batches (id, name) VALUES
    ('00000000-0000-0000-0004-000000000001', 'Fetch: Against the Gods ch.1-3'),
    ('00000000-0000-0000-0004-000000000002', 'Translate: Наперекор Небесам ch.1-3');

INSERT INTO jobs (id, batch_id, job_type, label, payload, status, priority, attempts, max_retries) VALUES
    -- Fetch batch: 3 individual chapter fetches, all completed
    ('00000000-0000-0000-0005-000000000001', '00000000-0000-0000-0004-000000000001', 'fetch_chapter', 'Ch.1', '{"original_id":"00000000-0000-0000-0000-000000000101","ordinal":1}', 'completed', 5, 1, 3),
    ('00000000-0000-0000-0005-000000000002', '00000000-0000-0000-0004-000000000001', 'fetch_chapter', 'Ch.2', '{"original_id":"00000000-0000-0000-0000-000000000101","ordinal":2}', 'completed', 5, 1, 3),
    ('00000000-0000-0000-0005-000000000003', '00000000-0000-0000-0004-000000000001', 'fetch_chapter', 'Ch.3', '{"original_id":"00000000-0000-0000-0000-000000000101","ordinal":3}', 'completed', 5, 1, 3),
    -- Translate batch: ch.1 done, ch.2 failed, ch.3 blocked (depends on ch.2)
    ('00000000-0000-0000-0005-000000000011', '00000000-0000-0000-0004-000000000002', 'translate_chapter', 'Ch.1: 第一章 火焰种子', '{"translated_book_id":"00000000-0000-0000-0002-000000000001","chapter_id":"00000000-0000-0000-0001-000000000001"}', 'completed', 5, 1, 3),
    ('00000000-0000-0000-0005-000000000012', '00000000-0000-0000-0004-000000000002', 'translate_chapter', 'Ch.2: 第二章 觉醒', '{"translated_book_id":"00000000-0000-0000-0002-000000000001","chapter_id":"00000000-0000-0000-0001-000000000002"}', 'failed', 5, 3, 3),
    ('00000000-0000-0000-0005-000000000013', '00000000-0000-0000-0004-000000000002', 'translate_chapter', 'Ch.3: 第三章 玄脉', '{"translated_book_id":"00000000-0000-0000-0002-000000000001","chapter_id":"00000000-0000-0000-0001-000000000003"}', 'blocked', 5, 0, 3);

-- DAG: ch.2 fetch depends on ch.1 fetch, ch.3 on ch.2 (sequential fetch)
INSERT INTO job_dependencies (job_id, depends_on) VALUES
    ('00000000-0000-0000-0005-000000000002', '00000000-0000-0000-0005-000000000001'),
    ('00000000-0000-0000-0005-000000000003', '00000000-0000-0000-0005-000000000002');

-- DAG: ch.3 translation depends on ch.2 translation (sequential)
INSERT INTO job_dependencies (job_id, depends_on) VALUES
    ('00000000-0000-0000-0005-000000000013', '00000000-0000-0000-0005-000000000012');

-- Set error on failed job
UPDATE jobs SET error = 'LLM timeout: context deadline exceeded', error_class = 'transient' WHERE id = '00000000-0000-0000-0005-000000000012';
