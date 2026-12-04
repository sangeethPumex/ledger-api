package planner

import (
	"log"
	"net/http"

	"go.mongodb.org/mongo-driver/v2/mongo"

	"ledger-backend/internal/db"
	"ledger-backend/internal/httpx"
)

// RegisterRoutes serves the planner. mdb may be nil (no MONGODB_URI): the Mongo routes then answer 503.
// me is the signed-in user and team everyone they can pick.
func RegisterRoutes(mux *http.ServeMux, d *db.DB, mdb *mongo.Database, me Person, team []Person, auth func(http.Handler) http.Handler) {
	// ponytail: the dashboard still reads the Postgres copy, so it misses Mongo edits; port it next.
	mux.Handle("GET /planner/dashboard", auth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, err := Dashboard(r.Context(), d)
		if err != nil {
			log.Printf("planner dashboard: %v", err)
			httpx.Err(w, 500, "could not load the planner dashboard")
			return
		}
		httpx.WriteJSON(w, 200, out)
	})))

	s := store{mdb, me, team}
	for pattern, h := range map[string]handler{
		"GET /planner/me/team":            s.listTeam,
		"GET /planner/settings":           s.getSettings,
		"PATCH /planner/settings":         s.patchSettings,
		"GET /planner/categories":         s.listCategories,
		"GET /planner/categories/{id}":    s.getCategory,
		"POST /planner/categories":        s.createCategory,
		"PATCH /planner/categories/{id}":  s.patchCategory,
		"DELETE /planner/categories/{id}": s.deleteCategory,
	} {
		mux.Handle(pattern, auth(s.serve(h)))
	}
}
