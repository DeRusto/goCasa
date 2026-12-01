package app

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/a-h/templ"
	"golang.org/x/crypto/bcrypt"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/DeRusto/goCasa/internal/web"
)

var (
	colorRE = regexp.MustCompile(`^#[0-9a-f]{6}$`)
	pinRE   = regexp.MustCompile(`^[0-9]{4,8}$`)
)

// pinCost is the bcrypt cost of PIN hashes; tests lower it.
var pinCost = bcrypt.DefaultCost

const errLastAdmin = "The Household needs at least one Admin."

// keepsAnAdmin is true for a Member whose demotion, archiving or deletion
// still leaves the Household an active Admin.
const keepsAnAdmin = "(role != 'admin' OR archived OR (SELECT count(*) FROM members WHERE role = 'admin' AND NOT archived) > 1)"

// memberForm is a validated Member form: name, colour, role, page style
// (nil when not sent, as on a pet's form) and an optional PIN (bcrypt hash,
// nil when the PIN field was blank).
type memberForm struct {
	name, color, role string
	pet               bool
	style             *string
	pinHash           []byte
}

func parseMemberForm(r *http.Request) (memberForm, string) {
	f := memberForm{
		name:  strings.TrimSpace(r.PostFormValue("name")),
		color: strings.ToLower(r.PostFormValue("color")),
		role:  r.PostFormValue("role"),
		pet:   r.PostFormValue("pet") != "",
	}
	if r.PostForm.Has("style") {
		style := r.PostFormValue("style")
		f.style = &style
	}
	pin := r.PostFormValue("pin")
	switch {
	case f.name == "" || len([]rune(f.name)) > 50:
		return f, "A name is 1 to 50 characters."
	case !colorRE.MatchString(f.color):
		return f, "Pick a colour."
	case f.role != "admin" && f.role != "member":
		return f, "Pick a role."
	case f.style != nil && *f.style != "standard" && *f.style != "kid":
		return f, "Pick Standard or Kid style."
	case f.pet && f.role == "admin":
		return f, "A pet can't be an Admin."
	case pin != "" && f.role != "admin":
		return f, "Only Admins have a PIN."
	case pin != "" && !pinRE.MatchString(pin):
		return f, "A PIN is 4 to 8 digits."
	}
	if pin != "" {
		h, err := bcrypt.GenerateFromPassword([]byte(pin), pinCost)
		if err != nil {
			return f, "Could not save the PIN."
		}
		f.pinHash = h
	}
	return f, ""
}

