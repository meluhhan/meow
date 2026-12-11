-- report.sql: print the report. Expects the tables from insights.sql.
-- Cost is the API-equivalent price, not an invoice: Team seats are flat-rate.

.print '== Per person (window) =='
SELECT
    user_key                         AS person,
    plan || '/' || seat_type         AS seat,
    active_days                      AS days,
    sessions,
    requests,
    usd(cost_micros)                 AS cost_usd,
    opus_cost_pct                    AS opus_pct,
    commits,
    prs,
    lines_added                      AS lines_add,
    accept_pct,
    usd_per_commit,
    usd_per_pr,
    round(active_user_s / 60, 1)     AS you_min,
    round(active_cli_s / 60, 1)      AS claude_min
FROM user_insights
ORDER BY cost_micros DESC;

.print ''
.print '== Usage quality =='
SELECT
    user_key                         AS person,
    cache_hit_pct,
    median_start_context_tokens      AS start_context,
    opus_light_sessions,
    usd(opus_light_micros)           AS opus_light_usd,
    error_pct,
    rate_limited,
    tool_denials,
    tool_failures,
    cc_version
FROM user_insights
ORDER BY cost_micros DESC;

.print ''
.print '== Tips =='
SELECT person, tip FROM (
    SELECT user_key AS person, 1 AS ord,
        'Opus used for ' || opus_light_sessions || ' light session(s) costing $' || usd(opus_light_micros)
        || ': quick questions and small edits run fine on Sonnet or Haiku.' AS tip
    FROM user_insights WHERE opus_light_sessions > 0
    UNION ALL
    SELECT user_key, 2,
        'Sessions start with ~' || median_start_context_tokens::BIGINT
        || ' tokens of context. Disable unused MCP servers and plugins to cut every session''s cost.'
    FROM user_insights WHERE median_start_context_tokens > 30000
    UNION ALL
    SELECT user_key, 3,
        'Cache hit rate is ' || cache_hit_pct
        || '%. Keep one session per task instead of restarting often, so context is reused.'
    FROM user_insights WHERE cache_hit_pct < 60 AND requests >= 10
    UNION ALL
    SELECT user_key, 4,
        'Hit the rate limit ' || rate_limited || ' time(s): this seat may be too small for the workload.'
    FROM user_insights WHERE rate_limited > 0
    UNION ALL
    SELECT user_key, 5,
        'Only ' || accept_pct || '% of suggested edits accepted: give more precise instructions or smaller tasks.'
    FROM user_insights WHERE accept_pct < 70 AND edits_accepted + edits_rejected >= 5
    UNION ALL
    SELECT user_key, 6,
        tool_denials || ' tool call(s) were blocked by permissions: Claude retried or gave up. '
        || 'Allow safe, routine commands in settings so work is not stalled.'
    FROM user_insights WHERE tool_denials > 0
)
ORDER BY person, ord;

.print ''
.print '== Daily =='
SELECT
    day_ist, user_key AS person, sessions, requests, usd(cost_micros) AS cost_usd,
    usd(opus_micros) AS opus_usd, usd(sonnet_micros) AS sonnet_usd, usd(haiku_micros) AS haiku_usd,
    commits, prs, lines_added AS lines_add, edits_accepted AS ok_edits, edits_rejected AS rejected
FROM user_daily, window_days
WHERE day_ist >= since
ORDER BY day_ist DESC, cost_micros DESC;

.print ''
.print '== Data checks =='
SELECT
    (SELECT count(*) FROM events)                                    AS event_rows,
    (SELECT count(*) FROM metrics)                                   AS metric_rows,
    (SELECT count(*) FROM events WHERE time_suspect)                 AS suspect_times,
    (SELECT count(*) FROM events WHERE user_key = 'unknown')         AS unknown_user_events,
    -- Event cost and metric cost come from the same requests; a large gap
    -- means data was lost in transit.
    (SELECT usd(sum(cost_micros)) FROM user_daily)                   AS event_cost_usd,
    (SELECT round(sum(metric_cost_usd), 4) FROM user_daily)          AS metric_cost_usd;
