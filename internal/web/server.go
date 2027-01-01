// Package web serves RADAR's local browser UI. It is meant for the one
// person running it: there is no login, so it must only ever listen on the
// loopback interface.
package web

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/BrandonDHaskell/RADAR/internal/store"
)

const (
	maxFormBytes    = 128 << 10
	shutdownTimeout = 5 * time.Second
)

//go:embed assets
var assets embed.FS

var (
	jobsTemplate         = pageTemplate("jobs.html")
	applicationsTemplate = pageTemplate("applications.html")
	contactsTemplate     = pageTemplate("contacts.html")
)

// pageTemplate parses one page along with the parts every page shares.
func pageTemplate(name string) *template.Template {
	return template.Must(template.New(name).ParseFS(assets, "assets/layout.html", "assets/"+name))
}

// server holds what the handlers share.
type server struct {
	pool *pgxpool.Pool
	// profileHash is called per request, so editing the profile takes effect
	// without a restart.
	profileHash func() (string, error)
	now         func() time.Time
}

// NewHandler returns the UI's handler. It answers only requests addressed to
// a loopback name, which stops a hostile site from reaching it by pointing
// its own domain at this machine, and it refuses changes sent by other sites.
func NewHandler(pool *pgxpool.Pool, profileHash func() (string, error)) http.Handler {
	s := &server{pool: pool, profileHash: profileHash, now: time.Now}

	mux := http.NewServeMux()
	mux.Handle("GET /{$}", http.RedirectHandler("/jobs", http.StatusSeeOther))
	mux.HandleFunc("GET /jobs", handle(s.showJobs))
	mux.HandleFunc("POST /jobs/{id}/{action}", handle(s.changeJob))
	mux.HandleFunc("GET /applications", handle(s.showApplications))
	mux.HandleFunc("POST /applications/{id}/{action}", handle(s.changeApplication))
	mux.HandleFunc("GET /contacts", handle(s.showContacts))
	mux.HandleFunc("POST /contacts", handle(s.addContact))
	mux.HandleFunc("POST /contacts/{id}/{action}", handle(s.changeContact))
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })

	static, err := fs.Sub(assets, "assets/static")
	if err != nil {
		panic(err) // the directory is embedded, so this is a build mistake
	}
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))

	return securityHeaders(loopbackOnly(http.NewCrossOriginProtection().Handler(mux)))
}

// Serve runs handler on l until ctx is cancelled, then lets requests in
// progress finish.
func Serve(ctx context.Context, l net.Listener, handler http.Handler) error {
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}

	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(l) }()

	select {
	case err := <-failed:
		return fmt.Errorf("serving: %w", err)
	case <-ctx.Done():
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(stopCtx); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}
	return nil
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; "+
			"form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func loopbackOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host // no port
		}
		if ip := net.ParseIP(strings.Trim(host, "[]")); !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "RADAR only answers on 127.0.0.1 or localhost.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// userError is a problem the person using the UI can act on.
type userError struct {
	status  int
	message string
}

func (e userError) Error() string { return e.message }

// handle adapts a handler that returns an error. Unexpected errors are
// logged in full but shown without detail.
func handle(h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		err := h(w, r)
		var ue userError
		switch {
		case err == nil:
		case errors.As(err, &ue):
			http.Error(w, ue.message, ue.status)
		case errors.Is(err, store.ErrPostingNotFound):
			http.Error(w, "That job no longer exists.", http.StatusNotFound)
		case errors.Is(err, store.ErrApplicationNotFound):
			http.Error(w, "That application no longer exists.", http.StatusNotFound)
		case errors.Is(err, store.ErrCompanyNotFound):
			http.Error(w, "One of those companies no longer exists.", http.StatusNotFound)
		case errors.Is(err, store.ErrContactNotFound):
			http.Error(w, "That contact no longer exists.", http.StatusNotFound)
		case errors.Is(err, store.ErrApplicationInUse):
			http.Error(w, "That application has changed since, so it can no longer be undone here.", http.StatusConflict)
		case errors.Is(err, store.ErrApplicationClosed):
			http.Error(w, "That application is closed. Reopen it with: radar apply <posting_id> --reopen", http.StatusConflict)
		case errors.Is(err, context.Canceled):
		default:
			log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			http.Error(w, "Something went wrong. The terminal running radar web has the details.", http.StatusInternalServerError)
		}
	}
}

// nav is the bar at the top of every page.
type nav struct {
	Section          string
	NewJobs, DueApps int
}

func (s *server) nav(ctx context.Context, section, profileHash string) (nav, error) {
	newJobs, err := store.CountNewJobs(ctx, s.pool, profileHash)
	if err != nil {
		return nav{}, err
	}
	due, err := store.CountDueApplications(ctx, s.pool)
	if err != nil {
		return nav{}, err
	}
	return nav{Section: section, NewJobs: newJobs, DueApps: due}, nil
}

// loadProfileHash returns the current profile's hash, or an error that tells
// the operator what is wrong with the profile.
func (s *server) loadProfileHash() (string, error) {
	hash, err := s.profileHash()
	if err != nil {
		return "", userError{http.StatusInternalServerError, fmt.Sprintf("Your profile could not be read: %v", err)}
	}
	return hash, nil
}

// noticeView confirms an action. UndoURL, when set, reverses it by posting
// Fields.
type noticeView struct {
	Text, UndoURL string
	Fields        map[string]string
}

// parsePastDate reads a date form field that can't be in the future. Today
// gives the current time.
func (s *server) parsePastDate(value, what string) (time.Time, error) {
	d, err := time.ParseInLocation(dateLayout, value, time.Local)
	if err != nil {
		return time.Time{}, userError{http.StatusBadRequest, "Enter " + what + "."}
	}
	now := s.now()
	if d.After(now) {
		return time.Time{}, userError{http.StatusBadRequest, capitalize(what) + " can't be in the future."}
	}
	if d.Format(dateLayout) == now.Format(dateLayout) {
		return now, nil
	}
	return d, nil
}

// parseFollowUp reads an optional follow-up date; an empty one is nil.
func parseFollowUp(value string) (*time.Time, error) {
	if value == "" {
		return nil, nil
	}
	d, err := time.Parse(dateLayout, value)
	if err != nil {
		return nil, userError{http.StatusBadRequest, "The follow-up date isn't a valid date."}
	}
	return &d, nil
}

// render executes t fully before writing, so a template error still yields a
// proper error response.
func render(w http.ResponseWriter, t *template.Template, data any) error {
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return fmt.Errorf("rendering page: %w", err)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, err := b.WriteTo(w)
	return err
}
