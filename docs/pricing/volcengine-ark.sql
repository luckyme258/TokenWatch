-- 火山方舟（volcengine-ark）在线推理牌价
-- 来源：https://docs.volcengine.com/docs/ark/model-pricing?lang=zh
-- 录入日期：2026-12-01；口径：人民币 / 百万 token；时间段仅 deepseek-v4-1-flash 区分峰谷
-- 执行顺序：schema.sql → 本文件（两者都幂等，重复执行不会重复插行）

INSERT OR IGNORE INTO provider (code, name, source_url) VALUES
('volcengine-ark', '火山方舟', 'https://docs.volcengine.com/docs/ark/model-pricing?lang=zh');

INSERT OR IGNORE INTO price_snapshot (provider_id, source_url, row_count, parse_status, content_hash)
SELECT id, source_url, 0, 'ok', NULL FROM provider WHERE code = 'volcengine-ark';

-- 下面统一用 provider 子查询取 id，避免硬编码 1
-- 长度段写法：0..1024 表示 [0, 1024] K token；0..-1 表示不分段/无上限

INSERT OR IGNORE INTO model_pricing
(provider_id, model_id, model_variant, billing_mode, time_band, input_length_min_k, input_length_max_k,
 input_micro_per_m, cached_input_micro_per_m, output_micro_per_m, cache_storage_micro_per_m_hour, note)
SELECT p.id, v.model_id, '', 'online', 'all', v.min_k, v.max_k,
       v.inp, v.cache, v.out, 17000, v.note
FROM provider p, (
    SELECT 'doubao-seed-evolving'   AS model_id, 0 AS min_k, 1024 AS max_k, 6000000 AS inp, 1200000 AS cache, 30000000 AS out, NULL AS note
    UNION ALL SELECT 'doubao-seed-2.1-pro',   0, 1024, 6000000, 1200000, 30000000, NULL
    UNION ALL SELECT 'doubao-seed-2.1-lite',  0, 1024,  800000,  160000,  2700000, NULL
    UNION ALL SELECT 'doubao-seed-2.1-turbo', 0,  256, 3000000,  600000, 15000000, '分段上限 256k，非 1024k'
    UNION ALL SELECT 'doubao-seed-2.0-pro',   0,   32, 3200000,  640000, 16000000, NULL
    UNION ALL SELECT 'doubao-seed-2.0-pro',  33,  128, 4800000,  960000, 24000000, NULL
    UNION ALL SELECT 'doubao-seed-2.0-pro', 129,  256, 9600000, 1920000, 48000000, NULL
    UNION ALL SELECT 'doubao-seed-2.0-lite',   0,  32,  600000,  120000,  3600000, NULL
    UNION ALL SELECT 'doubao-seed-2.0-lite',  33, 128,  900000,  180000,  5400000, NULL
    UNION ALL SELECT 'doubao-seed-2.0-lite', 129, 256, 1800000,  360000, 10800000, NULL
    UNION ALL SELECT 'doubao-seed-2.0-mini',   0,  32,  200000,   40000,  2000000, NULL
    UNION ALL SELECT 'doubao-seed-2.0-mini',  33, 128,  400000,   80000,  4000000, NULL
    UNION ALL SELECT 'doubao-seed-2.0-mini', 129, 256,  800000,  160000,  8000000, NULL
    UNION ALL SELECT 'doubao-seed-character',  0,  32,  800000,  160000,  2000000, NULL
    UNION ALL SELECT 'doubao-seed-character', 33, 128, 1200000,  160000,  6000000, '两段缓存命中价均为 0.16，反常，待核原页'
    UNION ALL SELECT 'doubao-seed-translation', 0, -1, 1200000,    NULL,  3600000, '无缓存命中价与缓存存储价'
    UNION ALL SELECT 'glm-5.3-flash',           0, -1,  800000,  230000,  2800000, '有缓存命中价但原表未列缓存存储价'
    UNION ALL SELECT 'glm-5.2',                 0, -1, 8000000, 2000000, 28000000, NULL
    UNION ALL SELECT 'kimi-k3.1-pro',           0, -1, 13000000, 1300000, 68000000, NULL
) AS v
WHERE p.code = 'volcengine-ark';

-- deepseek-v4-1-flash：标准版 / 经济版，各分峰谷
INSERT OR IGNORE INTO model_pricing
(provider_id, model_id, model_variant, billing_mode, time_band, input_micro_per_m, cached_input_micro_per_m,
 output_micro_per_m, cache_storage_micro_per_m_hour, note)
SELECT p.id, v.model_id, v.variant, 'online', v.band, v.inp, v.cache, v.out, 17000, v.note
FROM provider p, (
    SELECT 'deepseek-v4-1-flash' AS model_id, '标准版' AS variant, 'off-peak' AS band, 1000000 AS inp,  20000 AS cache,  4000000 AS out, NULL AS note
    UNION ALL SELECT 'deepseek-v4-1-flash', '标准版', 'peak',     2000000,  40000,  8000000, '峰价为谷价 2 倍'
    UNION ALL SELECT 'deepseek-v4-1-flash', '经济版', 'off-peak',  800000,  16000,  3200000, '经济版语义待核'
    UNION ALL SELECT 'deepseek-v4-1-flash', '经济版', 'peak',     1600000,  32000,  6400000, '峰价为谷价 2 倍'
) AS v
WHERE p.code = 'volcengine-ark';

-- 正式版（无峰谷区分）
INSERT OR IGNORE INTO model_pricing
(provider_id, model_id, model_variant, billing_mode, time_band, input_micro_per_m, cached_input_micro_per_m,
 output_micro_per_m, cache_storage_micro_per_m_hour, note)
SELECT p.id, v.model_id, '正式版', 'online', 'all', v.inp, v.cache, v.out, 17000, NULL
FROM provider p, (
    SELECT 'deepseek-v4-pro' AS model_id, 9000000 AS inp, 300000 AS cache, 27000000 AS out
    UNION ALL SELECT 'deepseek-v4-flash', 3000000, 100000, 9000000
) AS v
WHERE p.code = 'volcengine-ark';

-- 低优推理：输入/输出约为常规 50%，缓存命中价与常规相同，仅隐式缓存、无存储费
INSERT OR IGNORE INTO model_pricing
(provider_id, model_id, model_variant, billing_mode, time_band, input_micro_per_m, cached_input_micro_per_m,
 output_micro_per_m, cache_storage_micro_per_m_hour, note)
SELECT p.id, v.model_id, v.variant, 'online-low-priority', 'all', v.inp, v.cache, v.out, NULL, v.note
FROM provider p, (
    SELECT 'deepseek-v4-1-flash' AS model_id, '标准版' AS variant, 1000000 AS inp, 20000 AS cache, 4000000 AS out,
           '待核：与「低优=常规 50%」自述矛盾，疑似应为 0.50/2.00' AS note
    UNION ALL SELECT 'deepseek-v4-pro',   '正式版', 4500000, 300000, 13500000, NULL
    UNION ALL SELECT 'deepseek-v4-flash', '正式版', 1500000, 100000,  4500000, NULL
) AS v
WHERE p.code = 'volcengine-ark';

UPDATE price_snapshot
SET row_count = (SELECT COUNT(*) FROM model_pricing WHERE provider_id = price_snapshot.provider_id)
WHERE provider_id = (SELECT id FROM provider WHERE code = 'volcengine-ark');
