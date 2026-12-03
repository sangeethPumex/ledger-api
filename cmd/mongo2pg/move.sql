-- Fills the typed tables from ledger.mongo_docs. Runs inside mongo2pg's transaction; the helpers live in pg_temp.
-- OR REPLACE: a pooled connection can hand back a session that has run this before.
CREATE OR REPLACE FUNCTION pg_temp.id(j jsonb) RETURNS text LANGUAGE sql IMMUTABLE AS
$$ SELECT nullif(CASE jsonb_typeof(j) WHEN 'object' THEN j->>'$oid' ELSE j #>> '{}' END, '') $$;
CREATE OR REPLACE FUNCTION pg_temp.ts(j jsonb) RETURNS timestamptz LANGUAGE sql STABLE AS
$$ SELECT CASE jsonb_typeof(j->'$date') WHEN 'string' THEN (j->>'$date')::timestamptz
               WHEN 'object' THEN to_timestamp((j->'$date'->>'$numberLong')::numeric / 1000) END $$;
CREATE OR REPLACE FUNCTION pg_temp.paise(j jsonb) RETURNS bigint LANGUAGE sql IMMUTABLE AS
$$ SELECT round((j #>> '{}')::numeric * 100)::bigint $$;
CREATE OR REPLACE FUNCTION pg_temp.arr(j jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS
$$ SELECT CASE WHEN jsonb_typeof(j) = 'array' THEN j ELSE '[]'::jsonb END $$;
CREATE OR REPLACE FUNCTION pg_temp.day(s text) RETURNS date LANGUAGE sql STABLE AS $$ SELECT nullif(s, '')::date $$;

CREATE OR REPLACE TEMP VIEW m AS SELECT user_id u, collection c, coalesce(doc->'_id'->>'$oid', doc->>'_id') id, doc d FROM ledger.mongo_docs;

INSERT INTO ledger.accounts (user_id, id, name, bank, last4, opening_balance_paise, opening_at, created_at)
SELECT u, id, d->>'name', d->>'bank', coalesce(d->>'last4', ''), coalesce((d->>'opening_balance_paise')::bigint, 0), pg_temp.ts(d->'opening_at'), coalesce(pg_temp.ts(d->'created_at'), now())
FROM m WHERE c = 'accounts';

INSERT INTO ledger.categories (user_id, id, name, icon)
SELECT u, id, d->>'name', coalesce(d->>'icon', '') FROM m WHERE c = 'categories';

INSERT INTO ledger.vendors (user_id, id, name, category_id)
SELECT u, id, d->>'name', pg_temp.id(d->'category_id') FROM m WHERE c = 'vendors';
INSERT INTO ledger.vendor_aliases (user_id, vendor_id, alias, position)
SELECT u, id, a.v, a.n FROM m, jsonb_array_elements_text(pg_temp.arr(d->'aliases')) WITH ORDINALITY a(v, n) WHERE c = 'vendors';

-- One statement: shared_with points inside the same insert.
INSERT INTO ledger.credit_cards (user_id, id, name, kind, bank, last4, network, limit_paise, billing_day, due_day, apr, outstanding_paise, outstanding_at, shared_with, created_at)
SELECT u, id, d->>'name', coalesce(d->>'kind', ''), coalesce(d->>'bank', ''), coalesce(d->>'last4', ''), coalesce(d->>'network', ''),
       coalesce((d->>'limit_paise')::bigint, 0), coalesce((d->>'billing_day')::int, 0), coalesce((d->>'due_day')::int, 0), coalesce((d->>'apr')::numeric, 0),
       (d->>'outstanding_paise')::bigint, pg_temp.ts(d->'outstanding_at'), pg_temp.id(d->'shared_with'), coalesce(pg_temp.ts(d->'created_at'), now())
FROM m WHERE c = 'credit_cards';

INSERT INTO ledger.transactions (user_id, id, raw_id, type, amount_paise, occurred_at, received_at, bank, account_last4, direction, account_id, card_id, ref, raw_vendor, note, upi_id,
    vendor_id, category_id, paid_card_id, type_before, category_set, owed_from, owed_paise, repaid_paise, needs_review, review_reason, suggested_category_id, model, prompt_version, created_at)
SELECT u, id, pg_temp.id(d->'raw_id'), d->>'type', (d->>'amount_paise')::bigint, pg_temp.ts(d->'occurred_at'), coalesce(pg_temp.ts(d->'received_at'), pg_temp.ts(d->'occurred_at')),
       coalesce(d->>'bank', ''), coalesce(d->>'account_last4', ''), coalesce(d->>'direction', ''), pg_temp.id(d->'account_id'), pg_temp.id(d->'card_id'),
       coalesce(d->>'ref', ''), coalesce(d->>'raw_vendor', ''), coalesce(d->>'note', ''), coalesce(d->>'upi_id', ''),
       pg_temp.id(d->'vendor_id'), pg_temp.id(d->'category_id'), pg_temp.id(d->'paid_card_id'), coalesce(d->>'type_before', ''), coalesce((d->>'category_set')::boolean, false),
       coalesce(d->>'owed_from', ''), coalesce((d->>'owed_paise')::bigint, 0), coalesce((d->>'repaid_paise')::bigint, 0),
       coalesce((d->>'needs_review')::boolean, false), coalesce(d->>'review_reason', ''), pg_temp.id(d->'suggested_category_id'),
       coalesce(d->>'model', ''), coalesce(d->>'prompt_version', ''), coalesce(pg_temp.ts(d->'created_at'), now())
FROM m WHERE c = 'transactions';
INSERT INTO ledger.transaction_splits (user_id, transaction_id, position, category_id, paise)
SELECT u, id, s.n, pg_temp.id(s.v->'category_id'), (s.v->>'paise')::bigint
FROM m, jsonb_array_elements(pg_temp.arr(d->'splits')) WITH ORDINALITY s(v, n) WHERE c = 'transactions';

INSERT INTO ledger.card_payments (user_id, id, card_id, amount_paise, paid_at, account_id, note, adjusted_paise, created_at)
SELECT u, id, pg_temp.id(d->'card_id'), (d->>'amount_paise')::bigint, pg_temp.ts(d->'paid_at'), pg_temp.id(d->'account_id'), coalesce(d->>'note', ''),
       coalesce((d->>'adjusted_paise')::bigint, 0), coalesce(pg_temp.ts(d->'created_at'), now())
FROM m WHERE c = 'card_payments';

INSERT INTO ledger.emis (user_id, id, name, kind, amount_paise, due_day, total, paid, rate, balance_paise, original_paise, card_id, rate_type)
SELECT u, id, d->>'name', coalesce(d->>'kind', ''), pg_temp.paise(d->'amount'), coalesce((d->>'dueDay')::int, 0), coalesce((d->>'total')::int, 0), coalesce((d->>'paid')::int, 0),
       (d->>'rate')::numeric, pg_temp.paise(d->'balance'), pg_temp.paise(d->'original'), pg_temp.id(d->'cardId'), coalesce(d->>'rateType', '')
FROM m WHERE c = 'emis';
INSERT INTO ledger.emi_payments (user_id, emi_id, id, position, paid_at, kind, amount_paise, principal_paise, interest_paise, fees_paise, reduced_paise)
SELECT u, id, p.v->>'id', p.n, (p.v->>'date')::timestamptz, p.v->>'kind', pg_temp.paise(p.v->'amount'), pg_temp.paise(p.v->'principal'),
       pg_temp.paise(p.v->'interest'), pg_temp.paise(p.v->'fees'), pg_temp.paise(p.v->'reduced')
FROM m, jsonb_array_elements(pg_temp.arr(d->'payments')) WITH ORDINALITY p(v, n) WHERE c = 'emis';
INSERT INTO ledger.emi_rates (user_id, emi_id, position, from_day, rate)
SELECT u, id, r.n, pg_temp.day(r.v->>'from'), (r.v->>'rate')::numeric
FROM m, jsonb_array_elements(pg_temp.arr(d->'rates')) WITH ORDINALITY r(v, n) WHERE c = 'emis';
INSERT INTO ledger.emi_periods (user_id, emi_id, position, from_day, to_day, interest_paise, emi_paise, extra_paise, principal_paise, closing_paise)
SELECT u, id, p.n, (p.v->>'from')::date, (p.v->>'to')::date, pg_temp.paise(p.v->'interest'), pg_temp.paise(p.v->'emi'), pg_temp.paise(p.v->'extra'),
       pg_temp.paise(p.v->'principal'), pg_temp.paise(p.v->'closing')
FROM m, jsonb_array_elements(pg_temp.arr(d->'ledger')) WITH ORDINALITY p(v, n) WHERE c = 'emis';

INSERT INTO ledger.mandates (user_id, id, name, amount_paise, frequency, next_due, account_id, category_id, created_at)
SELECT u, id, d->>'name', (d->>'amount_paise')::bigint, d->>'frequency', (pg_temp.ts(d->'next_due') AT TIME ZONE 'Asia/Kolkata')::date,
       pg_temp.id(d->'account_id'), pg_temp.id(d->'category_id'), coalesce(pg_temp.ts(d->'created_at'), now())
FROM m WHERE c = 'mandates';
INSERT INTO ledger.mandate_payments (user_id, mandate_id, due_day, transaction_id)
SELECT u, id, p.key::date, pg_temp.id(p.value) FROM m, jsonb_each(coalesce(d->'paid', '{}')) p WHERE c = 'mandates';

INSERT INTO ledger.debts (user_id, id, person, group_name, source, note, amount_paise, paid_at, created_at)
SELECT u, id, d->>'person', coalesce(d->>'group', ''), coalesce(d->>'source', ''), coalesce(d->>'note', ''), (d->>'amount_paise')::bigint,
       pg_temp.ts(d->'paid_at'), coalesce(pg_temp.ts(d->'created_at'), now())
FROM m WHERE c = 'debts';

INSERT INTO ledger.budgets (user_id, id, category_id, limit_paise)
SELECT u, id, pg_temp.id(d->'category_id'), (d->>'limit_paise')::bigint FROM m WHERE c = 'budgets';

INSERT INTO ledger.funds (user_id, id, code, name, fund_house, platform, account_id, type, membership, units, avg_nav, invested_paise, nav, nav_date,
    sip_amount_paise, sip_day, sip_status, status, joined_on, exited_on, proceeds_paise)
SELECT u, id, (d->>'code')::bigint, d->>'name', coalesce(d->>'fundHouse', ''), coalesce(d->>'platform', ''), pg_temp.id(d->'accountId'), d->>'type', d->>'membership',
       coalesce((d->>'units')::numeric, 0), coalesce((d->>'avgNav')::numeric, 0), coalesce(pg_temp.paise(d->'invested'), 0), (d->>'nav')::numeric, pg_temp.day(d->>'navDate'),
       pg_temp.paise(d->'sip'->'amount'), (d->'sip'->>'day')::int, coalesce(d->'sip'->>'status', ''), coalesce(d->>'status', ''),
       pg_temp.day(d->>'joinedAt'), pg_temp.day(d->>'exitedAt'), pg_temp.paise(d->'proceeds')
FROM m WHERE c = 'funds';
INSERT INTO ledger.fund_instalments (user_id, fund_id, position, day, amount_paise)
SELECT u, id, i.n, (i.v->>'date')::date, pg_temp.paise(i.v->'amount')
FROM m, jsonb_array_elements(pg_temp.arr(d->'instalments')) WITH ORDINALITY i(v, n) WHERE c = 'funds';
INSERT INTO ledger.genius_sips (user_id, amount_paise, day, status, account_id)
SELECT u, pg_temp.paise(d->'sip'->'sip'->'amount'), (d->'sip'->'sip'->>'day')::int, coalesce(d->'sip'->'sip'->>'status', ''), pg_temp.id(d->'sip'->'accountId')
FROM m WHERE c = 'fund_settings' AND id = 'genius' AND jsonb_typeof(d->'sip') = 'object';
INSERT INTO ledger.sip_changes (user_id, fund_id, position, day, from_paise, to_paise)
SELECT u, CASE WHEN c = 'funds' THEN id END, x.n, (x.v->>'date')::date, pg_temp.paise(x.v->'from'), pg_temp.paise(x.v->'to')
FROM m, jsonb_array_elements(pg_temp.arr(CASE c WHEN 'funds' THEN d->'sip'->'changes' ELSE d->'sip'->'sip'->'changes' END)) WITH ORDINALITY x(v, n)
WHERE c IN ('funds', 'fund_settings');

INSERT INTO ledger.stocks (user_id, id, symbol, quantity, buy_price, buy_date, platform)
SELECT u, id, d->>'symbol', (d->>'quantity')::numeric, (d->>'buyPrice')::numeric, pg_temp.day(d->>'buyDate'), coalesce(d->>'platform', '') FROM m WHERE c = 'stocks';
INSERT INTO ledger.stock_quotes AS q (symbol, name, domain, domain_tried, price, prev_close, fetched_at)
SELECT DISTINCT ON (id) id, coalesce(d->>'name', ''), coalesce(d->>'domain', ''), coalesce((d->>'domainTried')::boolean, false),
       coalesce((d->>'price')::numeric, 0), coalesce((d->>'prevClose')::numeric, 0), pg_temp.ts(d->'fetchedAt')
FROM m WHERE c = 'stock_quotes' ORDER BY id, pg_temp.ts(d->'fetchedAt') DESC
ON CONFLICT (symbol) DO UPDATE SET name = EXCLUDED.name, domain = EXCLUDED.domain, domain_tried = EXCLUDED.domain_tried,
    price = EXCLUDED.price, prev_close = EXCLUDED.prev_close, fetched_at = EXCLUDED.fetched_at
WHERE q.fetched_at < EXCLUDED.fetched_at;

INSERT INTO ledger.portfolio_targets (user_id, equity, debt, gold, cash)
SELECT u, coalesce((t->>'equity')::numeric, 0), coalesce((t->>'debt')::numeric, 0), coalesce((t->>'gold')::numeric, 0), coalesce((t->>'cash')::numeric, 0)
FROM (SELECT u, coalesce(d->'target', d) t FROM m WHERE c = 'portfolio_settings' AND id = 'target') x;

INSERT INTO ledger.income (user_id, id, day, kind, source, amount_paise)
SELECT u, id, (d->>'date')::date, d->>'kind', coalesce(d->>'source', ''), pg_temp.paise(d->'amount') FROM m WHERE c = 'income';

INSERT INTO ledger.profiles (user_id, salary_paise, salary_day, sip_paise, fixed_monthly_paise, buffer_target_paise, mf_invested_paise, mf_current_paise,
    stocks_invested_paise, stocks_current_paise, other_invested_paise, other_current_paise, goals, prior_month, prior_spent_paise, prior_income_paise, memory, updated_at)
SELECT u, coalesce(pg_temp.paise(d->'salary'), 0), coalesce((d->>'salaryDay')::int, 1), coalesce(pg_temp.paise(d->'sip'), 0), coalesce(pg_temp.paise(d->'fixedMonthly'), 0),
       coalesce(pg_temp.paise(d->'bufferTarget'), 0), coalesce(pg_temp.paise(d->'mf'->'invested'), 0), coalesce(pg_temp.paise(d->'mf'->'current'), 0),
       coalesce(pg_temp.paise(d->'stocks'->'invested'), 0), coalesce(pg_temp.paise(d->'stocks'->'current'), 0),
       coalesce(pg_temp.paise(d->'other'->'invested'), 0), coalesce(pg_temp.paise(d->'other'->'current'), 0),
       coalesce(d->>'goals', ''), coalesce(d->'prior'->>'ym', ''), coalesce(pg_temp.paise(d->'prior'->'spent'), 0), coalesce(pg_temp.paise(d->'prior'->'income'), 0),
       ARRAY(SELECT jsonb_array_elements_text(pg_temp.arr(d->'memory'))), pg_temp.ts(d->'updatedAt')
FROM m WHERE c = 'profile' AND id = 'me';

INSERT INTO ledger.daily_snapshots (user_id, day, cash_paise, stocks_invested_paise, stocks_value_paise, mf_invested_paise, mf_value_paise, other_invested_paise, other_value_paise,
    invested_paise, investments_paise, net_worth_paise, owed_paise, card_used_paise, spent_paise, spent_month_paise, spend_txns, income_paise, card_payments_paise, valuation, source, updated_at)
SELECT u, id::date, (d->>'cash')::bigint,
       coalesce((d->'stocks'->>'invested')::bigint, 0), coalesce((d->'stocks'->>'value')::bigint, 0),
       coalesce((d->'mf'->>'invested')::bigint, 0), coalesce((d->'mf'->>'value')::bigint, 0),
       coalesce((d->'other'->>'invested')::bigint, 0), coalesce((d->'other'->>'value')::bigint, 0),
       coalesce((d->>'invested')::bigint, 0), coalesce((d->>'investments')::bigint, 0), (d->>'net_worth')::bigint,
       (d->>'owed')::bigint, (d->>'card_used')::bigint, coalesce((d->>'spent')::bigint, 0), coalesce((d->>'spent_month')::bigint, 0),
       coalesce((d->>'spend_txns')::int, 0), coalesce((d->>'income')::bigint, 0), coalesce((d->>'card_payments')::bigint, 0),
       d->>'valuation', d->>'source', coalesce(pg_temp.ts(d->'updated_at'), now())
FROM m WHERE c = 'daily_snapshots';
INSERT INTO ledger.snapshot_accounts (user_id, day, account_id, position, name, bank, last4, paise)
SELECT u, id::date, pg_temp.id(a.v->'id'), a.n, a.v->>'name', a.v->>'bank', coalesce(a.v->>'last4', ''), (a.v->>'paise')::bigint
FROM m, jsonb_array_elements(pg_temp.arr(d->'accounts')) WITH ORDINALITY a(v, n) WHERE c = 'daily_snapshots';

INSERT INTO ledger.networth_months (user_id, month, recorded_on, net_worth_paise, owed_paise, cash_paise, investments_paise)
SELECT u, (id || '-01')::date, (d->>'date')::date, (d->>'net_worth')::bigint, (d->>'owed')::bigint, (d->>'cash')::bigint, (d->>'investments')::bigint FROM m WHERE c = 'networth';

INSERT INTO ledger.ai_chats (user_id, id, title, messages, created_at, updated_at)
SELECT u, id, coalesce(d->>'title', ''), pg_temp.arr(d->'messages'), pg_temp.ts(d->'createdAt'), pg_temp.ts(d->'updatedAt') FROM m WHERE c = 'ai_chats';

INSERT INTO ledger.copilot_settings (user_id, mode) SELECT u, d->>'key' FROM m WHERE c = 'copilot_settings' AND id = 'mode';

INSERT INTO ledger.nudges (user_id, id, kind, title, body, tone, action_label, action_href, ref, stake_paise, state, snoozed_until, created_at)
SELECT u, id, d->>'kind', d->>'title', d->>'body', d->>'tone', coalesce(d->>'action_label', ''), coalesce(d->>'action_href', ''), coalesce(d->>'ref', ''),
       coalesce((d->>'stake_paise')::bigint, 0), d->>'state', pg_temp.ts(d->'snoozed_until'), pg_temp.ts(d->'created_at')
FROM m WHERE c = 'nudges';
INSERT INTO ledger.nudge_mutes (user_id, kind, enabled) SELECT u, id, coalesce((d->>'enabled')::boolean, false) FROM m WHERE c = 'nudge_mutes';

INSERT INTO ledger.wants (user_id, id, name, amount_paise, need, uses, link, remind_at, status, bought_at, glad, created_at)
SELECT u, id, d->>'name', (d->>'amount_paise')::bigint, coalesce((d->>'need')::boolean, false), coalesce((d->>'uses')::int, 0), coalesce(d->>'link', ''),
       pg_temp.ts(d->'remind_at'), d->>'status', pg_temp.ts(d->'bought_at'), (d->>'glad')::boolean, pg_temp.ts(d->'created_at')
FROM m WHERE c = 'wants';

INSERT INTO ledger.vehicles (user_id, id, kind, name, make, model, year, plate, fuel, tank_litres, claimed_kmpl, odometer_km, insurance_type, insurer, policy_no, insurance_expires,
    premium_paise, idv_paise, puc_expires, service_km, service_months, bought_on, service_planned, photo, reminded, created_at)
SELECT u, id, d->>'kind', d->>'name', coalesce(d->>'make', ''), coalesce(d->>'model', ''), coalesce((d->>'year')::int, 0), coalesce(d->>'plate', ''), d->>'fuel',
       coalesce((d->>'tank_litres')::numeric, 0), coalesce((d->>'claimed_kmpl')::numeric, 0), coalesce((d->>'odometer_km')::int, 0),
       coalesce(d->'insurance'->>'type', ''), coalesce(d->'insurance'->>'insurer', ''), coalesce(d->'insurance'->>'policy_no', ''), pg_temp.day(d->'insurance'->>'expires'),
       coalesce((d->'insurance'->>'premium_paise')::bigint, 0), coalesce((d->'insurance'->>'idv_paise')::bigint, 0), pg_temp.day(d->>'puc_expires'),
       coalesce((d->>'service_km')::int, 0), coalesce((d->>'service_months')::int, 0), pg_temp.day(d->>'bought_on'), pg_temp.day(d->>'service_planned'),
       coalesce(d->>'photo', ''), ARRAY(SELECT jsonb_array_elements_text(pg_temp.arr(d->'reminded'))), coalesce(pg_temp.ts(d->'created_at'), now())
FROM m WHERE c = 'vehicles';
INSERT INTO ledger.vehicle_docs (user_id, vehicle_id, id, kind, name, object_key, content_type, size_bytes, uploaded_at)
SELECT u, id, pg_temp.id(x->'_id'), x->>'kind', x->>'name', x->>'key', x->>'type', (x->>'size')::bigint, pg_temp.ts(x->'at')
FROM m, jsonb_array_elements(pg_temp.arr(d->'docs')) x WHERE c = 'vehicles';
INSERT INTO ledger.vehicle_logs (user_id, id, vehicle_id, kind, day, odometer_km, amount_paise, litres, full_tank, place, from_place, trip_km, note, transaction_id, created_at)
SELECT u, id, pg_temp.id(d->'vehicle_id'), d->>'kind', (d->>'date')::date, coalesce((d->>'odometer_km')::int, 0), coalesce((d->>'amount_paise')::bigint, 0),
       coalesce((d->>'litres')::numeric, 0), coalesce((d->>'full_tank')::boolean, false), coalesce(d->>'place', ''), coalesce(d->>'from', ''),
       coalesce((d->>'trip_km')::int, 0), coalesce(d->>'note', ''), pg_temp.id(d->'txn_id'), coalesce(pg_temp.ts(d->'created_at'), now())
FROM m WHERE c = 'vehicle_logs';

INSERT INTO ledger.jogger_lists (user_id, id, title, kind, note, remind_at, lead_mins, notified, created_at)
SELECT u, id, d->>'title', d->>'kind', coalesce(d->>'note', ''), pg_temp.ts(d->'remind_at'),
       ARRAY(SELECT jsonb_array_elements_text(pg_temp.arr(d->'lead_mins'))::int), ARRAY(SELECT jsonb_array_elements_text(pg_temp.arr(d->'notified'))::int),
       coalesce(pg_temp.ts(d->'created_at'), now())
FROM m WHERE c = 'jogger_lists';
INSERT INTO ledger.jogger_items (user_id, list_id, id, position, name, est_paise, bought)
SELECT u, id, x.v->>'id', x.n, x.v->>'name', coalesce((x.v->>'est_paise')::bigint, 0), coalesce((x.v->>'bought')::boolean, false)
FROM m, jsonb_array_elements(pg_temp.arr(d->'items')) WITH ORDINALITY x(v, n) WHERE c = 'jogger_lists';
INSERT INTO ledger.jogger_push (user_id, endpoint, p256dh, auth, created_at)
SELECT u, id, d->>'p256dh', d->>'auth', coalesce(pg_temp.ts(d->'created_at'), now()) FROM m WHERE c = 'jogger_push';

INSERT INTO ledger.alerts (user_id, id, kind, ref, name, op, price, created_at, triggered_at, triggered_price)
SELECT u, id, d->>'kind', d->>'ref', d->>'name', d->>'op', (d->>'price')::numeric, pg_temp.ts(d->'createdAt'), pg_temp.ts(d->'triggeredAt'), (d->>'triggeredPrice')::numeric
FROM m WHERE c = 'alerts';

INSERT INTO ledger.saved_views (user_id, id, name, filter) SELECT u, id, d->>'name', d->'filter' FROM m WHERE c = 'saved_views';
