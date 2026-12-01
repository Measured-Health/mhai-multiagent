package drafts

import "net/http"

// Handler serves GET, PUT and DELETE /me/draft from one set of handlers
// (one limiter), for tests that put a principal of their own in the
// context (the guard's role checks are authz's, pinned by TestRouteRules).
func Handler(d Deps) http.Handler {
	h := newHandlers(d)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			h.get(w, r)
		case http.MethodPut:
			h.put(w, r)
		case http.MethodDelete:
			h.del(w, r)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
}
