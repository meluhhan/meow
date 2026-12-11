-- insights.sql: per-person daily numbers and usage-quality insights.
--
-- Expects the temp tables from load.sql and the variable days (how many
-- IST days back, including today, the summary covers).
--
-- Cost comes from api_request events (exact micro-dollars per request).
-- The metric claude_code.cost.usage is used only as a cross-check.

-- Thresholds, kept in one place so they are easy to tune.
CREATE OR REPLACE TEMP MACRO light_session_max_output() AS 1000;  -- output tokens
CREATE OR REPLACE TEMP MACRO light_session_max_requests() AS 3;
CREATE OR REPLACE TEMP MACRO usd(micros) AS round(micros / 1e6, 4);
CREATE OR REPLACE TEMP MACRO pct(part, whole) AS
    CASE WHEN whole > 0 THEN round(100.0 * part / whole, 1) END;

-- One row per person per IST day.
CREATE OR REPLACE TEMP TABLE user_daily AS
WITH req AS (
    SELECT
        user_key, day_ist,
        count(*)                                             AS requests,
        sum(cost_micros)                                     AS cost_micros,
        sum(cost_micros) FILTER (WHERE model_family = 'opus')   AS opus_micros,
        sum(cost_micros) FILTER (WHERE model_family = 'sonnet') AS sonnet_micros,
        sum(cost_micros) FILTER (WHERE model_family = 'haiku')  AS haiku_micros,
        sum(input_tokens)                                    AS input_tokens,
        sum(output_tokens)                                   AS output_tokens,
        sum(cache_read_tokens)                               AS cache_read_tokens,
        sum(cache_creation_tokens)                           AS cache_creation_tokens,
        any_value(plan)                                      AS plan,
        any_value(seat_type)                                 AS seat_type,
        max(cc_version)                                      AS cc_version
    FROM events
    WHERE name = 'api_request'
    GROUP BY ALL
),
other_events AS (
    SELECT
        user_key, day_ist,
        count(*) FILTER (WHERE name = 'api_error')                       AS api_errors,
        count(*) FILTER (WHERE name = 'api_error' AND status_code = 429) AS rate_limited,
        count(*) FILTER (WHERE name = 'user_prompt')                     AS prompts,
        count(*) FILTER (WHERE name = 'tool_result' AND success = 'false') AS tool_failures,
        count(*) FILTER (WHERE name = 'tool_decision' AND decision = 'reject') AS tool_denials
    FROM events
    GROUP BY ALL
),
m AS (
    SELECT
        user_key, day_ist,
        sum(delta) FILTER (WHERE name = 'claude_code.session.count')             AS sessions,
        sum(delta) FILTER (WHERE name = 'claude_code.commit.count')              AS commits,
        sum(delta) FILTER (WHERE name = 'claude_code.pull_request.count')        AS prs,
        sum(delta) FILTER (WHERE name = 'claude_code.lines_of_code.count' AND type = 'added')   AS lines_added,
        sum(delta) FILTER (WHERE name = 'claude_code.lines_of_code.count' AND type = 'removed') AS lines_removed,
        sum(delta) FILTER (WHERE name = 'claude_code.code_edit_tool.decision' AND decision = 'accept') AS edits_accepted,
        sum(delta) FILTER (WHERE name = 'claude_code.code_edit_tool.decision' AND decision = 'reject') AS edits_rejected,
        sum(delta) FILTER (WHERE name = 'claude_code.active_time.total' AND type = 'user') AS active_user_s,
        sum(delta) FILTER (WHERE name = 'claude_code.active_time.total' AND type = 'cli')  AS active_cli_s,
        sum(delta) FILTER (WHERE name = 'claude_code.cost.usage')                AS metric_cost_usd,
        any_value(plan)      AS plan,
        any_value(seat_type) AS seat_type
    FROM metrics
    GROUP BY ALL
)
SELECT
    user_key,
    day_ist,
    coalesce(req.plan, m.plan)           AS plan,
    coalesce(req.seat_type, m.seat_type) AS seat_type,
    req.cc_version,
    coalesce(m.sessions, 0)::BIGINT      AS sessions,
    coalesce(o.prompts, 0)               AS prompts,
    coalesce(req.requests, 0)            AS requests,
    coalesce(req.cost_micros, 0)         AS cost_micros,
    coalesce(req.opus_micros, 0)         AS opus_micros,
    coalesce(req.sonnet_micros, 0)       AS sonnet_micros,
    coalesce(req.haiku_micros, 0)        AS haiku_micros,
    coalesce(req.input_tokens, 0)        AS input_tokens,
    coalesce(req.output_tokens, 0)       AS output_tokens,
    coalesce(req.cache_read_tokens, 0)   AS cache_read_tokens,
    coalesce(req.cache_creation_tokens, 0) AS cache_creation_tokens,
    coalesce(m.commits, 0)::BIGINT       AS commits,
    coalesce(m.prs, 0)::BIGINT           AS prs,
    coalesce(m.lines_added, 0)::BIGINT   AS lines_added,
    coalesce(m.lines_removed, 0)::BIGINT AS lines_removed,
    coalesce(m.edits_accepted, 0)::BIGINT AS edits_accepted,
    coalesce(m.edits_rejected, 0)::BIGINT AS edits_rejected,
    coalesce(m.active_user_s, 0)         AS active_user_s,
    coalesce(m.active_cli_s, 0)          AS active_cli_s,
    coalesce(o.api_errors, 0)            AS api_errors,
    coalesce(o.rate_limited, 0)          AS rate_limited,
    coalesce(o.tool_failures, 0)         AS tool_failures,
    coalesce(o.tool_denials, 0)          AS tool_denials,
    m.metric_cost_usd
