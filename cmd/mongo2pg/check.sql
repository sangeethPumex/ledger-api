-- One row per figure that differs between ledger.mongo_docs and the typed tables. No rows means they match.
WITH m AS (SELECT user_id u, collection c, coalesce(doc->'_id'->>'$oid', doc->>'_id') id, doc d FROM ledger.mongo_docs),
want(name, u, v) AS (
    SELECT c || ' rows', u, count(*)::numeric FROM m
    WHERE c IN ('accounts','categories','vendors','credit_cards','transactions','card_payments','emis','mandates','debts','budgets','funds','stocks','income',
                'daily_snapshots','ai_chats','nudges','nudge_mutes','wants','vehicles','vehicle_logs','jogger_lists','jogger_push','alerts','saved_views') GROUP BY c, u
    UNION ALL SELECT 'networth rows', u, count(*) FROM m WHERE c = 'networth' GROUP BY u
    UNION ALL SELECT 'transactions paise ' || (d->>'type'), u, sum((d->>'amount_paise')::numeric) FROM m WHERE c = 'transactions' GROUP BY d->>'type', u
    UNION ALL SELECT 'transactions owed', u, sum(coalesce((d->>'owed_paise')::numeric, 0) - coalesce((d->>'repaid_paise')::numeric, 0)) FROM m WHERE c = 'transactions' GROUP BY u
    UNION ALL SELECT 'accounts opening', u, sum((d->>'opening_balance_paise')::numeric) FROM m WHERE c = 'accounts' GROUP BY u
    UNION ALL SELECT 'emis amount', u, sum(round((d->>'amount')::numeric * 100)) FROM m WHERE c = 'emis' GROUP BY u
    UNION ALL SELECT 'emis balance', u, sum(round(coalesce((d->>'balance')::numeric, 0) * 100)) FROM m WHERE c = 'emis' GROUP BY u
    UNION ALL SELECT 'mandates paise', u, sum((d->>'amount_paise')::numeric) FROM m WHERE c = 'mandates' GROUP BY u
    UNION ALL SELECT 'debts paise', u, sum((d->>'amount_paise')::numeric) FROM m WHERE c = 'debts' GROUP BY u
    UNION ALL SELECT 'budgets paise', u, sum((d->>'limit_paise')::numeric) FROM m WHERE c = 'budgets' GROUP BY u
    UNION ALL SELECT 'funds invested', u, sum(round((d->>'invested')::numeric * 100)) FROM m WHERE c = 'funds' GROUP BY u
    UNION ALL SELECT 'funds units', u, sum((d->>'units')::numeric) FROM m WHERE c = 'funds' GROUP BY u
    UNION ALL SELECT 'stocks cost', u, sum((d->>'quantity')::numeric * (d->>'buyPrice')::numeric) FROM m WHERE c = 'stocks' GROUP BY u
    UNION ALL SELECT 'snapshots net worth', u, sum((d->>'net_worth')::numeric) FROM m WHERE c = 'daily_snapshots' GROUP BY u
    UNION ALL SELECT 'vehicle logs paise', u, sum((d->>'amount_paise')::numeric) FROM m WHERE c = 'vehicle_logs' GROUP BY u
    -- lists that became child tables
    UNION ALL SELECT 'vendor aliases', u, count(*) FROM m, jsonb_array_elements(pg_temp.arr(d->'aliases')) x WHERE c = 'vendors' GROUP BY u
    UNION ALL SELECT 'split paise', u, sum((x->>'paise')::numeric) FROM m, jsonb_array_elements(pg_temp.arr(d->'splits')) x WHERE c = 'transactions' GROUP BY u
    UNION ALL SELECT 'emi payments paise', u, sum(pg_temp.paise(x->'amount')) FROM m, jsonb_array_elements(pg_temp.arr(d->'payments')) x WHERE c = 'emis' GROUP BY u
    UNION ALL SELECT 'fund instalments paise', u, sum(pg_temp.paise(x->'amount')) FROM m, jsonb_array_elements(pg_temp.arr(d->'instalments')) x WHERE c = 'funds' GROUP BY u
    UNION ALL SELECT 'mandate payments', u, count(*) FROM m, jsonb_each(coalesce(d->'paid', '{}')) x WHERE c = 'mandates' GROUP BY u
    UNION ALL SELECT 'jogger items paise', u, sum(coalesce((x->>'est_paise')::numeric, 0)) FROM m, jsonb_array_elements(pg_temp.arr(d->'items')) x WHERE c = 'jogger_lists' GROUP BY u
    UNION ALL SELECT 'vehicle files', u, count(*) FROM m, jsonb_array_elements(pg_temp.arr(d->'docs')) x WHERE c = 'vehicles' GROUP BY u
    UNION ALL SELECT 'card payments paise', u, sum((d->>'amount_paise')::numeric) FROM m WHERE c = 'card_payments' GROUP BY u
    UNION ALL SELECT 'income paise', u, sum(pg_temp.paise(d->'amount')) FROM m WHERE c = 'income' GROUP BY u
    -- figures the app reports, worked out the way the MongoDB code did
    UNION ALL SELECT 'balance of ' || a.id, a.u, (a.d->>'opening_balance_paise')::numeric + coalesce(sum(CASE
                  WHEN t.d->>'direction' = 'credit' THEN (t.d->>'amount_paise')::numeric
                  WHEN t.d->>'direction' = 'debit' THEN -(t.d->>'amount_paise')::numeric
                  WHEN t.d->>'type' IN ('income', 'refund') THEN (t.d->>'amount_paise')::numeric
                  WHEN t.d->>'type' IN ('expense', 'atm', 'emi', 'card_bill_payment') THEN -(t.d->>'amount_paise')::numeric END), 0)
              FROM m a LEFT JOIN m t ON t.c = 'transactions' AND t.u = a.u AND pg_temp.id(t.d->'account_id') = a.id
                  AND coalesce(pg_temp.ts(t.d->'received_at'), pg_temp.ts(t.d->'occurred_at')) >= pg_temp.ts(a.d->'opening_at')
              WHERE a.c = 'accounts' GROUP BY a.u, a.id, a.d
    UNION ALL SELECT 'spend in ' || to_char(pg_temp.ts(d->'occurred_at') AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM'), u,
                  sum((d->>'amount_paise')::numeric - coalesce((d->>'owed_paise')::numeric, 0))
              FROM m WHERE c = 'transactions' AND d->>'type' IN ('expense', 'atm', 'emi') AND coalesce(d->>'direction', '') <> 'credit'
                  AND (d->>'amount_paise')::numeric > coalesce((d->>'owed_paise')::numeric, 0) GROUP BY 1, u
),
got(name, u, v) AS (
              SELECT 'accounts rows', user_id, count(*)::numeric FROM ledger.accounts GROUP BY user_id
    UNION ALL SELECT 'categories rows', user_id, count(*) FROM ledger.categories GROUP BY user_id
    UNION ALL SELECT 'vendors rows', user_id, count(*) FROM ledger.vendors GROUP BY user_id
    UNION ALL SELECT 'credit_cards rows', user_id, count(*) FROM ledger.credit_cards GROUP BY user_id
    UNION ALL SELECT 'transactions rows', user_id, count(*) FROM ledger.transactions GROUP BY user_id
    UNION ALL SELECT 'card_payments rows', user_id, count(*) FROM ledger.card_payments GROUP BY user_id
    UNION ALL SELECT 'emis rows', user_id, count(*) FROM ledger.emis GROUP BY user_id
    UNION ALL SELECT 'mandates rows', user_id, count(*) FROM ledger.mandates GROUP BY user_id
    UNION ALL SELECT 'debts rows', user_id, count(*) FROM ledger.debts GROUP BY user_id
    UNION ALL SELECT 'budgets rows', user_id, count(*) FROM ledger.budgets GROUP BY user_id
    UNION ALL SELECT 'funds rows', user_id, count(*) FROM ledger.funds GROUP BY user_id
    UNION ALL SELECT 'stocks rows', user_id, count(*) FROM ledger.stocks GROUP BY user_id
    UNION ALL SELECT 'income rows', user_id, count(*) FROM ledger.income GROUP BY user_id
    UNION ALL SELECT 'daily_snapshots rows', user_id, count(*) FROM ledger.daily_snapshots GROUP BY user_id
    UNION ALL SELECT 'ai_chats rows', user_id, count(*) FROM ledger.ai_chats GROUP BY user_id
    UNION ALL SELECT 'nudges rows', user_id, count(*) FROM ledger.nudges GROUP BY user_id
    UNION ALL SELECT 'nudge_mutes rows', user_id, count(*) FROM ledger.nudge_mutes GROUP BY user_id
    UNION ALL SELECT 'wants rows', user_id, count(*) FROM ledger.wants GROUP BY user_id
    UNION ALL SELECT 'vehicles rows', user_id, count(*) FROM ledger.vehicles GROUP BY user_id
    UNION ALL SELECT 'vehicle_logs rows', user_id, count(*) FROM ledger.vehicle_logs GROUP BY user_id
    UNION ALL SELECT 'jogger_lists rows', user_id, count(*) FROM ledger.jogger_lists GROUP BY user_id
    UNION ALL SELECT 'jogger_push rows', user_id, count(*) FROM ledger.jogger_push GROUP BY user_id
    UNION ALL SELECT 'alerts rows', user_id, count(*) FROM ledger.alerts GROUP BY user_id
    UNION ALL SELECT 'saved_views rows', user_id, count(*) FROM ledger.saved_views GROUP BY user_id
    UNION ALL SELECT 'networth rows', user_id, count(*) FROM ledger.networth_months GROUP BY user_id
    UNION ALL SELECT 'transactions paise ' || type, user_id, sum(amount_paise) FROM ledger.transactions GROUP BY type, user_id
    UNION ALL SELECT 'transactions owed', user_id, sum(owed_paise - repaid_paise) FROM ledger.transactions GROUP BY user_id
    UNION ALL SELECT 'accounts opening', user_id, sum(opening_balance_paise) FROM ledger.accounts GROUP BY user_id
    UNION ALL SELECT 'emis amount', user_id, sum(amount_paise) FROM ledger.emis GROUP BY user_id
    UNION ALL SELECT 'emis balance', user_id, sum(coalesce(balance_paise, 0)) FROM ledger.emis GROUP BY user_id
    UNION ALL SELECT 'mandates paise', user_id, sum(amount_paise) FROM ledger.mandates GROUP BY user_id
    UNION ALL SELECT 'debts paise', user_id, sum(amount_paise) FROM ledger.debts GROUP BY user_id
    UNION ALL SELECT 'budgets paise', user_id, sum(limit_paise) FROM ledger.budgets GROUP BY user_id
    UNION ALL SELECT 'funds invested', user_id, sum(invested_paise) FROM ledger.funds GROUP BY user_id
    UNION ALL SELECT 'funds units', user_id, sum(units) FROM ledger.funds GROUP BY user_id
    UNION ALL SELECT 'stocks cost', user_id, sum(quantity * buy_price) FROM ledger.stocks GROUP BY user_id
    UNION ALL SELECT 'snapshots net worth', user_id, sum(net_worth_paise) FROM ledger.daily_snapshots GROUP BY user_id
    UNION ALL SELECT 'vehicle logs paise', user_id, sum(amount_paise) FROM ledger.vehicle_logs GROUP BY user_id
    UNION ALL SELECT 'vendor aliases', user_id, count(*) FROM ledger.vendor_aliases GROUP BY user_id
    UNION ALL SELECT 'split paise', user_id, sum(paise) FROM ledger.transaction_splits GROUP BY user_id
    UNION ALL SELECT 'emi payments paise', user_id, sum(amount_paise) FROM ledger.emi_payments GROUP BY user_id
    UNION ALL SELECT 'fund instalments paise', user_id, sum(amount_paise) FROM ledger.fund_instalments GROUP BY user_id
    UNION ALL SELECT 'mandate payments', user_id, count(*) FROM ledger.mandate_payments GROUP BY user_id
    UNION ALL SELECT 'jogger items paise', user_id, sum(est_paise) FROM ledger.jogger_items GROUP BY user_id
    UNION ALL SELECT 'vehicle files', user_id, count(*) FROM ledger.vehicle_docs GROUP BY user_id
    UNION ALL SELECT 'card payments paise', user_id, sum(amount_paise) FROM ledger.card_payments GROUP BY user_id
    UNION ALL SELECT 'income paise', user_id, sum(amount_paise) FROM ledger.income GROUP BY user_id
    UNION ALL SELECT 'balance of ' || a.id, a.user_id, a.opening_balance_paise + coalesce(sum(t.signed_paise), 0)
              FROM ledger.accounts a LEFT JOIN ledger.transactions t ON t.user_id = a.user_id AND t.account_id = a.id AND t.received_at >= a.opening_at
              GROUP BY a.user_id, a.id
    UNION ALL SELECT 'spend in ' || to_char(occurred_at AT TIME ZONE 'Asia/Kolkata', 'YYYY-MM'), user_id, sum(paise) FROM ledger.spend GROUP BY 1, user_id
)
SELECT name, u AS user_id, coalesce(want.v::text, '-') AS mongo, coalesce(got.v::text, '-') AS postgres
FROM want FULL JOIN got USING (name, u)
WHERE want.v IS DISTINCT FROM got.v AND u IN (SELECT m.u FROM m) -- people who live only in Postgres have nothing to match
ORDER BY 1, 2
