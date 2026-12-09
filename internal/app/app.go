// Package app wires GoCasa into one http.Handler. main and the tests build it
// the same way, so tests drive the real app over HTTP.
package app

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/DeRusto/goCasa/internal/config"
	"github.com/DeRusto/goCasa/internal/db"
	"github.com/DeRusto/goCasa/internal/web"
)

// Upstreams are the fixed third-party base URLs; tests point them at fakes.
// Per-integration URLs (Immich, Mealie, iCal feeds) live on the integration row.
type Upstreams struct {
	GoogleAuth  string // the consent page the browser is sent to
	GoogleAPI   string
	GoogleOAuth string
	OpenMeteo   string
	Geocoding   string // Open-Meteo's place search
}

func DefaultUpstreams() Upstreams {
	return Upstreams{
		GoogleAuth:  "https://accounts.google.com",
		GoogleAPI:   "https://www.googleapis.com",
		GoogleOAuth: "https://oauth2.googleapis.com",
		OpenMeteo:   "https://api.open-meteo.com",
		Geocoding:   "https://geocoding-api.open-meteo.com",
	}
}

type Options struct {
	Config    config.Config
	Now       func() time.Time // nil = time.Now
	Upstreams Upstreams
	Logger    *slog.Logger // nil discards logs
}

type App struct {
	Config       config.Config
	DB           *sql.DB
	Now          func() time.Time
	Upstreams    Upstreams
	Log          *slog.Logger
	Scheduler    *Scheduler
	Bus          *Bus
	handler      http.Handler
	integrations integrations
	photos       photoDeck

	folderJob     *job
	folderScanned time.Time // the Fallback folder's last scan

	householdReads atomic.Int64 // queries on household_settings, for a test
}

// New opens DATA_DIR/app.db, runs migrations and builds the handler.
func New(ctx context.Context, o Options) (*App, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(o.Config.DataDir, 0o750); err != nil {
		return nil, err
	}
	d, err := db.Open(filepath.Join(o.Config.DataDir, "app.db"))
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	from, err := db.SchemaVersion(ctx, d)
	if err != nil {
		d.Close()
		return nil, fmt.Errorf("read database schema version: %w", err)
	}
	// Named by schema version so a same-day second upgrade keeps the first
	// rollback point; never pruned (see dailyBackups).
	preMigration := func(from int) error {
		now := o.Now()
		return backup(ctx, o.Logger, d, backupDir(o.Config.DataDir), backupDay(now, o.Config.Location)+fmt.Sprintf("-pre-v%d.db", from), "pre_migration", now)
	}
	if err := db.Migrate(ctx, d, db.Migrations, preMigration); err != nil {
		d.Close()
		return nil, err
	}
	to, err := db.SchemaVersion(ctx, d)
	if err != nil {
		d.Close()
		return nil, fmt.Errorf("read migrated database schema version: %w", err)
	}
	if to != from {
		o.Logger.InfoContext(ctx, "database migrations applied", "component", "database", "schema_from", from, "schema_to", to)
	}
	a := &App{
		Config:    o.Config,
		DB:        d,
		Now:       o.Now,
		Upstreams: o.Upstreams,
		Log:       o.Logger,
		Bus:       newBus(),
	}
	a.integrations.app = a
	a.Scheduler = &Scheduler{now: o.Now, log: o.Logger}
	if err := a.startBackups(ctx); err != nil {
		d.Close()
		return nil, fmt.Errorf("startup backup: %w", err)
	}
	a.Scheduler.Add("expired Routine ticks", func(time.Time) bool { return true }, a.pruneRoutineTicks)
	a.Scheduler.Add("integrations", func(time.Time) bool { return true }, a.syncDue)
	a.folderJob = a.Scheduler.add("fallback_folder", "fallback folder", a.folderScanDue, a.scanFolder)
	a.Scheduler.Add("photo prefetch", func(time.Time) bool { return true }, a.prefetchPhotos)
	a.handler = a.routes()
	return a, nil
}

func (a *App) Handler() http.Handler { return a.handler }

func (a *App) Close() error { return a.DB.Close() }

