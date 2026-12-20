package main

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

//go:embed web
var webFS embed.FS

func (a *App) Handler(token string) http.Handler {
	mux := http.NewServeMux()

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return a.NewMCPServer() }, nil)
	mux.Handle("/mcp", mcpHandler)

	mux.HandleFunc("GET /api/dashboards", func(w http.ResponseWriter, r *http.Request) {
		ds, err := a.proj.ListDashboards()
		if err != nil {
			httpErr(w, err, 500)
			return
		}
		if ds == nil {
			ds = []*Dashboard{}
		}
		writeJSON(w, ds)
	})
	mux.HandleFunc("GET /api/dashboards/{id}", func(w http.ResponseWriter, r *http.Request) {
		d, err := a.proj.GetDashboard(r.PathValue("id"))
		if err != nil {
			httpErr(w, err, 404)
			return
		}
		writeJSON(w, d)
	})
	mux.HandleFunc("GET /api/dashboards/{id}/tiles/{tile}", func(w http.ResponseWriter, r *http.Request) {
		d, err := a.proj.GetDashboard(r.PathValue("id"))
		if err != nil {
			httpErr(w, err, 404)
			return
		}
		i := d.TileIndex(r.PathValue("tile"))
		if i < 0 {
			httpErr(w, errNotFound, 404)
			return
		}
		res, err := a.RunTile(r.Context(), d, d.Tiles[i].SQL, filterValues(r, d), QueryOpts{Limit: 5000})
		if err != nil {
			httpErr(w, err, 400)
			return
		}
		writeJSON(w, res)
	})
	mux.HandleFunc("GET /api/dashboards/{id}/filters/{name}/options", func(w http.ResponseWriter, r *http.Request) {
		d, err := a.proj.GetDashboard(r.PathValue("id"))
		if err != nil {
			httpErr(w, err, 404)
			return
		}
		for _, f := range d.Filters {
			if f.Name == r.PathValue("name") && f.OptionsSQL != "" {
				res, err := a.db.Query(r.Context(), f.OptionsSQL, nil, QueryOpts{Limit: 1000})
				if err != nil {
					httpErr(w, err, 400)
					return
				}
				opts := []any{}
				for _, row := range res.Rows {
					if len(row) > 0 && row[0] != nil {
						opts = append(opts, row[0])
					}
				}
				writeJSON(w, opts)
				return
			}
		}
		writeJSON(w, []any{})
	})

	static, _ := fs.Sub(webFS, "web")
	files := http.FileServerFS(static)
	mux.Handle("GET /static/", http.StripPrefix("/static/", files))
	index := func(w http.ResponseWriter, r *http.Request) {
		b, _ := fs.ReadFile(static, "index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(b)
	}
	mux.HandleFunc("GET /{$}", index)
	mux.HandleFunc("GET /d/{id}", index)

	var h http.Handler = mux
	if token != "" {
		h = auth(token, mux)
	}
	return logRequests(h)
}

var errNotFound = &httpError{"introuvable"}

type httpError struct{ msg string }

func (e *httpError) Error() string { return e.msg }

// filterValues reads f.<name>=value from the query string. A present but empty
// value means NULL, overriding the default.
func filterValues(r *http.Request, d *Dashboard) map[string]any {
	q := r.URL.Query()
	vals := map[string]any{}
	for _, f := range d.Filters {
		if v, ok := q["f."+f.Name]; ok && len(v) > 0 {
			vals[f.Name] = v[0]
		}
	}
	return vals
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func httpErr(w http.ResponseWriter, err error, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

// auth accepts "Authorization: Bearer <token>" or the ludlite_token cookie.
// Visiting any page with ?token=<token> sets the cookie.
func auth(token string, next http.Handler) http.Handler {
	ok := func(s string) bool { return subtle.ConstantTimeCompare([]byte(s), []byte(token)) == 1 }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if t := r.URL.Query().Get("token"); t != "" && ok(t) {
			http.SetCookie(w, &http.Cookie{Name: "ludlite_token", Value: t, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 86400 * 30})
			u := *r.URL
			q := u.Query()
			q.Del("token")
			u.RawQuery = q.Encode()
			http.Redirect(w, r, u.String(), http.StatusFound)
			return
		}
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") && ok(strings.TrimPrefix(h, "Bearer ")) {
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie("ludlite_token"); err == nil && ok(c.Value) {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, "jeton requis", http.StatusUnauthorized)
	})
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		next.ServeHTTP(w, r)
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			log.Printf("%s %s %s", r.Method, r.URL.Path, time.Since(start).Round(time.Millisecond))
		}
	})
}
