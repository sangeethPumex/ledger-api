package accounts

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/bson"

	"ledger-backend/internal/db"
)

type Service struct{ db *db.DB }

func NewService(ctx context.Context, d *db.DB) (*Service, error) {
	s := &Service{d}
	s.normalizeBanks(ctx)
	if err := s.linkOrphans(ctx); err != nil {
		log.Printf("link orphans: %v", err)
	}
	return s, nil
}

// linkOrphans links transactions that no account or card claimed to the account whose last4 they carry, e.g. after the number was
// corrected. A number shared by two banks cannot be told apart here. Safe to repeat.
func (s *Service) linkOrphans(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `UPDATE ledger.transactions t SET account_id = a.id
		FROM (SELECT last4, min(id) AS id FROM ledger.accounts WHERE user_id = $1 AND last4 <> '' GROUP BY last4 HAVING count(*) = 1) a
		WHERE t.user_id = $1 AND t.account_id IS NULL AND t.card_id IS NULL AND t.account_last4 = a.last4`, s.db.UserID)
	return err
}

// normalizeBanks strips a "••1234" slug from banks saved with one. Safe to repeat. An account whose clean name would
// collide with another account on bank and last4 is left alone and logged.
func (s *Service) normalizeBanks(ctx context.Context) {
	all, err := s.Raw(ctx)
	if err != nil {
		log.Printf("normalize banks: %v", err)
		return
	}
	for _, a := range all {
		if c := CleanBank(a.Bank); c != a.Bank {
			if err := s.db.One(ctx, `UPDATE ledger.accounts SET bank = $3 WHERE user_id = $1 AND id = $2`, s.db.UserID, a.ID, c); err != nil {
				log.Printf("normalize bank %q: %v", a.Bank, err)
			}
		}
	}
}

// claim links transactions parsed before an account had this number.
func claim(ctx context.Context, tx pgx.Tx, userID int64, id bson.ObjectID, last4 string) error {
	if last4 == "" {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE ledger.transactions SET account_id = $2 WHERE user_id = $1 AND account_last4 = $3 AND account_id IS NULL AND card_id IS NULL`,
		userID, id, last4)
	return err
}

func (s *Service) Create(ctx context.Context, a Account) (*Account, error) {
	a.ID, a.CreatedAt = bson.NewObjectID(), time.Now().UTC()
	a.Name, a.Bank = strings.TrimSpace(a.Name), CleanBank(a.Bank)
	if a.OpeningAt.IsZero() {
		a.OpeningAt = a.CreatedAt
	}
	err := s.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO ledger.accounts (user_id, id, name, bank, last4, opening_balance_paise, opening_at, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, s.db.UserID, a.ID, a.Name, a.Bank, a.Last4, a.OpeningBalancePaise, a.OpeningAt, a.CreatedAt); err != nil {
			return err
		}
		return claim(ctx, tx, s.db.UserID, a.ID, a.Last4)
	})
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// Patch holds the fields an account update may change; nil means leave as is.
type Patch struct {
	Name, Bank, Last4   *string
	OpeningBalancePaise *int64
	OpeningAt           *time.Time
}

// Update changes the given fields. Transactions already link by account id, so renaming the bank or last4 does not move linked ones;
// a new last4 does pick up transactions that were never linked to any account.
func (s *Service) Update(ctx context.Context, id bson.ObjectID, p Patch) error {
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		p.Name = &n
	}
	if p.Bank != nil {
		b := CleanBank(*p.Bank)
		p.Bank = &b
	}
	return s.db.Tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ledger.accounts SET name = coalesce($3, name), bank = coalesce($4, bank), last4 = coalesce($5, last4),
			opening_balance_paise = coalesce($6, opening_balance_paise), opening_at = coalesce($7, opening_at) WHERE user_id = $1 AND id = $2`,
			s.db.UserID, id, p.Name, p.Bank, p.Last4, p.OpeningBalancePaise, p.OpeningAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return db.ErrNotFound
		}
		if p.Last4 == nil {
			return nil
		}
		return claim(ctx, tx, s.db.UserID, id, *p.Last4)
	})
}

const cols = `id, name, bank, last4, opening_balance_paise, opening_at, created_at`

// Match finds the account an SMS refers to: by last4, narrowed by bank name if several share it.
func (s *Service) Match(ctx context.Context, bank, last4 string) (*Account, error) {
	if last4 == "" {
		return nil, nil
	}
	all, err := db.All[Account](ctx, s.db, `SELECT `+cols+` FROM ledger.accounts WHERE user_id = $1 AND last4 = $2`, s.db.UserID, last4)
	if err != nil {
		return nil, err
	}
	if len(all) == 1 {
		return &all[0], nil
	}
	for i := range all {
		if strings.EqualFold(all[i].Bank, bank) {
			return &all[i], nil
		}
	}
	return nil, nil
}

// Raw lists the accounts without balances, by name.
func (s *Service) Raw(ctx context.Context) ([]Account, error) {
	return db.All[Account](ctx, s.db, `SELECT `+cols+` FROM ledger.accounts WHERE user_id = $1 ORDER BY name`, s.db.UserID)
}

// List returns accounts with balances: opening balance plus every linked transaction that arrived after it, credits adding and debits
// taking away (the signed_paise column). Arrival time (received_at) decides what counts, not the date in the SMS, which has no time of
// day and would drop same-day transactions.
func (s *Service) List(ctx context.Context) ([]View, error) {
	return db.All[View](ctx, s.db, `SELECT a.id, a.name, a.bank, a.last4, a.opening_balance_paise, a.opening_at, a.created_at,
			a.opening_balance_paise + coalesce(t.net, 0) AS balance_paise
		FROM ledger.accounts a
		LEFT JOIN LATERAL (SELECT sum(signed_paise)::bigint AS net FROM ledger.transactions
			WHERE user_id = a.user_id AND account_id = a.id AND received_at >= a.opening_at) t ON true
		WHERE a.user_id = $1 ORDER BY a.name`, s.db.UserID)
}