func (a *App) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.healthz)
	mux.HandleFunc("GET /events/stream", a.eventStream)
	static := http.FileServerFS(web.Static)
	mux.HandleFunc("GET /static/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // versioned names
		static.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /{$}", a.getRoot)
	mux.HandleFunc("GET /today", a.getToday)
	mux.HandleFunc("GET /weather", a.getWeather)
	mux.HandleFunc("POST /device/default-view", a.setDefaultView)
	mux.HandleFunc("POST /device/theme", a.setTheme)
	mux.HandleFunc("POST /device/wall-display", a.requireUnlock(a.setWallDisplay))
	mux.HandleFunc("POST /device/motion-wake", a.requireUnlock(a.setMotionWake))
	mux.HandleFunc("GET /screensaver", a.getScreensaver)
	mux.HandleFunc("GET /screensaver/photo", a.getScreensaverPhoto)
	mux.HandleFunc("GET /screensaver/photos/{id}", a.getPhoto)
	mux.HandleFunc("POST /settings/household", a.requireUnlock(a.saveHousehold))
	mux.HandleFunc("GET /settings", a.getSettings)
	mux.HandleFunc("POST /setup", a.postSetup)
	mux.HandleFunc("GET /lock", a.getLock)
	mux.HandleFunc("POST /lock", a.postLock)
	mux.HandleFunc("GET /lock/continue", a.continueUnlock)
	mux.HandleFunc("POST /lock/now", a.postLockNow)
	mux.HandleFunc("POST /settings/members", a.requireUnlock(a.createMember))
	mux.HandleFunc("POST /settings/members/{id}", a.requireUnlock(a.updateMember))
	mux.HandleFunc("POST /settings/members/{id}/delete", a.requireUnlock(a.deleteMember))
	mux.HandleFunc("POST /settings/members/{id}/avatar", a.requireUnlock(a.uploadAvatar))
	mux.HandleFunc("POST /settings/members/{id}/avatar/delete", a.requireUnlock(a.deleteAvatar))
	mux.HandleFunc("GET /members/{id}", a.getMemberPage)
	mux.HandleFunc("POST /members/{id}/routine-chores/{chore}", a.tickRoutineChore)
	mux.HandleFunc("GET /members/{id}/routines/{routine}/confirm", a.getRoutinePIN)
	mux.HandleFunc("POST /members/{id}/routines/{routine}/confirm", a.confirmRoutine)
	mux.HandleFunc("GET /members/{id}/avatar", a.getAvatar)
	mux.HandleFunc("GET /api/v1/members", a.apiMembers)
	mux.HandleFunc("POST /api/v1/pin", a.apiPIN)
	mux.HandleFunc("POST /settings/weather", a.requireUnlock(a.saveWeather))
	mux.HandleFunc("GET /settings/weather/places", a.requireUnlock(a.searchPlaces))
	mux.HandleFunc("POST /settings/feeds", a.requireUnlock(a.addFeed))
	mux.HandleFunc("POST /settings/feeds/{id}/delete", a.requireUnlock(a.removeFeed))
	mux.HandleFunc("POST /integrations/google/connect", a.requireUnlock(a.connectGoogle))
	mux.HandleFunc("GET /auth/google/callback", a.requireUnlock(a.googleCallback))
	mux.HandleFunc("POST /settings/google/{id}/delete", a.requireUnlock(a.disconnectGoogle))
	mux.HandleFunc("POST /settings/google-calendars/{id}", a.requireUnlock(a.updateGoogleCalendar))
	mux.HandleFunc("POST /settings/mealie", a.requireUnlock(a.connectMealie))
	mux.HandleFunc("POST /settings/mealie/delete", a.requireUnlock(a.disconnectMealie))
	mux.HandleFunc("POST /settings/mealie-lists/{id}", a.requireUnlock(a.hideMealieList))
	mux.HandleFunc("POST /settings/immich", a.connectImmich)
	mux.HandleFunc("POST /settings/immich/delete", a.requireUnlock(a.disconnectImmich))
	mux.HandleFunc("POST /settings/immich/picks", a.requireUnlock(a.saveImmichPicks))
	mux.HandleFunc("POST /settings/immich/refresh", a.requireUnlock(a.refreshImmich))
	mux.HandleFunc("POST /settings/fallback-folder", a.requireUnlock(a.saveFallbackFolder))
	mux.HandleFunc("POST /settings/fallback-folder/refresh", a.requireUnlock(a.refreshFolder))
	mux.HandleFunc("POST /settings/members/{id}/archive", a.requireUnlock(a.setArchived(true)))
	mux.HandleFunc("POST /settings/members/{id}/restore", a.requireUnlock(a.setArchived(false)))
	mux.HandleFunc("POST /settings/locks", a.requireUnlock(a.saveLocks))
	mux.HandleFunc("GET /calendar", a.getCalendar)
	mux.HandleFunc("GET /calendar.ics", a.getICS)
	mux.HandleFunc("POST /calendar/calendars", a.requireLock(web.LockCalendar, a.createCalendar))
	mux.HandleFunc("GET /calendar/event/new", a.newEvent)
	mux.HandleFunc("POST /calendar/event", a.requireLock(web.LockCalendar, a.saveEvent))
	mux.HandleFunc("GET /calendar/event/{id}", a.getEvent)
	mux.HandleFunc("POST /calendar/event/{id}", a.requireLock(web.LockCalendar, a.saveEvent))
	mux.HandleFunc("POST /calendar/event/{id}/delete", a.requireLock(web.LockCalendar, a.deleteEvent))
	mux.HandleFunc("GET /calendar/synced/{id}", a.getSynced)
	mux.HandleFunc("POST /calendar/synced/{id}", a.requireLock(web.LockCalendar, a.saveSynced))
	mux.HandleFunc("POST /calendar/synced/{id}/edit", a.requireLock(web.LockCalendar, a.saveGoogle))
	mux.HandleFunc("POST /calendar/synced/{id}/delete", a.requireLock(web.LockCalendar, a.deleteGoogle))
	mux.HandleFunc("POST /calendar/sync", a.syncNow)
	mux.HandleFunc("GET /lists", a.getLists)
	mux.HandleFunc("POST /lists", a.createList)
	mux.HandleFunc("POST /lists/{id}/delete", a.deleteList)
	mux.HandleFunc("POST /lists/{id}/items", a.addItem)
	mux.HandleFunc("POST /lists/{list}/items/{id}", a.checkItem)
	mux.HandleFunc("POST /lists/{list}/items/{id}/move", a.moveItem)
	mux.HandleFunc("POST /lists/{list}/items/{id}/delete", a.deleteItem)
	mux.HandleFunc("POST /lists/{id}/clear", a.clearChecked)
	mux.HandleFunc("GET /todos", a.getTodos)
	mux.HandleFunc("POST /todos", a.createTodo)
	mux.HandleFunc("POST /todos/reorder", a.reorderTodos)
	mux.HandleFunc("GET /todos/{id}", a.getTodo)
	mux.HandleFunc("POST /todos/{id}", a.updateTodo)
	mux.HandleFunc("POST /todos/{id}/complete", a.requireLock(web.LockTodos, a.completeTodo))
	mux.HandleFunc("POST /todos/{id}/reopen", a.requireLock(web.LockTodos, a.reopenTodo))
	mux.HandleFunc("POST /todos/{id}/delete", a.deleteTodo)
	mux.HandleFunc("GET /chores", a.getChores)
	mux.HandleFunc("POST /chores", a.requireUnlock(a.saveChore))
	mux.HandleFunc("POST /chores/routines", a.requireUnlock(a.saveRoutines))
	mux.HandleFunc("GET /chores/new", a.requireUnlock(a.newChore))
	mux.HandleFunc("GET /chores/{id}", a.requireUnlock(a.getChore))
	mux.HandleFunc("POST /chores/{id}", a.requireUnlock(a.saveChore))
	mux.HandleFunc("POST /chores/{id}/archive", a.requireUnlock(a.setChoreArchived(true)))
	mux.HandleFunc("POST /chores/{id}/restore", a.requireUnlock(a.setChoreArchived(false)))
	mux.HandleFunc("POST /chores/{id}/complete", a.requireLock(web.LockChores, a.completeChore))
	mux.HandleFunc("POST /chores/completions/{id}/delete", a.requireUnlock(a.undoCompletion))
	mux.HandleFunc("POST /rewards", a.requireUnlock(a.createReward))
	mux.HandleFunc("POST /rewards/{id}/archive", a.requireUnlock(a.setRewardArchived(true)))
	mux.HandleFunc("POST /rewards/{id}/restore", a.requireUnlock(a.setRewardArchived(false)))
	mux.HandleFunc("POST /rewards/{id}/redeem", a.redeem)
	mux.HandleFunc("POST /redemptions/{id}/approve", a.requireUnlock(a.decide("approved")))
	mux.HandleFunc("POST /redemptions/{id}/decline", a.requireUnlock(a.decide("declined")))
	mux.HandleFunc("POST /adjustments", a.requireUnlock(a.adjust))
	mux.HandleFunc("POST /todo-columns", a.createTodoColumn)
	mux.HandleFunc("POST /todo-columns/{id}", a.renameTodoColumn)
	mux.HandleFunc("POST /todo-columns/{id}/delete", a.deleteTodoColumn)

	// CSRF: refuse cross-site unsafe requests by Sec-Fetch-Site/Origin (no tokens to thread through forms or htmx).
	csrf := http.NewCrossOriginProtection()
	if err := csrf.AddTrustedOrigin(a.Config.BaseURL.Scheme + "://" + a.Config.BaseURL.Host); err != nil {
		panic(err) // BASE_URL is validated by config.Load
	}
	return a.accessLog(csrf.Handler(a.withUnlock(a.withHousehold(mux))))
}

func (a *App) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := a.DB.QueryRowContext(ctx, "SELECT 1").Scan(new(int)); err != nil {
		a.Log.Error("healthz: db ping failed", "component", "http", "error", logError(err))
		http.Error(w, "db unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Write([]byte("ok\n"))
}
