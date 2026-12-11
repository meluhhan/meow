-- load.sql: read stored rows once into typed, deduplicated tables.
--
-- Expects variables events_glob and metrics_glob (file paths or globs).
-- Reading with an explicit schema is faster than auto-detection and keeps
-- the types stable no matter which fields a given day's rows happen to have.
--
-- Every reading counts once: rows sharing a dedupe_key are exporter
-- retries, and only the earliest received copy is kept.
--
-- Days are Indian Standard Time (UTC+05:30, no daylight saving), using the
-- reading's own time unless that time was flagged as untrustworthy.

CREATE OR REPLACE TEMP TABLE events AS
SELECT DISTINCT ON (dedupe_key)
    dedupe_key,
    name,
    ts,
    CAST(ts + INTERVAL 330 MINUTE AS DATE)          AS day_ist,
    time_suspect,
    user_key,
    plan,
    seat_type,
    session_id,
    attributes['model']                              AS model,
    CASE
        WHEN attributes['model'] ILIKE '%opus%'  THEN 'opus'
        WHEN attributes['model'] ILIKE '%sonnet%' THEN 'sonnet'
        WHEN attributes['model'] ILIKE '%haiku%'  THEN 'haiku'
        ELSE 'other'
    END                                              AS model_family,
    attributes['query_source']                       AS query_source,
    attributes['decision']                           AS decision,
    attributes['tool_name']                          AS tool_name,
    attributes['success']                            AS success,
    coalesce(input_tokens, 0)                        AS input_tokens,
    coalesce(output_tokens, 0)                       AS output_tokens,
    coalesce(cache_read_tokens, 0)                   AS cache_read_tokens,
    coalesce(cache_creation_tokens, 0)               AS cache_creation_tokens,
    coalesce(cost_micros, 0)                         AS cost_micros,
    coalesce(duration_ms, 0)                         AS duration_ms,
    coalesce(status_code, 0)                         AS status_code,
    coalesce(prompt_length, 0)                       AS prompt_length,
    resource['service.version']                      AS cc_version
FROM (
    SELECT *, CASE WHEN coalesce(time_suspect, false) THEN received_at ELSE time END AS ts
    FROM read_json(getvariable('events_glob'), format = 'newline_delimited', columns = {
        dedupe_key: 'VARCHAR', name: 'VARCHAR',
        time: 'TIMESTAMP', received_at: 'TIMESTAMP', time_suspect: 'BOOLEAN',
        user_key: 'VARCHAR', plan: 'VARCHAR', seat_type: 'VARCHAR', session_id: 'VARCHAR',
        input_tokens: 'BIGINT', output_tokens: 'BIGINT',
        cache_read_tokens: 'BIGINT', cache_creation_tokens: 'BIGINT',
        cost_micros: 'BIGINT', duration_ms: 'BIGINT', status_code: 'BIGINT',
        prompt_length: 'BIGINT',
        attributes: 'MAP(VARCHAR, VARCHAR)', resource: 'MAP(VARCHAR, VARCHAR)'
    })
)
ORDER BY dedupe_key, received_at;

-- Metrics arrive as deltas (the change since the last report). If a future
-- version sends cumulative totals instead, convert them to deltas per
-- series; a drop in a cumulative total means a restart, so the new value
-- is itself the delta.
CREATE OR REPLACE TEMP TABLE metrics AS
WITH deduped AS (
    SELECT DISTINCT ON (dedupe_key)
        dedupe_key,
        name,
        value,
        temporality,
        start_time,
        CASE WHEN coalesce(time_suspect, false) THEN received_at ELSE time END AS ts,
        user_key,
        plan,
        seat_type,
        session_id,
        attributes
    FROM read_json(getvariable('metrics_glob'), format = 'newline_delimited', columns = {
        dedupe_key: 'VARCHAR', name: 'VARCHAR', value: 'DOUBLE', temporality: 'VARCHAR',
        start_time: 'TIMESTAMP', time: 'TIMESTAMP', received_at: 'TIMESTAMP',
        time_suspect: 'BOOLEAN', user_key: 'VARCHAR', plan: 'VARCHAR',
        seat_type: 'VARCHAR', session_id: 'VARCHAR',
        attributes: 'MAP(VARCHAR, VARCHAR)'
    })
    ORDER BY dedupe_key, received_at
)
SELECT
    name,
    ts,
    CAST(ts + INTERVAL 330 MINUTE AS DATE) AS day_ist,
    user_key,
    plan,
    seat_type,
    attributes['type']     AS type,
    attributes['decision'] AS decision,
    CASE
        WHEN temporality <> 'cumulative' THEN value
        ELSE CASE
            WHEN prev IS NULL OR value < prev THEN value
            ELSE value - prev
        END
    END AS delta
FROM (
    SELECT *, lag(value) OVER (
        PARTITION BY name, user_key, session_id, CAST(attributes AS VARCHAR), start_time
        ORDER BY ts
    ) AS prev
    FROM deduped
);
