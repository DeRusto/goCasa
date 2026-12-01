package app

import "context"

func (a *App) settingsChanged(ctx context.Context, kind string) {
	a.Log.InfoContext(ctx, "settings changed", "component", "settings",
		"kind", kind, "admin_id", unlockedAdmin(ctx))
}