FROM req
FULL JOIN m USING (user_key, day_ist)
FULL JOIN other_events o USING (user_key, day_ist);

-- Days in the reporting window.
CREATE OR REPLACE TEMP TABLE window_days AS
SELECT CAST(epoch_ms(epoch_ms(now())) + INTERVAL 330 MINUTE AS DATE) - (getvariable('days') - 1) AS since;

-- Sessions in the window, to judge model fit and context size per session.
CREATE OR REPLACE TEMP TABLE sessions AS
SELECT
    user_key,
    session_id,
    count(*)                         AS requests,
    sum(output_tokens)               AS output_tokens,
    sum(cost_micros)                 AS cost_micros,
    arg_max(model_family, cost_micros) AS main_family,
    -- The first main-thread request shows how much context a session
    -- starts with: system prompt, tools, MCP servers, memory files.
    arg_min(cache_creation_tokens + cache_read_tokens + input_tokens, ts)
        FILTER (WHERE coalesce(query_source, '') NOT IN ('generate_session_title')) AS start_context_tokens
FROM events, window_days
WHERE name = 'api_request' AND session_id IS NOT NULL AND day_ist >= since
GROUP BY ALL;

-- One row per person for the window, with insight measures.
CREATE OR REPLACE TEMP TABLE user_insights AS
WITH d AS (
    SELECT user_key,
        any_value(plan) AS plan, any_value(seat_type) AS seat_type, max(cc_version) AS cc_version,
        count(*) FILTER (WHERE requests > 0) AS active_days,
        sum(sessions) AS sessions, sum(requests) AS requests,
        sum(cost_micros) AS cost_micros, sum(opus_micros) AS opus_micros,
        sum(sonnet_micros) AS sonnet_micros, sum(haiku_micros) AS haiku_micros,
        sum(input_tokens) AS input_tokens, sum(output_tokens) AS output_tokens,
        sum(cache_read_tokens) AS cache_read_tokens, sum(cache_creation_tokens) AS cache_creation_tokens,
        sum(commits) AS commits, sum(prs) AS prs,
        sum(lines_added) AS lines_added, sum(lines_removed) AS lines_removed,
        sum(edits_accepted) AS edits_accepted, sum(edits_rejected) AS edits_rejected,
        sum(active_user_s) AS active_user_s, sum(active_cli_s) AS active_cli_s,
        sum(api_errors) AS api_errors, sum(rate_limited) AS rate_limited,
        sum(tool_failures) AS tool_failures, sum(tool_denials) AS tool_denials
    FROM user_daily, window_days
    WHERE day_ist >= since
    GROUP BY user_key
),
s AS (
    SELECT user_key,
        count(*) AS session_count,
        sum(cost_micros) FILTER (
            WHERE main_family = 'opus'
              AND output_tokens <= light_session_max_output()
              AND requests <= light_session_max_requests()
        ) AS opus_light_micros,
        count(*) FILTER (
            WHERE main_family = 'opus'
              AND output_tokens <= light_session_max_output()
              AND requests <= light_session_max_requests()
        ) AS opus_light_sessions,
        round(median(start_context_tokens)) AS median_start_context_tokens
    FROM sessions
    GROUP BY user_key
)
SELECT
    d.*,
    coalesce(s.opus_light_sessions, 0) AS opus_light_sessions,
    coalesce(s.opus_light_micros, 0)   AS opus_light_micros,
    s.median_start_context_tokens,
    pct(d.cache_read_tokens, d.cache_read_tokens + d.cache_creation_tokens + d.input_tokens) AS cache_hit_pct,
    pct(d.edits_accepted, d.edits_accepted + d.edits_rejected)                              AS accept_pct,
    pct(d.opus_micros, d.cost_micros)                                                       AS opus_cost_pct,
    pct(d.api_errors, d.requests)                                                           AS error_pct,
    CASE WHEN d.commits > 0 THEN usd(d.cost_micros / d.commits) END                         AS usd_per_commit,
    CASE WHEN d.prs > 0 THEN usd(d.cost_micros / d.prs) END                                 AS usd_per_pr
FROM d
LEFT JOIN s USING (user_key);
