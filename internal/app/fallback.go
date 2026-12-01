package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DeRusto/goCasa/internal/web"
	"golang.org/x/image/draw"
)

// The Fallback folder (spec §10): the Household's own images at
// DATA_DIR/photos, shown only when Immich has nothing to show.

const (
	folderRescan = time.Hour
	// folderPx is the longest side of the copy a large photo is shown as: a camera original is many times a screen, and zooming one
	// judders. Immich's previews are smaller still.
	folderPx        = 1920
	maxFolderPixels = 150_000_000 // larger isn't decoded, and shows as-is
)

func (a *App) folderDir() string { return filepath.Join(a.Config.DataDir, "photos") }

// folderCopyDir holds the screen-sized copies, each named for its photo's path.
func (a *App) folderCopyDir() string { return filepath.Join(a.Config.DataDir, "photos-screen") }

func (a *App) folderCopy(rel string) string {
	sum := sha256.Sum256([]byte(rel))
	return filepath.Join(a.folderCopyDir(), hex.EncodeToString(sum[:16])+".jpg")
}

// folderScanDue says the hourly rescan is due.
func (a *App) folderScanDue(now time.Time) bool {
	return a.folderScanned.IsZero() || now.Sub(a.folderScanned) >= folderRescan
}

// scanFolder lists the folder's JPEG, PNG and WebP images, subfolders
// included, as the folder's rotation list. A missing folder lists nothing.
func (a *App) scanFolder(ctx context.Context, now time.Time) error {
	started := time.Now()
	type known struct {
		taken int64
		w, h  int
	}
	seen := map[string]known{} // what the last scan stored, so unchanged files aren't reread
	rows, err := a.DB.QueryContext(ctx, "SELECT external_id_or_path, coalesce(taken_at, 0), width, height FROM photos_cache WHERE source = ?", photoSourceFolder)
	if err != nil {
		return err
	}
	for rows.Next() {
		var rel string
		var k known
		if err := rows.Scan(&rel, &k.taken, &k.w, &k.h); err != nil {
			rows.Close()
			return err
		}
		seen[rel] = k
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	loc := a.location(ctx)
	if err := os.MkdirAll(a.folderCopyDir(), 0o750); err != nil {
		return err
	}
	copies := map[string]bool{} // the copies photos still in the folder may have
	var found []immichAsset     // ID is the slash-separated path inside the folder
	err = filepath.WalkDir(a.folderDir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if p == a.folderDir() {
				return err
			}
			a.Log.Warn("fallback folder: skipping unreadable entry", "component", "fallback_folder", "path", p, "error", logError(err))
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch strings.ToLower(filepath.Ext(p)) {
		case ".jpg", ".jpeg", ".png", ".webp":
		default:
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil // gone since the listing
		}
		rel, err := filepath.Rel(a.folderDir(), p)
		if err != nil {
			return err
		}
		// Local, as Immich has it: the mod time's wall clock in the Household's zone, written as UTC.
		mod := info.ModTime().In(loc)
		as := immichAsset{ID: filepath.ToSlash(rel), Local: time.Date(mod.Year(), mod.Month(), mod.Day(), mod.Hour(), mod.Minute(), mod.Second(), 0, time.UTC)}
		if k, ok := seen[as.ID]; ok && k.taken == as.Local.Unix() && k.w > 0 && (max(k.w, k.h) <= folderPx || exists(a.folderCopy(as.ID))) {
			as.Width, as.Height = k.w, k.h
		} else {
			as.Width, as.Height = screenCopy(p, a.folderCopy(as.ID))
		}
		copies[filepath.Base(a.folderCopy(as.ID))] = true
		found = append(found, as)
		return nil
	})
	if err != nil {
		return err
	}
	if err := a.replacePhotos(ctx, photoSourceFolder, found); err != nil {
		return err
	}
	if old, err := os.ReadDir(a.folderCopyDir()); err == nil {
		for _, e := range old {
			if !copies[e.Name()] {
				os.Remove(filepath.Join(a.folderCopyDir(), e.Name())) // its photo is gone or changed
			}
		}
	}
	a.folderScanned = now
	a.Log.InfoContext(ctx, "fallback folder scan finished", "component", "fallback_folder", "photos_found", len(found), "duration_ms", time.Since(started).Milliseconds())
	return nil
}

