package app

import "context"

// LogStartup records the running server's effective address and configuration.
func (a *App) LogStartup(ctx context.Context, addr, version string) {
	baseURL := *a.Config.BaseURL
	baseURL.User = nil
	baseURL.RawQuery, baseURL.Fragment, baseURL.ForceQuery = "", "", false
	kinds, err := a.configuredIntegrations(ctx)
	if err != nil {
		a.Log.WarnContext(ctx, "reading configured integrations failed", "component", "startup", "error", logError(err))
	}
	a.Log.InfoContext(ctx, "gocasa listening", "component", "startup", "addr", addr,
		"base_url", baseURL.String(), "data_dir", a.Config.DataDir, "version", version,
		"log_level", a.Config.LogLevel.String(), "integrations", kinds, "google_oauth_configured", a.Config.GoogleClientID != "", "mdns", a.Config.MDNS)
}

func (a *App) configuredIntegrations(ctx context.Context) ([]string, error) {
	rows, err := a.DB.QueryContext(ctx, `
  SELECT DISTINCT type FROM integrations
   WHERE enabled AND (type <> 'open_meteo' OR EXISTS (
    SELECT 1 FROM household_settings WHERE weather_lat IS NOT NULL AND weather_lon IS NOT NULL))
  UNION SELECT 'fallback_folder' FROM household_settings WHERE fallback_folder_enabled
  ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	kinds := []string{}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			return nil, err
		}
		if _, known := integrationTypes[kind]; known || kind == "fallback_folder" {
			kinds = append(kinds, kind)
		}
	}
	return kinds, rows.Err()
}
