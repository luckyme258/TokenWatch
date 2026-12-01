-- tokenwatch 牌价库 schema（SQLite 方言，3.8+ 可用）
--
-- 定位：这不是 v1 运行期依赖。
--   v1 运行期牌价仍是 internal/pricing/deepseek.json（go:embed，零依赖、零 CGo）。
--   本库服务于三件事：多 provider 比价 / 抓取快照与价格变动追踪 / 作为生成 JSON 的中间真相来源。
--   若将来真要进运行期，走「构建期导出 JSON」而不是「运行期带 SQLite 驱动」，
--   否则二进制体积与零依赖承诺都会破。
--
-- 三条编码约定（与 internal/pricing 保持一致）：
--   1. 价格列一律 INTEGER，单位「微元 / 百万 token」，1 元/M = 1_000_000。
--      不用 REAL：0.017 这类价格在浮点里不可精确表示，比大小和求和都会抖。
--   2. 长度分段用 INTEGER K token，闭区间 [min_k, max_k]；max_k = -1 表示该段无上限，
--      不分段的模型写 (0, -1)。这样唯一键里不会出现 NULL。
--   3. 唯一键涉及的列全部 NOT NULL + 默认哨兵值。SQLite 的 UNIQUE 把 NULL 视为「互不相同」，
--      一旦 time_band / model_variant / effective_from 为 NULL，重复行会被放行。

PRAGMA foreign_keys = ON;

-- 供应商
CREATE TABLE provider (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    code        TEXT NOT NULL UNIQUE,                      -- 'volcengine-ark' / 'deepseek-official'
    name        TEXT NOT NULL,
    source_url  TEXT,
    created_at  TEXT NOT NULL DEFAULT (datetime('now'))
);

-- 模型档位：同一 model_id 的不同计费模式 / 时段 / 长度段，各占一行
CREATE TABLE model_pricing (
    id                      INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_id             INTEGER NOT NULL REFERENCES provider(id) ON DELETE CASCADE,
    model_id                TEXT    NOT NULL,
    model_variant           TEXT    NOT NULL DEFAULT '',   -- '标准版' / '经济版' / '' 表示无版本区分
    billing_mode            TEXT    NOT NULL DEFAULT 'online'
                            CHECK (billing_mode IN ('online','online-low-latency','online-low-priority','batch','finetune')),
    time_band               TEXT    NOT NULL DEFAULT 'all'
                            CHECK (time_band IN ('all','peak','off-peak')),
    input_length_min_k      INTEGER NOT NULL DEFAULT 0,    -- 闭区间下限（K token）
    input_length_max_k      INTEGER NOT NULL DEFAULT -1    -- 闭区间上限；-1 = 无上限
                            CHECK (input_length_max_k = -1 OR input_length_max_k >= input_length_min_k),
    input_micro_per_m          INTEGER NOT NULL CHECK (input_micro_per_m >= 0),
    cached_input_micro_per_m   INTEGER          CHECK (cached_input_micro_per_m IS NULL OR cached_input_micro_per_m >= 0),
    output_micro_per_m         INTEGER NOT NULL CHECK (output_micro_per_m >= 0),
    cache_storage_micro_per_m_hour INTEGER      CHECK (cache_storage_micro_per_m_hour IS NULL OR cache_storage_micro_per_m_hour >= 0),
    currency                TEXT    NOT NULL DEFAULT 'CNY',
    effective_from          TEXT    NOT NULL DEFAULT '1970-01-01',
    effective_until         TEXT    NOT NULL DEFAULT '9999-12-31',  -- 9999 = 当前有效
    note                    TEXT,
    created_at              TEXT    NOT NULL DEFAULT (datetime('now')),
    UNIQUE (provider_id, model_id, model_variant, billing_mode, time_band,
            input_length_min_k, input_length_max_k, currency, effective_from)
);

CREATE INDEX idx_pricing_lookup ON model_pricing (provider_id, model_id, time_band, input_length_min_k);

-- 抓取/录入快照，用于比对
CREATE TABLE price_snapshot (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_id  INTEGER NOT NULL REFERENCES provider(id) ON DELETE CASCADE,
    fetched_at   TEXT    NOT NULL DEFAULT (datetime('now')),
    source_url   TEXT,
    content_hash TEXT,
    row_count    INTEGER,
    parse_status TEXT    NOT NULL DEFAULT 'ok'
                 CHECK (parse_status IN ('ok','parse_failed','empty'))
);

-- 价格变动记录：一行一次变动，old/new 各指一个档位（缺失侧为 NULL）
CREATE TABLE price_change (
    id             INTEGER PRIMARY KEY AUTOINCREMENT,
    snapshot_id    INTEGER NOT NULL REFERENCES price_snapshot(id) ON DELETE CASCADE,
    change_type    TEXT    NOT NULL
                   CHECK (change_type IN ('price_up','price_down','new_model','removed_model','variant_added','variant_removed')),
    old_pricing_id INTEGER REFERENCES model_pricing(id) ON DELETE SET NULL,
    new_pricing_id INTEGER REFERENCES model_pricing(id) ON DELETE SET NULL,
    field          TEXT,                                   -- 'input_micro_per_m' 等；整档变动时为空
    old_value      TEXT,
    new_value      TEXT,
    severity       TEXT    NOT NULL DEFAULT 'info'
                   CHECK (severity IN ('critical','warning','info')),
    detected_at    TEXT    NOT NULL DEFAULT (datetime('now'))
);

CREATE INDEX idx_change_snapshot ON price_change (snapshot_id);

-- 用户关注的模型（决定告警等级；role 对应 config 里的默认/规划/执行/备选槽位）
CREATE TABLE watched_model (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    provider_id INTEGER NOT NULL REFERENCES provider(id) ON DELETE CASCADE,
    model_id    TEXT    NOT NULL,
    model_variant TEXT  NOT NULL DEFAULT '',
    role        TEXT    NOT NULL DEFAULT 'default'
                CHECK (role IN ('default','plan','edit','fallback')),
    UNIQUE (provider_id, model_id, model_variant, role)
);

-- 当前有效牌价（省掉每次手写 effective_until 条件）
CREATE VIEW v_current_price AS
SELECT p.code AS provider_code, m.*
FROM model_pricing m
JOIN provider p ON p.id = m.provider_id
WHERE m.effective_until = '9999-12-31';