// screenCopy is image file p's upright width and height, 0 when unreadable.
// A photo larger than folderPx is also written to dst upright and scaled to
// fit folderPx, as a JPEG; a smaller one has no copy (browsers turn it).
func screenCopy(p, dst string) (int, int) {
	os.Remove(dst)
	f, err := os.Open(p)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	head := make([]byte, 64<<10) // the EXIF segment is at most 64 KB, near the start
	n, _ := io.ReadFull(f, head)
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, 0
	}
	cfg, _, err := image.DecodeConfig(f) // reads only up to the size, which may sit past head
	if err != nil {
		return 0, 0
	}
	o := exifOrientation(head[:n])
	w, h := cfg.Width, cfg.Height
	if o >= 5 { // turned a quarter
		w, h = h, w
	}
	if max(w, h) <= folderPx || cfg.Width*cfg.Height > maxFolderPixels {
		return w, h
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return w, h
	}
	src, _, err := image.Decode(f)
	if err != nil {
		return w, h
	}
	scale := float64(folderPx) / float64(max(w, h))
	sw, sh := max(1, int(float64(cfg.Width)*scale+.5)), max(1, int(float64(cfg.Height)*scale+.5))
	small := image.NewRGBA(image.Rect(0, 0, sw, sh))
	draw.BiLinear.Scale(small, small.Bounds(), src, src.Bounds(), draw.Src, nil)
	out := upright(small, o)
	tmp := dst + ".tmp"
	g, err := os.Create(tmp)
	if err != nil {
		return w, h
	}
	err = jpeg.Encode(g, out, &jpeg.Options{Quality: 88})
	if cerr := g.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.Remove(tmp)
	}
	return w, h
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// upright is img turned per EXIF orientation o (as in avatarJPEG), which a
// re-encoded copy no longer carries.
func upright(img *image.RGBA, o int) *image.RGBA {
	if o <= 1 || o > 8 {
		return img
	}
	sw, sh := img.Bounds().Dx(), img.Bounds().Dy()
	w, h, ew, eh := sw, sh, sw-1, sh-1
	if o >= 5 {
		w, h = sh, sw
	}
	stored := map[int]func(u, v int) (int, int){
		2: func(u, v int) (int, int) { return ew - u, v },
		3: func(u, v int) (int, int) { return ew - u, eh - v },
		4: func(u, v int) (int, int) { return u, eh - v },
		5: func(u, v int) (int, int) { return v, u },
		6: func(u, v int) (int, int) { return v, eh - u },
		7: func(u, v int) (int, int) { return ew - v, eh - u },
		8: func(u, v int) (int, int) { return ew - v, u },
	}[o]
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for v := range h {
		for u := range w {
			x, y := stored(u, v)
			out.SetRGBA(u, v, img.RGBAAt(x, y))
		}
	}
	return out
}

// folderPhoto is Fallback folder photo id's path inside the folder.
func (a *App) folderPhoto(ctx context.Context, id int64) (string, error) {
	var rel string
	if err := a.DB.QueryRowContext(ctx, "SELECT external_id_or_path FROM photos_cache WHERE id = ? AND source = 'folder'", id).Scan(&rel); err != nil {
		return "", err
	}
	return rel, nil
}

// serveFolderPhoto serves rel's screen-sized copy, else rel itself from the
// Fallback folder, never outside it.
func (a *App) serveFolderPhoto(w http.ResponseWriter, r *http.Request, rel string) {
	if c, err := os.Open(a.folderCopy(rel)); err == nil { // its screen-sized copy
		defer c.Close()
		var mod time.Time
		if info, err := c.Stat(); err == nil {
			mod = info.ModTime()
		}
		w.Header().Set("Cache-Control", "private, no-cache")
		http.ServeContent(w, r, "photo.jpg", mod, c)
		return
	}
	root, err := os.OpenRoot(a.folderDir())
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		http.NotFound(w, r) // removed since the last scan
		return
	}
	defer f.Close()
	var mod time.Time
	if info, err := f.Stat(); err == nil {
		mod = info.ModTime()
	}
	// A file replaced in place keeps its URL: browsers check back, and get a 304 while it's unchanged.
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, rel, mod, f) // typed by its extension
}

// refreshFolder rescans the Fallback folder now ("Refresh now").
func (a *App) refreshFolder(w http.ResponseWriter, r *http.Request) {
	if err := a.Scheduler.runObserved(context.WithoutCancel(r.Context()), a.folderJob, a.Now(), true); err != nil {
		http.Error(w, "something went wrong", http.StatusInternalServerError) // runObserved logged the cause
		return
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// saveFallbackFolder switches the Fallback folder on or off.
func (a *App) saveFallbackFolder(w http.ResponseWriter, r *http.Request) {
	r.ParseForm()
	if _, err := a.exec(r.Context(), web.KindHousehold, "UPDATE household_settings SET fallback_folder_enabled = ?", r.PostForm.Has("enabled")); err != nil {
		a.serverError(w, r, err)
		return
	}
	a.settingsChanged(r.Context(), "fallback_folder")
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

// fallbackSettings is the Fallback folder section of Settings.
func (a *App) fallbackSettings(ctx context.Context) (web.Fallback, error) {
	hh, err := a.household(ctx)
	if err != nil {
		return web.Fallback{}, err
	}
	f := web.Fallback{Enabled: hh.FallbackFolder}
	err = a.DB.QueryRowContext(ctx, "SELECT count(*) FROM photos_cache WHERE source = 'folder'").Scan(&f.Images)
	return f, err
}
