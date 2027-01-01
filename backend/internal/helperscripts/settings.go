package helperscripts

import (
	"fmt"
	"strings"
	"unicode"
)

// Setting is a value an installer cannot run without. Upstream asks for it
// on a terminal; a container being provisioned has none, so the deploy
// dialog asks instead and the value travels as an environment variable.
type Setting struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	Default string `json:"default,omitempty"`
	Secret  bool   `json:"secret,omitempty"`
}

// requiredSettings lists the installers that exit when these are missing.
// Prompts with a usable default are not here: the installer handles them.
var requiredSettings = map[string][]Setting{
	"apache-tomcat": {
		{Name: "var_apache_tomcat_version", Label: "Tomcat (9, 10.1, 11)", Default: "11"},
		{Name: "var_apache_tomcat_jdk_version", Label: "Java (17, 21)", Default: "21"},
	},
	"cloudflare-ddns": {
		{Name: "var_cf_api_token", Label: "Cloudflare API token", Secret: true},
		{Name: "var_cf_domains", Label: "Domains (example.org,www.example.org)"},
	},
	"elementsynapse": {{Name: "var_elementsynapse_server_name", Label: "Server name (matrix.example.org)"}},
	"forgejo-runner": {
		{Name: "var_forgejo_instance", Label: "Forgejo URL", Default: "https://codeberg.org"},
		{Name: "var_forgejo_runner_uuid", Label: "Runner UUID"},
		{Name: "var_forgejo_runner_token", Label: "Runner token", Secret: true},
	},
	"kometa": {
		{Name: "var_kometa_tmdb_key", Label: "TMDb API key", Secret: true},
		{Name: "var_kometa_plex_url", Label: "Plex URL (http://192.0.2.10:32400)"},
		{Name: "var_kometa_plex_token", Label: "Plex token", Secret: true},
	},
	"mediamanager": {{Name: "var_mediamanager_admin_email", Label: "Admin email"}},
	"newt": {
		{Name: "var_newt_endpoint", Label: "Pangolin URL (https://pangolin.example.org)"},
		{Name: "var_newt_id", Label: "Site ID"},
		{Name: "var_newt_secret", Label: "Site secret", Secret: true},
	},
	"nextdns": {{Name: "var_nextdns_profile", Label: "NextDNS profile ID"}},
	"opencloud": {
		{Name: "var_opencloud_opencloud_fqdn", Label: "OpenCloud domain (cloud.example.org)"},
		{Name: "var_opencloud_collabora_fqdn", Label: "Collabora domain (office.example.org)"},
		{Name: "var_opencloud_wopi_fqdn", Label: "WOPI domain (wopi.example.org)"},
	},
	"pangolin": {
		{Name: "var_pangolin_url", Label: "Pangolin domain (pangolin.example.org)"},
		{Name: "var_pangolin_email", Label: "Admin email"},
	},
	"pocketid":          {{Name: "var_pocketid_url", Label: "Public URL (https://id.example.org)"}},
	"pterodactyl-panel": {{Name: "var_pterodactyl_panel_admin_email", Label: "Admin email"}},
	"tinyauth":          {{Name: "var_tinyauth_app_url", Label: "Public URL (https://auth.example.org)"}},
	"twingate-connector": {
		{Name: "var_twingate_connector_network", Label: "Twingate network"},
		{Name: "var_twingate_connector_access_token", Label: "Access token", Secret: true},
		{Name: "var_twingate_connector_refresh_token", Label: "Refresh token", Secret: true},
	},
}

// Settings returns what a deployment of slug must supply.
func Settings(slug string) []Setting { return requiredSettings[slug] }

// ApplySettings exports the required values at the top of a provision
// script. Only the names in the table are ever read from values.
func ApplySettings(slug, script string, values map[string]string) (string, error) {
	settings := requiredSettings[slug]
	if len(settings) == 0 {
		return script, nil
	}
	var b strings.Builder
	for _, s := range settings {
		v := strings.TrimSpace(values[s.Name])
		if v == "" {
			v = s.Default
		}
		if v == "" {
			return "", fmt.Errorf("%s is required", s.Label)
		}
		if len(v) > 4096 || strings.ContainsFunc(v, unicode.IsControl) {
			return "", fmt.Errorf("%s is not valid", s.Label)
		}
		b.WriteString("export " + s.Name + "=" + shellQuote(v) + "\n")
	}
	shebang, rest, _ := strings.Cut(script, "\n")
	return shebang + "\n" + b.String() + rest, nil
}