func (a *App) members(r *http.Request, adminsOnly bool) ([]web.Member, error) {
	q := "SELECT id, name, color, role, archived, avatar IS NOT NULL, pet, style FROM members"
	if adminsOnly {
		q += " WHERE role = 'admin' AND NOT archived"
	}
	rows, err := a.DB.QueryContext(r.Context(), q+" ORDER BY name, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ms []web.Member
	for rows.Next() {
		var m web.Member
		if err := rows.Scan(&m.ID, &m.Name, &m.Color, &m.Role, &m.Archived, &m.HasAvatar, &m.Pet, &m.Style); err != nil {
			return nil, err
		}
		ms = append(ms, m)
	}
	return ms, rows.Err()
}

func (a *App) render(w http.ResponseWriter, r *http.Request, status int, c templ.Component) {
	pill, err := a.weatherPill(r.Context())
	if err != nil {
		a.Log.Error("reading cached weather", "component", "weather", "error", logError(err)) // the page still renders, without its pill
	}
	d := deviceOf(r)
	if d.WallDisplay {
		if h, err := a.household(r.Context()); err == nil {
			d.IdleSeconds = h.IdleSeconds
		} else {
			a.Log.Error("reading household settings", "component", "settings", "error", logError(err)) // the page falls back to the default idle time
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := c.Render(web.WithDevice(web.WithWeatherPill(r.Context(), pill), d), w); err != nil {
		a.Log.Error("render failed", "component", "http", "path", r.URL.EscapedPath(), "error", logError(err))
	}
}

func (a *App) serverError(w http.ResponseWriter, r *http.Request, err error) {
	a.Log.Error("request failed", "component", "http", "path", r.URL.EscapedPath(), "error", logError(err))
	http.Error(w, "something went wrong", http.StatusInternalServerError)
}

// settingsPage shows first-run setup when there are no Members, the PIN pad
// when this device is locked, and Settings otherwise.
func (a *App) settingsPage(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	w.Header().Set("Cache-Control", "no-store")
	if unlockedAdmin(r.Context()) == 0 {
		var any bool
		if err := a.DB.QueryRowContext(r.Context(), "SELECT EXISTS (SELECT 1 FROM members)").Scan(&any); err != nil {
			a.serverError(w, r, err)
			return
		}
		if !any {
			a.render(w, r, status, web.Setup(errMsg))
			return
		}
		toLock(w, r)
		return
	}
	ms, err := a.members(r, false)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	secs, err := a.settingsSections(r.Context(), ms)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	fb, err := a.fallbackSettings(r.Context())
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	hh, err := a.household(r.Context())
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	a.render(w, r, status, web.Settings(ms, hh.Locks, secs, fb, hh.Household, errMsg))
}

// saveLocks sets the Locks from the Settings checkboxes; it sits behind requireUnlock.
func (a *App) saveLocks(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if err := a.setLocks(r.Context(), web.Locks{Calendar: r.PostForm.Has("lock_calendar"),
		Chores: r.PostForm.Has("lock_chores"), Todos: r.PostForm.Has("lock_todos")}); err != nil {
		a.serverError(w, r, err)
		return
	}
	a.settingsChanged(r.Context(), "locks")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// requireLock wraps an action behind lock: while that Lock is on, a locked
// device goes to the PIN pad. One unlock covers every Lock (spec §9).
func (a *App) requireLock(lock web.Lock, h http.HandlerFunc) http.HandlerFunc {
	web.Locks{}.On(lock) // an unknown Lock panics at startup, not per request
	return func(w http.ResponseWriter, r *http.Request) {
		acc, err := a.access(r.Context())
		if err != nil {
			a.serverError(w, r, err)
			return
		}
		if !acc.CanDo(lock) {
			toLock(w, r)
			return
		}
		h(w, r)
	}
}

func (a *App) getSettings(w http.ResponseWriter, r *http.Request) {
	var msg string
	if r.URL.Query().Get("retry") == "immich" {
		msg = immichConnectInterrupted
	}
	a.settingsPage(w, r, http.StatusOK, msg)
}

// requireUnlock wraps a Settings action: a locked device goes to the PIN pad.
func (a *App) requireUnlock(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if unlockedAdmin(r.Context()) == 0 {
			toLock(w, r)
			return
		}
		h(w, r)
	}
}

// toLock sends a locked device to the PIN pad, remembering the page it was on
// (a GET's own URL, or a POST's Referer) so unlocking returns there.
func toLock(w http.ResponseWriter, r *http.Request) {
	next := r.URL.RequestURI()
	if r.Method != http.MethodGet {
		next = ""
		if u, err := url.Parse(r.Referer()); err == nil && r.Referer() != "" {
			next = u.RequestURI()
		}
	}
	redirectToLock(w, r, next)
}

func redirectToLock(w http.ResponseWriter, r *http.Request, next string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, lockURL(next), http.StatusSeeOther)
}

func lockURL(next string) string {
	if next = safeNext(next); next != "" {
		return "/lock?next=" + url.QueryEscape(next)
	}
	return "/lock"
}

// safeNext is next if it is a path on this site, else "": no open redirect.
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.ContainsFunc(next, func(r rune) bool { return r == '\\' || r < 0x20 || r == 0x7f }) {
		return ""
	}
	if u, err := url.Parse(next); err != nil || u.Scheme != "" || u.Host != "" {
		return ""
	}
	return next
}

// postSetup creates the first Admin, only while there are no Members, and
// unlocks this device for them.
func (a *App) postSetup(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	r.PostForm.Set("role", "admin")
	f, msg := parseMemberForm(r)
	if msg == "" && f.pinHash == nil {
		msg = "The first Admin needs a PIN."
	}
	if msg != "" {
		a.settingsPage(w, r, http.StatusBadRequest, msg)
		return
	}
	res, err := a.exec(r.Context(), web.KindMember, `INSERT INTO members (name, color, role, pin_hash, created_at)
		SELECT ?, ?, 'admin', ?, ? WHERE NOT EXISTS (SELECT 1 FROM members)`,
		f.name, f.color, f.pinHash, a.Now().Unix())
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Redirect(w, r, "/lock", http.StatusSeeOther) // someone else finished setup first
		return
	}
	id, _ := res.LastInsertId()
	a.setUnlock(w, id)
	a.Log.InfoContext(r.Context(), "device unlocked", "component", "auth", "admin_id", id)
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (a *App) getLock(w http.ResponseWriter, r *http.Request) { a.lockPage(w, r, http.StatusOK, "") }

func (a *App) lockPage(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	w.Header().Set("Cache-Control", "no-store")
	admins, err := a.members(r, true)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if len(admins) == 0 {
		http.Redirect(w, r, "/settings", http.StatusSeeOther) // first run
		return
	}
	next := safeNext(r.FormValue("next"))
	var notice string
	if next == immichConnectRetry {
		notice = immichConnectInterrupted
	}
	a.render(w, r, status, web.PINPad(admins, errMsg, next, notice))
}

func (a *App) postLock(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PostFormValue("member_id"), 10, 64)
	res, err := a.checkPIN(r.Context(), id, r.PostFormValue("pin"))
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	switch res {
	case pinBlocked:
		a.lockPage(w, r, http.StatusTooManyRequests, errPINBlocked)
	case pinYes:
		a.setUnlock(w, id)
		a.Log.InfoContext(r.Context(), "device unlocked", "component", "auth", "admin_id", id)
		w.Header().Set("Cache-Control", "no-store")
		next := cmp.Or(safeNext(r.PostFormValue("next")), "/settings")
		http.Redirect(w, r, "/lock/continue?next="+url.QueryEscape(next), http.StatusSeeOther)
	default:
		a.lockPage(w, r, http.StatusUnauthorized, "That PIN didn't match. Try again.")
	}
}

