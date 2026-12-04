package dashboard

import (
	"context"
	"log"
	"time"

	"ledger-backend/internal/module/copilot"
)

// UseWeddingSpend keeps wedding payments out of the usual rate of spending.
func (s *Service) UseWeddingSpend(f copilot.WeddingSpend) { s.wedding = f }

// weddingByDay is the wedding's share of spending per IST day; empty when it cannot be read, which only makes the numbers more cautious.
func (s *Service) weddingByDay(ctx context.Context, from, to time.Time) map[string]int64 {
	if s.wedding == nil {
		return nil
	}
	byDay, err := s.wedding(ctx, from, to)
	if err != nil {
		log.Printf("dashboard: wedding spend: %v", err)
		return nil
	}
	return byDay
}
