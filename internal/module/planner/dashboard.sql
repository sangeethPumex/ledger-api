-- The whole planner dashboard as one JSON document. "Owing" is the actual amount, or the estimate while there is no actual.
WITH
settings AS (
    SELECT * FROM planner.settings
    UNION ALL SELECT true, '', 0, '{}', '{}' WHERE NOT EXISTS (SELECT FROM planner.settings)
),
money AS (
    SELECT coalesce(sum(paid_paise) - sum(received_paise), 0) AS spent, -- paybacks from splits offset what was spent
           coalesce(sum(greatest(0, actual_paise - paid_paise)) FILTER (WHERE status IN ('booked', 'partially_paid')), 0) AS committed
    FROM planner.expenses
),
owing AS (
    SELECT e.id, e.item, v.name AS vendor, e.due_date,
           coalesce(nullif(e.actual_paise, 0), e.estimated_paise) - e.paid_paise AS amount
    FROM planner.expenses e LEFT JOIN planner.vendors v ON v.id = e.vendor_id
    WHERE e.due_date IS NOT NULL AND coalesce(nullif(e.actual_paise, 0), e.estimated_paise) > e.paid_paise
),
event_guests AS (
    SELECT ev, count(g.id) AS invited,
           count(g.id) FILTER (WHERE r = 'yes') AS yes, count(g.id) FILTER (WHERE r = 'no') AS no,
           count(g.id) FILTER (WHERE r = 'maybe') AS maybe, count(g.id) FILTER (WHERE r = 'pending') AS pending,
           coalesce(sum(g.adults + g.kids) FILTER (WHERE r = 'yes'), 0) AS confirmed,
           coalesce(sum(g.adults + g.kids), 0) AS heads
    FROM (VALUES ('wedding'), ('reception')) AS events (ev)
    LEFT JOIN LATERAL (
        SELECT id, adults, kids, CASE ev WHEN 'wedding' THEN rsvp_wedding ELSE rsvp_reception END AS r
        FROM planner.guests WHERE ev = ANY (events)
    ) g ON true
    GROUP BY ev
),
assigned AS (SELECT DISTINCT unnest(guest_ids) AS id FROM planner.hotel_rooms)
SELECT jsonb_build_object(
    'couple', jsonb_build_object('names', s.couple_names, 'wedding', s.wedding, 'reception', s.reception),
    'budget', (SELECT jsonb_build_object('totalPaise', s.total_budget_paise, 'spentPaise', spent, 'committedPaise', committed,
                                         'remainingPaise', s.total_budget_paise - spent - committed) FROM money),
    'categories', (SELECT coalesce(jsonb_agg(jsonb_build_object('categoryId', c.id, 'name', c.name, 'budgetPaise', c.budget_paise,
                          'actualPaise', coalesce(x.actual, 0), 'paidPaise', coalesce(x.paid, 0), 'estimatedPaise', coalesce(x.estimated, 0))
                          ORDER BY c.sort_order, c.name), '[]')
                   FROM planner.categories c LEFT JOIN (
                       SELECT category_id, sum(actual_paise) AS actual, sum(paid_paise) AS paid, sum(estimated_paise) AS estimated
                       FROM planner.expenses GROUP BY category_id) x ON x.category_id = c.id),
    'eventSpend', (SELECT jsonb_object_agg(ev, jsonb_build_object('actualPaise', actual, 'paidPaise', paid)) FROM (
                       SELECT ev, coalesce(sum(e.actual_paise), 0) AS actual, coalesce(sum(e.paid_paise), 0) AS paid
                       FROM (VALUES ('wedding'), ('reception'), ('both')) AS events (ev)
                       LEFT JOIN planner.expenses e ON e.event = ev GROUP BY ev) t),
    'upcomingPayments', jsonb_build_object(
        'overdueCount', (SELECT count(*) FROM owing WHERE due_date < now()),
        'dueWeekPaise', (SELECT coalesce(sum(amount), 0) FROM owing
                         WHERE (due_date AT TIME ZONE 'Asia/Kolkata')::date <= (now() AT TIME ZONE 'Asia/Kolkata')::date + 7),
        'items', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', id, 'title', item, 'vendorName', vendor, 'amountPaise', amount,
                         'dueDate', due_date, 'overdue', due_date < now()) ORDER BY due_date, id), '[]')
                  FROM (SELECT * FROM owing ORDER BY due_date, id LIMIT 5) t)),
    'checklist', jsonb_build_object(
        'total', (SELECT count(*) FROM planner.tasks),
        'done', (SELECT count(*) FROM planner.tasks WHERE done),
        'next', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', id, 'title', title, 'dueDate', due_date, 'timeframe', timeframe)
                        ORDER BY due_date NULLS LAST, sort_order, id), '[]')
                 FROM (SELECT * FROM planner.tasks WHERE NOT done ORDER BY due_date NULLS LAST, sort_order, id LIMIT 3) t)),
    'guests', jsonb_build_object('total', (SELECT count(*) FROM planner.guests)) ||
              (SELECT jsonb_object_agg(ev, jsonb_build_object('invited', invited, 'yes', yes, 'no', no, 'maybe', maybe, 'pending', pending,
                      'headcountConfirmed', confirmed, 'headcountInvited', heads)) FROM event_guests),
    'hotels', jsonb_build_object(
        'hotels', (SELECT count(*) FROM planner.hotels),
        'roomsBooked', (SELECT coalesce(sum(greatest(h.rooms_booked, (SELECT count(*) FROM planner.hotel_rooms r WHERE r.hotel_id = h.id))), 0)
                        FROM planner.hotels h),
        'guestsAssigned', (SELECT count(*) FROM assigned),
        'guestsNeedingRooms', (SELECT count(*) FROM planner.guests WHERE needs_accommodation),
        'unassignedGuests', (SELECT count(*) FROM planner.guests g WHERE needs_accommodation AND NOT EXISTS (SELECT FROM assigned a WHERE a.id = g.id))),
    'shopping', (SELECT jsonb_build_object('bought', count(*) FILTER (WHERE status = 'bought'),
                        'remaining', count(*) FILTER (WHERE status <> 'bought'),
                        'remainingEstimatedPaise', coalesce(sum(estimated_paise) FILTER (WHERE status <> 'bought'), 0))
                 FROM planner.shopping_items),
    'gifts', (SELECT jsonb_build_object('count', count(*), 'cashTotalPaise', coalesce(sum(amount_paise) FILTER (WHERE type = 'cash'), 0))
              FROM planner.gifts),
    'whoPaid', (SELECT coalesce(jsonb_agg(jsonb_build_object('userId', id, 'name', name, 'paidPaise', paid) ORDER BY paid DESC, id), '[]')
                FROM (SELECT e.paid_by AS id, coalesce(p.name, 'Unknown') AS name, sum(e.paid_paise) AS paid
                      FROM planner.expenses e LEFT JOIN planner.people p ON p.id = e.paid_by AND p.active
                      WHERE e.paid_by IS NOT NULL AND e.paid_paise > 0 GROUP BY e.paid_by, p.name) t)
)
FROM settings s