// continueUnlock confirms the browser returned the session cookie before
// redirecting to a page that could otherwise send it straight back to the PIN.
func (a *App) continueUnlock(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	next := safeNext(r.URL.Query().Get("next"))
	if unlockedAdmin(r.Context()) == 0 {
		retry, _ := url.Parse(lockURL(next))
		address := a.Config.BaseURL.ResolveReference(retry)
		a.render(w, r, http.StatusForbidden, web.UnlockUnavailable(address.String()))
		return
	}
	http.Redirect(w, r, cmp.Or(next, "/settings"), http.StatusSeeOther)
}

func (a *App) postLockNow(w http.ResponseWriter, r *http.Request) {
	a.clearUnlock(w, r, "manual")
	http.Redirect(w, r, "/lock", http.StatusSeeOther)
}

func (a *App) createMember(w http.ResponseWriter, r *http.Request) {
	f, msg := parseMemberForm(r)
	if msg == "" && f.role == "admin" && f.pinHash == nil {
		msg = "An Admin needs a PIN."
	}
	if msg != "" {
		a.settingsPage(w, r, http.StatusBadRequest, msg)
		return
	}
	if _, err := a.exec(r.Context(), web.KindMember, "INSERT INTO members (name, color, role, pin_hash, created_at, pet, style) VALUES (?, ?, ?, ?, ?, ?, coalesce(?, 'standard'))",
		f.name, f.color, f.role, f.pinHash, a.Now().Unix(), f.pet, f.style); err != nil {
		a.serverError(w, r, err)
		return
	}
	a.settingsChanged(r.Context(), "member_created")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (a *App) updateMember(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var role string
	err := a.DB.QueryRowContext(r.Context(), "SELECT role FROM members WHERE id = ?", id).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		a.serverError(w, r, err)
		return
	}
	f, msg := parseMemberForm(r)
	if msg == "" && f.role == "admin" && role != "admin" && f.pinHash == nil {
		msg = "Making " + f.name + " an Admin needs a PIN."
	}
	if msg != "" {
		a.settingsPage(w, r, http.StatusBadRequest, msg)
		return
	}
	// One guarded statement, so another device's change between the read above
	// and this write can't demote the last Admin or leave an Admin without a PIN.
	res, err := a.exec(r.Context(), web.KindMember, `UPDATE members SET name = ?1, color = ?2, role = ?3, pet = ?6, style = coalesce(?7, style),
			pin_hash = CASE WHEN ?3 = 'admin' THEN coalesce(?4, pin_hash) END,
			-- A new PIN clears a wrong-PIN block: this is how an Admin resets another's.
			pin_failures = CASE WHEN ?4 IS NULL THEN pin_failures ELSE 0 END,
			pin_blocked_until = CASE WHEN ?4 IS NULL THEN pin_blocked_until END
		WHERE id = ?5
			AND (?3 = 'admin' OR `+keepsAnAdmin+`)
			AND (?3 != 'admin' OR ?4 IS NOT NULL OR pin_hash IS NOT NULL)
			AND (NOT ?6 OR NOT EXISTS (SELECT 1 FROM chore_assignees WHERE member_id = ?5))`,
		f.name, f.color, f.role, f.pinHash, id, f.pet, f.style)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		msg := errLastAdmin
		var assigned bool
		if f.pet {
			if err := a.DB.QueryRowContext(r.Context(), "SELECT EXISTS (SELECT 1 FROM chore_assignees WHERE member_id = ?)", id).Scan(&assigned); err != nil {
				a.serverError(w, r, err)
				return
			}
		}
		switch {
		case assigned:
			msg = "Pets can't be assigned Chores: take " + f.name + " off their Chores first."
		case f.role == "admin" && f.pinHash == nil:
			msg = f.name + " is no longer an Admin; making them one needs a PIN."
		}
		a.settingsPage(w, r, http.StatusConflict, msg)
		return
	}
	a.settingsChanged(r.Context(), "member_updated")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// deleteMember hard-deletes a Member with no history: history tables reference
