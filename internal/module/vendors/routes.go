package vendors

import "net/http"

func RegisterRoutes(mux *http.ServeMux, c *Controller, auth func(http.Handler) http.Handler) {
	mux.Handle("POST /vendors", auth(http.HandlerFunc(c.Create)))
	mux.Handle("GET /vendors", auth(http.HandlerFunc(c.List)))
	mux.Handle("GET /vendors/unmatched", auth(http.HandlerFunc(c.Unmatched)))
	mux.Handle("POST /vendors/link", auth(http.HandlerFunc(c.Link)))
	mux.Handle("POST /vendors/search", auth(http.HandlerFunc(c.Search)))
	mux.Handle("PATCH /vendors/{id}", auth(http.HandlerFunc(c.Update)))
	mux.Handle("PUT /vendors/{id}/photo", auth(http.HandlerFunc(c.SetPhoto)))
	mux.Handle("GET /vendors/{id}/photo", auth(http.HandlerFunc(c.Photo)))
	mux.Handle("DELETE /vendors/{id}/photo", auth(http.HandlerFunc(c.DeletePhoto)))
	mux.Handle("DELETE /vendors/{id}",auth(http.HandlerFunc(c.Delete)))
	mux.Handle("POST /vendors/{id}/merge", auth(http.HandlerFunc(c.Merge)))
	mux.Handle("POST /vendors/{id}/aliases", auth(http.HandlerFunc(c.AddAlias)))
}
