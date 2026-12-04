package planner

import (
	"net/http"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

// RegisterRoutes serves the planner. mdb may be nil (no MONGODB_URI): the Mongo routes then answer 503.
// me is the signed-in user and team everyone they can pick. files may be nil: uploading and viewing receipts then answer 503.
func RegisterRoutes(mux *http.ServeMux, mdb *mongo.Database, files Files, me Person, team []Person, auth func(http.Handler) http.Handler) {
	s := store{mdb, me, team}
	t, g, sh, sp, h, rc := s.tasks(), s.guests(), s.shopping(), s.splits(), s.hotels(), s.receipts(files)
	routes := map[string]handler{
		"GET /planner/dashboard":            s.dashboard,
		"GET /planner/me/team":              s.listTeam,
		"GET /planner/settings":             s.getSettings,
		"PATCH /planner/settings":           s.patchSettings,
		"PATCH /planner/tasks/{id}/toggle":  t.toggle,
		"POST /planner/tasks/seed-defaults": t.seed,

		"GET /planner/guests/export":  g.exportCSV,
		"POST /planner/guests/import": g.importCSV,

		"POST /planner/shopping/{id}/convert-to-expense":       sh.convert,
		"POST /planner/splits/{id}/repayments":                 sp.repay,
		"DELETE /planner/splits/{id}/repayments/{repaymentId}": sp.unrepay,

		"POST /planner/hotels/{id}/rooms":                 h.addRoom,
		"PATCH /planner/hotels/{id}/rooms/{roomId}":       h.updateRoom,
		"DELETE /planner/hotels/{id}/rooms/{roomId}":      h.removeRoom,
		"POST /planner/hotels/{id}/rooms/{roomId}/assign": h.assign,

		"POST /planner/receipts/upload-url":   rc.uploadURL,
		"GET /planner/receipts/{id}/view-url": rc.viewURL,
		"POST /planner/inspo/preview":         s.preview,
		"GET /planner/export":                 s.export,
	}
	s.categories().routes(routes)
	s.expenses().routes(routes)
	s.vendors().routes(routes)
	t.routes(routes)
	g.routes(routes)
	s.gifts().routes(routes)
	sh.routes(routes)
	sp.routes(routes)
	h.routes(routes)
	s.inspo().routes(routes)
	rc.routes(routes)
	// Receipts are made and removed together with their file.
	routes["POST /planner/receipts"], routes["DELETE /planner/receipts/{id}"] = rc.record, rc.delete
	for pattern, h := range routes {
		mux.Handle(pattern, auth(s.serve(h)))
	}
}