// members with no ON DELETE action, so the foreign key refuses the rest.
func (a *App) deleteMember(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	res, err := a.exec(r.Context(), web.KindMember, "DELETE FROM members WHERE id = ? AND "+keepsAnAdmin, id)
	var serr *sqlite.Error
	if errors.As(err, &serr) && serr.Code() == sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
		a.settingsPage(w, r, http.StatusConflict, "They have history, so they can't be deleted. Archive them instead.")
		return
	}
	a.guardedMemberChange(w, r, id, res, err, "member_deleted")
}

// setArchived archives (hides, keeping their history) or restores a Member.
func (a *App) setArchived(archived bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
		res, err := a.exec(r.Context(), web.KindMember, "UPDATE members SET archived = ? WHERE id = ? AND (NOT ? OR "+keepsAnAdmin+")", archived, id, archived)
		a.guardedMemberChange(w, r, id, res, err, "member_archive_status")
	}
}

// guardedMemberChange finishes a change to Member id that keepsAnAdmin guarded:
// no row changed means no such Member, or the last active Admin.
func (a *App) guardedMemberChange(w http.ResponseWriter, r *http.Request, id int64, res sql.Result, err error, kind string) {
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var exists bool
		if err := a.DB.QueryRowContext(r.Context(), "SELECT EXISTS (SELECT 1 FROM members WHERE id = ?)", id).Scan(&exists); err != nil {
			a.serverError(w, r, err)
			return
		}
		if !exists {
			http.NotFound(w, r)
			return
		}
		a.settingsPage(w, r, http.StatusConflict, errLastAdmin)
		return
	}
	a.settingsChanged(r.Context(), kind)
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// ResetPIN gives the active Admin named who (name, ASCII case ignored, or id) a new
// random 6-digit PIN and clears any wrong-PIN block. It is `gocasa reset-pin`,
// for when the last Admin forgets their PIN.
func (a *App) ResetPIN(ctx context.Context, who string) (string, error) {
	// An exact id wins over a name, so every Admin can be picked by id.
	rows, err := a.DB.QueryContext(ctx, `SELECT id FROM members WHERE role = 'admin' AND NOT archived
		AND (CAST(id AS TEXT) = ?1 OR (lower(name) = lower(?1) AND NOT EXISTS (
			SELECT 1 FROM members WHERE role = 'admin' AND NOT archived AND CAST(id AS TEXT) = ?1)))`, strings.TrimSpace(who))
	if err != nil {
		return "", err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return "", err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(ids) != 1 {
		return "", fmt.Errorf("%d active Admins match %q; give one Admin's name or id", len(ids), who)
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	pin := fmt.Sprintf("%06d", n)
	hash, err := bcrypt.GenerateFromPassword([]byte(pin), pinCost)
	if err != nil {
		return "", err
	}
	_, err = a.DB.ExecContext(ctx, "UPDATE members SET pin_hash = ?, pin_failures = 0, pin_blocked_until = NULL WHERE id = ?", hash, ids[0])
	return pin, err
}
